package publishfixture

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const inlineBodyLimit = 256 << 10

type Fixture struct {
	Answer   string   `json:"answer"`
	Listener string   `json:"listener"`
	Base     string   `json:"base"`
	Command  string   `json:"command"`
	Run      string   `json:"run"`
	Request  Request  `json:"request"`
	Response Response `json:"response"`
}

type Request struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Headers    map[string]string `json:"headers"`
	Body       json.RawMessage   `json:"body,omitempty"`
	BodyGzip   string            `json:"body_gzip,omitempty"`
	BodySHA256 string            `json:"body_sha256"`
}

type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func Write(dir string, fixture Fixture, body []byte) error {
	digest := sha256.Sum256(body)
	fixture.Request.BodySHA256 = hex.EncodeToString(digest[:])
	fixture.Request.Body, fixture.Request.BodyGzip = nil, ""
	if len(body) > inlineBodyLimit {
		fixture.Request.BodyGzip = fixture.Answer + ".request.json.gz"
		var zipped bytes.Buffer
		writer := gzip.NewWriter(&zipped)
		if _, err := writer.Write(body); err != nil {
			return err
		}
		if err := writer.Close(); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, fixture.Request.BodyGzip), zipped.Bytes(), 0o644); err != nil {
			return err
		}
	} else {
		fixture.Request.Body = body
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(fixture); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, fixture.Answer+".json"), encoded.Bytes(), 0o644)
}

func Read(dir, id string) (Fixture, []byte, error) {
	path := filepath.Join(dir, id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Fixture{}, nil, err
	}
	var fixture Fixture
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		return Fixture{}, nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Fixture{}, nil, fmt.Errorf("decode %s: it holds more than one JSON value", path)
	}
	body, err := fixture.Request.sentBody(dir)
	if err != nil {
		return fixture, nil, fmt.Errorf("read the request body of %s: %w", path, err)
	}
	return fixture, body, nil
}

func (r Request) sentBody(dir string) ([]byte, error) {
	if r.BodyGzip == "" {
		var compact bytes.Buffer
		if err := json.Compact(&compact, r.Body); err != nil {
			return nil, err
		}
		return compact.Bytes(), nil
	}
	file, err := os.Open(filepath.Join(dir, r.BodyGzip))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
