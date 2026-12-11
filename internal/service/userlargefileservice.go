package service

import (
	"bufio"
	"crypto"
	"encoding/hex"
	"errors"
	"fmt"
	"gin_demo/internal/config"
	"gin_demo/internal/dto"
	"gin_demo/internal/model"
	"gin_demo/internal/util"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/bwmarrin/snowflake"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type IUserLargeFileService interface {
	Create(db *gorm.DB) *UserLargeFileService
	ChunkInit(context *gin.Context, req *dto.UserLargeFileUploadInitRequest) (dto.UserLargeFileUploadInitResponse, error)
	ChunkUpload(context *gin.Context, req *dto.UserLargeFileUploadRequest) (dto.UserLargeFileUploadResponse, error)
	UserChunkUploadQuery(context *gin.Context, req *dto.UserChunkUploadIdRequest) (dto.UserChunkUploadList, error)
	ChunkMerge(context *gin.Context, req *dto.UserChunkUploadIdRequest, isSaveFileToDb bool) (string, error)
}

type UserLargeFileService struct {
	db *gorm.DB
}

// 全局上传状态记录
var uploadsMutex sync.Mutex
var uploads = make(map[string]*map[int]*dto.ChunkUploadInfo)
var bufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 1*1024*1024)
		return &b
	},
}

func (s *UserLargeFileService) Create(db *gorm.DB) *UserLargeFileService {
	return &UserLargeFileService{db: db}
}

func (s *UserLargeFileService) ChunkInit(context *gin.Context, req *dto.UserLargeFileUploadInitRequest) (dto.UserLargeFileUploadInitResponse, error) {
	userId, err := util.GetUserId(context)
	if err != nil {
		return dto.UserLargeFileUploadInitResponse{}, errors.New("意外的错误")
	}

	fileType := util.GetFileTypeByFileName(req.FileName)
	if !util.CheckFileType(fileType) {
		return dto.UserLargeFileUploadInitResponse{}, errors.New("意外的文件类型")
	}

	fileName := util.GenFileName()
	finalFileName := fileName + fileType

	node, err := snowflake.NewNode(1)
	if err != nil {
		return dto.UserLargeFileUploadInitResponse{}, err
	}
	UploadId := util.GenMd5Signature(finalFileName + node.Generate().String())

	exists, err := config.RedisClient.Exists(fmt.Sprintf("%s:%s", userId, UploadId)).Result()
	if err != nil {
		return dto.UserLargeFileUploadInitResponse{}, err
	}

	if exists > 0 {
		result, errs := config.RedisClient.HGetAll(fmt.Sprintf("%s:%s", userId, UploadId)).Result()
		if errs != nil {
			return dto.UserLargeFileUploadInitResponse{}, err
		}
		return dto.UserLargeFileUploadInitResponse{Signature: result["signature"], UploadId: result["upload_id"], UploadStatus: result["upload_status"]}, nil
	}

	uploadsMutex.Lock()
	defer uploadsMutex.Unlock()

	Signature := util.GenSha256Signature(finalFileName + UploadId)
	hashFields := map[string]interface{}{
		"file_name":       finalFileName,
		"upload_id":       UploadId,
		"signature":       Signature,
		"upload_status":   "init",
		"file_path":       "",
		"chunk_base_path": "",
		"total_chunks":    0,
	}

	_, err = config.RedisClient.HMSet(fmt.Sprintf("%s:%s", userId, UploadId), hashFields).Result()
	if err != nil {
		return dto.UserLargeFileUploadInitResponse{}, err
	}

	return dto.UserLargeFileUploadInitResponse{Signature: Signature, UploadId: UploadId, UploadStatus: "init"}, nil
}

