package api

import (
	"io"
	"mime"
	"net/http"
	"strings"
)

func readMultipartActor(r *http.Request) error {
	_, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return http.ErrNotMultipart
	}
	boundary, present := parameters["boundary"]
	if !present {
		return http.ErrMissingBoundary
	}
	var actor *string
	reader := newArtifactMultipartReader(r.Body, boundary)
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
		if name == "actor" && part.fileName() == "" && actor == nil && len(r.Form["actor"]) == 0 {
			var value strings.Builder
			if _, err := io.Copy(&value, part); err != nil {
				return err
			}
			actor = new(value.String())
			continue
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			return err
		}
	}
	if actor != nil {
		r.Form.Set("actor", *actor)
	}
	return nil
}
