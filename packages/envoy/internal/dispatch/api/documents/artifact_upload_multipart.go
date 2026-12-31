package documents

import (
	"bufio"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

func readMultipartActor(r *http.Request, parameters map[string]string) (*apicode.Refused, error) {
	boundary, present := parameters["boundary"]
	if !present {
		return nil, http.ErrMissingBoundary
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
		name := part.formName()
		if name == "" {
			continue
		}
		memory -= int64(len(name)) + 200
		if memory < 0 {
			return nil, multipart.ErrMessageTooLarge
		}
		if part.fileName() != "" {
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
