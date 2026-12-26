package api

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
)

func discardMultipartFiles(r *http.Request) error {
	if r.MultipartForm != nil {
		return errors.New("http: multipart handled by ParseMultipartForm")
	}
	if r.Body == nil {
		return errors.New("missing form body")
	}
	mediaType, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return http.ErrNotMultipart
	}
	boundary, present := parameters["boundary"]
	if !present {
		return http.ErrMissingBoundary
	}
	reader := newArtifactMultipartReader(r.Body, boundary)
	form := &multipart.Form{
		Value: make(map[string][]string),
		File:  make(map[string][]*multipart.FileHeader),
	}
	for {
		part, err := reader.nextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := part.formName()
		if name == "" {
			continue
		}
		filename := part.fileName()
		if filename == "" {
			var value bytes.Buffer
			if _, err := value.ReadFrom(part); err != nil {
				return err
			}
			form.Value[name] = append(form.Value[name], value.String())
			continue
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			return err
		}
		if name == "file" && len(form.File[name]) == 0 {
			header := make(map[string][]string, 1)
			if contentType := part.header.Get("Content-Type"); contentType != "" {
				header["Content-Type"] = []string{contentType}
			}
			form.File[name] = []*multipart.FileHeader{{Filename: filename, Header: header}}
		}
	}
	if r.PostForm == nil {
		r.PostForm = make(map[string][]string)
	}
	for name, values := range form.Value {
		r.Form[name] = append(r.Form[name], values...)
		r.PostForm[name] = append(r.PostForm[name], values...)
	}
	r.MultipartForm = form
	return nil
}