func (s *UserLargeFileService) ChunkUpload(context *gin.Context, req *dto.UserLargeFileUploadRequest) (dto.UserLargeFileUploadResponse, error) {
	var rsp dto.UserLargeFileUploadResponse
	reqBody := context.Request.Body

	userId, err := util.GetUserId(context)
	if err != nil {
		return dto.UserLargeFileUploadResponse{}, errors.New("意外的错误")
	}

	exists, err := config.RedisClient.Exists(fmt.Sprintf("%s:%s", userId, req.UploadId)).Result()
	if err != nil || exists <= 0 {
		return dto.UserLargeFileUploadResponse{}, err
	}

	saveFilePath, _ := config.GetLocalUploadPath()
	// 保存分片目录
	chunkDir := filepath.Join(saveFilePath, "chunks/"+req.UploadId)
	os.MkdirAll(chunkDir, os.ModePerm)
	// 分片文件路径
	chunkPath := filepath.Join(chunkDir, fmt.Sprintf("%d", req.ChunkIndex))

	//检测文件是否已经上传
	_, isFileExist := util.IsExists(chunkPath)
	if isFileExist {
		return dto.UserLargeFileUploadResponse{UploadId: req.UploadId, ChunkIndex: req.ChunkIndex, ChunkMd5: req.ChunkMd5, ChunkUploadStatus: "success"}, nil
	}

	oldSaveFilePath, _ := config.RedisClient.HGet(fmt.Sprintf("%s:%s", userId, req.UploadId), "file_path").Result()
	if oldSaveFilePath == "" {
		config.RedisClient.HSet(fmt.Sprintf("%s:%s", userId, req.UploadId), "file_path", saveFilePath)
	}

	oldChunkBasePath, _ := config.RedisClient.HGet(fmt.Sprintf("%s:%s", userId, req.UploadId), "chunk_base_path").Result()
	if oldChunkBasePath == "" {
		config.RedisClient.HSet(fmt.Sprintf("%s:%s", userId, req.UploadId), "chunk_base_path", chunkDir)
	}

	oldTotalChunks, _ := config.RedisClient.HGet(fmt.Sprintf("%s:%s", userId, req.UploadId), "total_chunks").Result()
	if oldTotalChunks == "" {
		config.RedisClient.HSet(fmt.Sprintf("%s:%s", userId, req.UploadId), "total_chunks", req.TotalChunks)
	}

	// 写入文件
	out, err := os.Create(chunkPath)
	if err != nil {
		return dto.UserLargeFileUploadResponse{}, err
	}
	defer out.Close()

	hash := crypto.MD5.New()
	tee := io.TeeReader(reqBody, hash)

	buf := bufPool.Get().(*[]byte)
	defer bufPool.Put(buf)
	w := bufio.NewWriter(out)
	if _, err = io.CopyBuffer(w, tee, *buf); err != nil {
		return dto.UserLargeFileUploadResponse{}, err
	}
	if err = w.Flush(); err != nil {
		return dto.UserLargeFileUploadResponse{}, err
	}

	//buf := make([]byte, 1024*1024) // 1MB缓冲区
	//_, err = io.CopyBuffer(out, tee, buf)
	//if err != nil {
	//	return dto.UserLargeFileUploadResponse{}, err
	//}

	if !strings.EqualFold(req.ChunkMd5, hex.EncodeToString(hash.Sum(nil))) {
		os.Remove(chunkPath)
		return dto.UserLargeFileUploadResponse{}, errors.New("文件非法")
	}

	//更新上传状态
	uploadsMutex.Lock()
	defer uploadsMutex.Unlock()

	TotalChunks, errs := strconv.Atoi(fmt.Sprintf("%d", req.TotalChunks))
	if errs != nil {
		return dto.UserLargeFileUploadResponse{}, errs
	}

	ChunkIndex, erres := strconv.Atoi(fmt.Sprintf("%d", req.ChunkIndex))
	if erres != nil {
		return dto.UserLargeFileUploadResponse{}, erres
	}

	if _, exists := uploads[req.UploadId]; !exists {
		UploadChunksList := make(map[int]*dto.ChunkUploadInfo)

		for i := 1; i <= TotalChunks; i++ {
			UploadChunksList[i] = &dto.ChunkUploadInfo{
				ChunkIndex: i,
				Uploaded:   false,
			}
		}

		uploads[req.UploadId] = &UploadChunksList
	}

	UploadChunksListsRef := uploads[req.UploadId]
	UploadChunksLists := *UploadChunksListsRef
	for index, chunkUploadInfo := range UploadChunksLists {
		if ChunkIndex == index {
			chunkUploadInfo.Uploaded = true
		}
		UploadChunksLists[index] = chunkUploadInfo
	}
	uploads[req.UploadId] = &UploadChunksLists

	// 检查是否所有块都已上传
	allUploaded := true
	for _, chunkUploadInfo := range UploadChunksLists {
		if !chunkUploadInfo.Uploaded {
			allUploaded = false
			break
		}
	}

	if allUploaded {
		config.RedisClient.HSet(fmt.Sprintf("%s:%s", userId, req.UploadId), "upload_status", "completed")
	}

	rsp = dto.UserLargeFileUploadResponse{UploadId: req.UploadId, ChunkIndex: req.ChunkIndex, ChunkMd5: req.ChunkMd5, ChunkUploadStatus: "success"}
	return rsp, nil
}

