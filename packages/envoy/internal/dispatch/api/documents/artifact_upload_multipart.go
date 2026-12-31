package documents

import (
	"bufio"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

var mediaTypeParameter = regexp.MustCompile(`(?s);([^;=]*)=[^;"]*(?:"(?:[^"\\]|\\.)*")?`)

// multipartBoundary reads the boundary from a media type that mime.ParseMediaType takes. As net/http
// does for the first upload, and as mime.ParseMediaType does not, it passes over boundary*=.
func multipartBoundary(mediaType string) (string, error) {
	for _, parameter := range mediaTypeParameter.FindAllStringSubmatch(mediaType, -1) {
		if strings.EqualFold(strings.TrimSpace(parameter[1]), "boundary") {
			_, values, err := mime.ParseMediaType("multipart/form-data" + parameter[0])
			return values["boundary"], err
		}
	}
	return "", http.ErrMissingBoundary
}

func readMultipartActor(r *http.Request) (*apicode.Refused, error) {
	boundary, err := multipartBoundary(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	var actor *string
	var unstorable *apicode.Refused
	var invalidField string
	textReader := bufio.NewReader(nil)
	counts := newArtifactMultipartCount()
	defer counts.close()
	memory, fileMemory := int64(11<<20), int64(1<<20)
	reader := newArtifactMultipartReader(r.Body, boundary)
	for {
		part, err := reader.nextPart(memory, counts)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := part.names.FormName()
		if name == "" {
			continue
		}
		memory -= int64(len(name)) + 200
		if memory < 0 {
			return nil, multipart.ErrMessageTooLarge
		}
		if part.names.FileName() != "" {
			memory -= part.headerSize + 200 + 100
			if memory < 0 {
				return nil, multipart.ErrMessageTooLarge
			}
			size, err := io.CopyN(io.Discard, part, fileMemory+1)
			if err != nil && err != io.EOF {
				return nil, err
			}
			if size > fileMemory {
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, err
				}
			} else {
				fileMemory -= size
				memory -= size
			}
			continue
		}
		var value *strings.Builder
		keepActor := name == "actor" && actor == nil && len(r.Form["actor"]) == 0
		limited := io.LimitedReader{R: part, N: memory + 1}
		var source io.Reader = &limited
		if keepActor {
			value = &strings.Builder{}
			source = io.TeeReader(source, value)
		}
		if unstorable == nil || name < invalidField {
			textReader.Reset(source)
			refusal, err := core.UnstorableTextReader(nuljson.NulEscaped(name), textReader)
			if limited.N == 0 {
				return nil, multipart.ErrMessageTooLarge
			}
			if err != nil {
				return nil, err
			}
			if refusal != nil {
				unstorable, invalidField = refusal, name
			}
			source = textReader
		}
		_, err = io.Copy(io.Discard, source)
		if limited.N == 0 {
			return nil, multipart.ErrMessageTooLarge
		}
		if err != nil {
			return nil, err
		}
		memory = limited.N - 1
		if keepActor {
			actor = new(value.String())
		}
	}
	if actor != nil {
		r.Form.Set("actor", *actor)
	}
	return unstorable, nil
}
