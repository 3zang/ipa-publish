package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxUploadBytes       int64 = 8 << 30
	maxMultipartOverhead int64 = 1 << 20
)

type uploadResponse struct {
	OK             bool   `json:"ok"`
	File           string `json:"file"`
	ID             string `json:"id,omitempty"`
	Name           string `json:"name,omitempty"`
	Version        string `json:"version,omitempty"`
	InstallPageURL string `json:"installPageUrl,omitempty"`
}

func (s *AppServer) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowedWithAllow(w, http.MethodPost)
		return
	}

	configured, authorized := s.authorizeUpload(r)
	if !configured {
		writeJSONError(w, http.StatusForbidden, "上传功能未启用，请先在 config.ini 中配置 upload_pass")
		return
	}
	if !authorized {
		writeJSONError(w, http.StatusUnauthorized, "上传密钥无效")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+maxMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "请求必须使用 multipart/form-data，并通过 file 字段上传 IPA")
		return
	}

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeUploadReadError(w, err)
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		s.saveUploadedPart(w, r, part)
		_ = part.Close()
		return
	}

	writeJSONError(w, http.StatusBadRequest, "缺少 file 文件字段")
}

func (s *AppServer) authorizeUpload(r *http.Request) (configured bool, authorized bool) {
	if s.cfg.UploadPass == "" {
		return false, false
	}

	provided := r.URL.Query().Get("upload_pass")
	if provided == "" {
		provided = r.Header.Get("X-Upload-Pass")
	}
	if provided == "" {
		authorization := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authorization) > len("Bearer ") && strings.EqualFold(authorization[:len("Bearer ")], "Bearer ") {
			provided = strings.TrimSpace(authorization[len("Bearer "):])
		}
	}
	if provided == "" {
		return true, false
	}
	return true, subtle.ConstantTimeCompare([]byte(provided), []byte(s.cfg.UploadPass)) == 1
}

func (s *AppServer) saveUploadedPart(w http.ResponseWriter, r *http.Request, part *multipart.Part) {
	fileName, err := sanitizeUploadFileName(part.FileName())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	tmp, err := os.CreateTemp(s.cfg.Directory, ".ipa-upload-*.tmp")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "创建上传临时文件失败: "+err.Error())
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	written, copyErr := io.Copy(tmp, io.LimitReader(part, maxUploadBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		writeUploadReadError(w, copyErr)
		return
	}
	if closeErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "保存上传文件失败: "+closeErr.Error())
		return
	}
	if written == 0 {
		writeJSONError(w, http.StatusBadRequest, "上传的 IPA 文件为空")
		return
	}
	if written > maxUploadBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "IPA 文件过大")
		return
	}

	info, err := os.Stat(tmpName)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "读取上传文件失败: "+err.Error())
		return
	}
	if _, err := parseIPA(tmpName, fileName, written, info.ModTime()); err != nil {
		writeJSONError(w, http.StatusBadRequest, "上传的文件不是有效的 IPA: "+err.Error())
		return
	}

	target := filepath.Join(s.cfg.Directory, fileName)
	if err := os.Rename(tmpName, target); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "保存 IPA 失败: "+err.Error())
		return
	}

	result, err := s.catalog.Scan()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "IPA 已上传，但刷新应用列表失败: "+err.Error())
		return
	}

	response := uploadResponse{OK: true, File: fileName}
	for _, app := range result.Apps {
		if strings.EqualFold(app.RelativePath, fileName) {
			response.ID = app.ID
			response.Name = app.Name
			response.Version = app.Version
			response.InstallPageURL = s.serverBaseURL(r) + installPagePath(s.basePathForRequest(r), app.ID)
			break
		}
	}
	writeJSONResponse(w, http.StatusOK, response)
}

func writeUploadReadError(w http.ResponseWriter, err error) {
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "IPA 文件过大")
		return
	}
	writeJSONError(w, http.StatusBadRequest, "读取上传文件失败: "+err.Error())
}

func sanitizeUploadFileName(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("file 字段必须包含 IPA 文件名")
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	name := path.Base(normalized)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", fmt.Errorf("上传文件名无效")
	}
	extension := path.Ext(name)
	if !strings.EqualFold(extension, ".ipa") {
		return "", fmt.Errorf("只允许上传 .ipa 文件")
	}
	if strings.TrimSpace(strings.TrimSuffix(name, extension)) == "" {
		return "", fmt.Errorf("上传文件名无效")
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return "", fmt.Errorf("上传文件名不能以点或空格结尾")
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f || strings.ContainsRune(`<>:"/\|?*`, char) {
			return "", fmt.Errorf("上传文件名包含不支持的字符")
		}
	}
	stem := strings.TrimSpace(strings.TrimSuffix(name, extension))
	deviceName := strings.SplitN(stem, ".", 2)[0]
	if isReservedWindowsName(strings.ToUpper(deviceName)) {
		return "", fmt.Errorf("上传文件名使用了系统保留名称")
	}
	return name, nil
}

func isReservedWindowsName(stem string) bool {
	switch stem {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}