func (s *UserLargeFileService) UserChunkUploadQuery(context *gin.Context, req *dto.UserChunkUploadIdRequest) (dto.UserChunkUploadList, error) {
	var rsp dto.UserChunkUploadList

	userId, err := util.GetUserId(context)
	if err != nil {
		return dto.UserChunkUploadList{}, errors.New("意外的错误")
	}

	exists, err := config.RedisClient.Exists(fmt.Sprintf("%s:%s", userId, req.UploadId)).Result()
	if err != nil || exists <= 0 {
		return dto.UserChunkUploadList{}, errors.New("找不到上传记录")
	}

	if _, exists := uploads[req.UploadId]; !exists {
		return dto.UserChunkUploadList{}, errors.New("找不到上传记录")
	}

	UploadChunksListsRef := uploads[req.UploadId]
	UploadChunksLists := *UploadChunksListsRef
	var ReturnUploadChunksLists []*dto.ChunkUploadInfo
	for _, chunkUploadInfo := range UploadChunksLists {
		ReturnUploadChunksLists = append(ReturnUploadChunksLists, chunkUploadInfo)
	}
	rsp = dto.UserChunkUploadList{UploadId: req.UploadId, UploadChunksList: ReturnUploadChunksLists}
	return rsp, nil
}

func (s *UserLargeFileService) ChunkMerge(context *gin.Context, req *dto.UserChunkUploadIdRequest, isSaveFileToDb bool) (string, error) {
	uploadsMutex.Lock()
	defer uploadsMutex.Unlock()

	userId, err := util.GetUserId(context)
	if err != nil {
		return "", errors.New("意外的错误")
	}

	exists, err := config.RedisClient.Exists(fmt.Sprintf("%s:%s", userId, req.UploadId)).Result()
	if err != nil || exists <= 0 {
		return "", errors.New("找不到上传记录")
	}

	result, errs := config.RedisClient.HGetAll(fmt.Sprintf("%s:%s", userId, req.UploadId)).Result()
	if errs != nil {
		return "", errs
	}

	// 创建目标文件
	out, err := os.Create(result["file_path"] + result["file_name"])
	if err != nil {
		return "", err
	}
	defer out.Close()

	// 按顺序合并文件块
	chunkDir := result["chunk_base_path"]
	buf := make([]byte, 1024*1024) // 1MB缓冲区
	chunks, _ := strconv.Atoi(result["total_chunks"])
	for i := 1; i <= chunks; i++ {
		chunkPath := filepath.Join(chunkDir, fmt.Sprintf("%d", i))
		chunk, chunkerrs := os.Open(chunkPath)
		if chunkerrs != nil {
			return "", chunkerrs
		}

		_, copyerrs := io.CopyBuffer(out, chunk, buf)
		chunk.Close()
		if copyerrs != nil {
			return "", copyerrs
		}

		// 删除已合并的块
		os.Remove(chunkPath)
	}

	// 删除临时目录
	os.RemoveAll(chunkDir)

	userIdUint64 := uint64(userId)
	if isSaveFileToDb == true {
		saveFilePath := result["file_path"] + result["file_name"]
		userUploadModel := &model.MemberUpload{MemberID: userIdUint64, FileName: result["file_name"], SaveFilePath: saveFilePath}
		re := s.db.Create(userUploadModel)
		if re.Error != nil {
			return "", re.Error
		}
	}

	// 返回成功信息
	return "操作成功", nil
}
