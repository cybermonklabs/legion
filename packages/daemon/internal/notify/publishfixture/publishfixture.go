// Package publishfixture is the format of one captured answer of the Envoy listener's publish
// route, a fixture <id>.json of internal/notify/testdata/publish (its README.md says what each
// member holds), and the one reader of it. It imports nothing from package notify, whose tests
// import it.
package publishfixture

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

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
