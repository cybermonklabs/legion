package dispatchclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
)

// Multipart is a multipart/form-data body. It sends fields first and then files, in the given order.
type Multipart struct {
	Fields []FormField
	Files  []FormFile
}

// FormField is one text part of a Multipart body.
type FormField struct {
	Name  string
	Value string
}

// FormFile is one file part of a Multipart body. An empty ContentType uses application/octet-stream.
type FormFile struct {
	Field       string
	Name        string
	ContentType string
	Body        []byte
}

// Members lists the distinct form field names sent as text or file parts.
func (form Multipart) Members() []string {
	names := make([]string, 0, len(form.Fields)+len(form.Files))
	for _, field := range form.Fields {
		names = append(names, field.Name)
	}
	for _, file := range form.Files {
		names = append(names, file.Field)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func encodeMultipart(form Multipart) (encodedBody, error) {
	var data bytes.Buffer
	writer := multipart.NewWriter(&data)
	if err := writer.SetBoundary(form.boundary()); err != nil {
		return encodedBody{}, multipartError(err.Error())
	}
	for _, field := range form.Fields {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field.Name}))
		part, err := writer.CreatePart(header)
		if err != nil {
			return encodedBody{}, multipartError(err.Error())
		}
		if _, err := io.WriteString(part, field.Value); err != nil {
			return encodedBody{}, multipartError(err.Error())
		}
	}
	for _, file := range form.Files {
		mediaType := file.ContentType
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		if strings.ContainsAny(mediaType, "\r\n") {
			return encodedBody{}, multipartError("a file's content type contains a line break")
		}
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": file.Field, "filename": file.Name}))
		header.Set("Content-Type", mediaType)
		part, err := writer.CreatePart(header)
		if err != nil {
			return encodedBody{}, multipartError(err.Error())
		}
		if _, err := part.Write(file.Body); err != nil {
			return encodedBody{}, multipartError(err.Error())
		}
	}
	if err := writer.Close(); err != nil {
		return encodedBody{}, multipartError(err.Error())
	}
	return encodedBody{data: data.Bytes(), contentType: writer.FormDataContentType(), members: form.Members()}, nil
}

func (form Multipart) boundary() string {
	digest := sha256.New()
	for _, field := range form.Fields {
		_, _ = io.WriteString(digest, field.Value)
	}
	for _, file := range form.Files {
		_, _ = digest.Write(file.Body)
	}
	prefix := "dispatch-" + hex.EncodeToString(digest.Sum(nil)[:16])
	boundary := prefix
	for i := 1; form.contains(boundary); i++ {
		boundary = prefix + "-" + strconv.Itoa(i)
	}
	return boundary
}

func (form Multipart) contains(boundary string) bool {
	for _, field := range form.Fields {
		if strings.Contains(field.Value, boundary) {
			return true
		}
	}
	for _, file := range form.Files {
		if bytes.Contains(file.Body, []byte(boundary)) {
			return true
		}
	}
	return false
}

func multipartError(detail string) *Error {
	return localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, "encode Dispatch multipart request: "+detail)
}
