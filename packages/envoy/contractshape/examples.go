package contractshape

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed ci_lane_examples/*.json
var examples embed.FS

type KindExample struct {
	Subject  string
	Headers  map[string]string
	Envelope json.RawMessage
	Payload  json.RawMessage
	Exempt   []string
}

type exampleFile struct {
	Subject     string            `json:"subject"`
	Headers     map[string]string `json:"headers"`
	Envelope    json.RawMessage   `json:"envelope"`
	Payload     json.RawMessage   `json:"payload"`
	ExemptPaths []string          `json:"exempt_paths"`
}

func Example(kind string) (KindExample, error) {
	raw, err := examples.ReadFile("ci_lane_examples/" + kind + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return KindExample{}, fmt.Errorf("no example of kind %q in ci_lane_examples", kind)
	}
	if err != nil {
		return KindExample{}, err
	}
	var file exampleFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return KindExample{}, fmt.Errorf("ci_lane_examples/%s.json: %w", kind, err)
	}
	if len(file.Envelope) == 0 || len(file.Payload) == 0 {
		return KindExample{}, fmt.Errorf("ci_lane_examples/%s.json holds no envelope or no payload", kind)
	}
	out := KindExample{Subject: file.Subject, Headers: file.Headers, Envelope: file.Envelope, Payload: file.Payload}
	for _, path := range file.ExemptPaths {
		rest, ok := strings.CutPrefix(path, "payload")
		if !ok || (rest != "" && !strings.HasPrefix(rest, ".")) {
			return KindExample{}, fmt.Errorf("ci_lane_examples/%s.json: exempt path %q is not in the payload", kind, path)
		}
		if rest == "" {
			rest = "."
		}
		out.Exempt = append(out.Exempt, rest)
	}
	return out, nil
}
