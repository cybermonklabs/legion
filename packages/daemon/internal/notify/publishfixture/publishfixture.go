// Package publishfixture is the format of one captured answer of the Envoy listener's publish
// route, a fixture <id>.json of internal/notify/testdata/publish (its README.md says what each
// member holds), with its one writer, Write, which the capture program publishcapture writes each
// fixture with, and its one reader, Read, which the tests read each fixture with. It imports
// nothing from package notify, whose tests import it.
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

// inlineBodyLimit is the largest request body a fixture holds inline. Write saves a larger one,
// such as the 4.5 MiB, 1.5 MiB and 1 MiB publishes of 413-body, 413-too-large-before-role and
// 413-forward-too-large, gzipped in a file of its own beside the fixture, which keeps every
// fixture under the repository's 2 MiB file bound.
const inlineBodyLimit = 256 << 10

// Fixture is one answer the listener's publish route gave, the request that drew it, and where
// both came from.
type Fixture struct {
	// Answer is the answer's id, which names the file: <Answer>.json.
	Answer string `json:"answer"`
	// Listener is the commit of the listener that answered.
	Listener string `json:"listener"`
	// Base is the commit the capture program was built at, whose Publish sent the request.
	Base string `json:"base"`
	// Command is the capture command that made the fixture.
	Command string `json:"command"`
	// Run is the Job or run that made the fixture.
	Run      string   `json:"run"`
	Request  Request  `json:"request"`
	Response Response `json:"response"`
}

// Request is the request the publish sent. Body is its JSON body, indented as the fixture is, or
// BodyGzip names the file beside the fixture that holds the body gzipped. BodySHA256 is the hex
// SHA-256 of the body's bytes as Read gives them: Body compacted, or the file's bytes ungzipped.
type Request struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Headers    map[string]string `json:"headers"`
	Body       json.RawMessage   `json:"body,omitempty"`
	BodyGzip   string            `json:"body_gzip,omitempty"`
	BodySHA256 string            `json:"body_sha256"`
}

// Response is the listener's answer: its status, every header but Date with each one's values
// joined by ", ", and its body.
type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Write writes fixture to dir as <Answer>.json, with body, the bytes of the request body, saved
// so that Read gives them back: inline as Request.Body where body is no larger than
// inlineBodyLimit, else gzipped in <Answer>.request.json.gz beside the fixture, which
// Request.BodyGzip names. It sets Request.BodySHA256 to body's digest, and Request.Body and
// Request.BodyGzip whatever fixture held in them. The fixture is indented by two spaces and
// written with no HTML escaping, so a response body's "<" and "&" read as the listener wrote
// them; an inline body keeps the escapes its own encoding gave it, which Read's compacting leaves.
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

// Read decodes the fixture <id>.json in dir, and reads the bytes of the request body it saved: its
// inline body compacted (json.Compact), which takes away the fixture's indentation, or the file in
// dir that body_gzip names, ungzipped. A member that Fixture has no field for, or anything after the
// fixture's one JSON value, is an error, so no member of a fixture goes unread. Where the fixture
// decodes but its request body cannot be read, Read answers the fixture with the error.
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

// sentBody is the bytes of the request's body: Body compacted, or the file in dir that BodyGzip
// names, ungzipped.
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
