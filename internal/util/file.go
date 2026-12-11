package util

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"gin_demo/internal/dto"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
	"github.com/golang-module/carbon"
	"github.com/xuri/excelize/v2"
)

func HandleFileUpload(context *gin.Context, fileType string) (*multipart.FileHeader, error) {
	InitPostUpload(context)
	if fileType != "file" && fileType != "image" {
		return nil, errors.New("invalid file type")
	}
	validate, ok := binding.Validator.Engine().(*validator.Validate)
	if fileType == "file" {
		if ok {
			validate.RegisterStructValidation(FileUploadValidation, dto.UserNormalFileUploadRequest{})
		}
	} else {
		if ok {
			validate.RegisterStructValidation(FileUploadValidation, dto.UserAvatarUploadRequest{})
		}
	}
	var req dto.UserNormalFileUploadRequest
	if err := context.ShouldBind(&req); err != nil {
		HttpResponse(context, 500, err.Error(), nil)
		return nil, err
	}

	//file, err := context.FormFile("file")
	//if err != nil {
	//	HttpResponse(context, 500, err.Error(), nil)
	//	return
	//}

	form, err := context.MultipartForm()
	if err != nil {
		HttpResponse(context, 500, err.Error(), nil)
		return nil, err
	}
	files := form.File["file"]
	if files == nil {
		HttpResponse(context, 500, "file is empty", nil)
		return nil, err
	}

	file := files[0]
	return file, nil
}

func GenFileName() string {
	dateStr := carbon.Now().Format("YmdHis")
	data := []byte(dateStr)
	h := md5.New()
	h.Write(data)
	sum := h.Sum(nil)
	md5Str := dateStr + "_" + hex.EncodeToString(sum)
	return md5Str
}

func GetImageFileType(fileType string) string {
	fileType = strings.ToLower(fileType)
	//https://blog.csdn.net/qq_26086231/article/details/135589839
	switch fileType {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/x-7z-compressed":
		return ".7z"
	case "application/x-rar-compressed":
		return ".rar"
	case "application/zip":
		return ".zip"
	}

	return ""
}

func GetFileTypeByFileName(fileName string) string {
	if strings.Index(fileName, ".") == -1 {
		return ""
	}
	slice := strings.Split(fileName, ".")
	return "." + slice[len(slice)-1]
}

func CheckFileType(fileType string) bool {
	allowFileType := []string{".jpg", ".png", ".gif", ".xlsx", ".7z", ".rar", ".zip"}
	if slices.Index(allowFileType, fileType) == -1 {
		return false
	}
	return true
}

func ExportToExcel(context *gin.Context, titleList []string, data [][]string, fileName string) {
	// 生成一个新的文件
	file := excelize.NewFile()
	defer file.Close()
	// 添加sheet页
	sheetName := "Sheet1"

	file.SetSheetName("Sheet1", sheetName)
	sheetID, _ := file.GetSheetIndex(sheetName)
	file.SetActiveSheet(sheetID)
	currentSheet := file.GetSheetName(sheetID)
	// 插入表头
	for colIdx, header := range titleList {
		cell, _ := excelize.CoordinatesToCellName(colIdx+1, 1)
		file.SetCellValue(currentSheet, cell, header)
	}
	// 插入内容
	for rowIdx, row := range data {
		for colIdx, value := range row {
			cell, _ := excelize.CoordinatesToCellName(colIdx+1, rowIdx+2)
			file.SetCellValue(currentSheet, cell, value)
		}
	}
	// 设置 HTTP 响应的头信息
	context.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	context.Header("Content-Disposition", "attachment; filename="+fileName)
	// 将 Excel 文件写入 HTTP 响应
	if err := file.Write(context.Writer); err != nil {
		HttpResponse(context, 500, "failed", nil)
		return
	}
}

const (
	MaxUploadSize = 6 << 20 // 6 MB
)

func InitUpload(context *gin.Context) {
	// Wrap the body reader so only MaxUploadSize bytes are allowed
	context.Request.Body = http.MaxBytesReader(context.Writer, context.Request.Body, MaxUploadSize)
}

func InitPostUpload(context *gin.Context) {
	InitUpload(context)

	// Parse multipart form
	if err := context.Request.ParseMultipartForm(MaxUploadSize); err != nil {
		//if _, ok := err.(*http.MaxBytesError); ok {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			HttpResponse(context, 500, fmt.Sprintf("file too large (max: %d bytes)", MaxUploadSize), nil)
			return
		}
		HttpResponse(context, 500, err.Error(), nil)
		return
	}
}

func IsDir(path string) bool {
	s, err := os.Stat(path)
	if err != nil {
		return false
	}
	return s.IsDir()
}

func IsExists(path string) (os.FileInfo, bool) {
	f, err := os.Stat(path)
	return f, err == nil || os.IsExist(err)
}
