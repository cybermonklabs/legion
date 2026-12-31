package apitest

import (
	"bytes"
	"fmt"
	"maps"
	"mime/multipart"
	"net/textproto"
	"slices"
)

func MultipartUpload(fields map[string]string, filename, contentType string, content []byte) (*bytes.Buffer, string, error) {
	return MultipartUploadWithFieldOrder(fields, filename, contentType, content, slices.Collect(maps.Keys(fields)))
}

func MultipartUploadWithFieldOrder(fields map[string]string, filename, contentType string, content []byte, fieldOrder []string) (*bytes.Buffer, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, key := range fieldOrder {
		if err := writer.WriteField(key, fields[key]); err != nil {
			return nil, "", fmt.Errorf("write multipart field %s: %w", key, err)
		}
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", fmt.Errorf("create multipart file part: %w", err)
	}
	if _, err := part.Write(content); err != nil {
		return nil, "", fmt.Errorf("write multipart file: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("finish multipart body: %w", err)
	}
	return &body, writer.FormDataContentType(), nil
}
