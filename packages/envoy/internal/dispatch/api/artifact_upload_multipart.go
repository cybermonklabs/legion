package api

import (
	"bufio"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

func readMultipartActor(r *http.Request) (*apiError, error) {
	_, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, http.ErrNotMultipart
	}
	boundary, present := parameters["boundary"]
	if !present {
		return nil, http.ErrMissingBoundary
	}
	var actor *string
	var unstorable *apiError
	var invalidField string
	textReader := bufio.NewReader(nil)
	reader := newArtifactMultipartReader(r.Body, boundary)
	for {
		part, err := reader.nextPart()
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
		if part.fileName() != "" {
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, err
			}
			continue
		}
		var value *strings.Builder
		keepActor := name == "actor" && actor == nil && len(r.Form["actor"]) == 0
		var source io.Reader = part
		if keepActor {
			value = &strings.Builder{}
			source = io.TeeReader(source, value)
		}
		if unstorable == nil || name < invalidField {
			textReader.Reset(source)
			refusal, err := unstorableTextReader(nuljson.NulEscaped(name), textReader)
			if err != nil {
				return nil, err
			}
			if refusal != nil {
				unstorable, invalidField = refusal, name
			}
			source = textReader
		}
		if _, err := io.Copy(io.Discard, source); err != nil {
			return nil, err
		}
		if keepActor {
			actor = new(value.String())
		}
	}
	if actor != nil {
		r.Form.Set("actor", *actor)
	}
	return unstorable, nil
}
