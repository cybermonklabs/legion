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

// KindExample is a lane kind's example message: its subject, its NATS headers, its envelope (whose
// "payload" is the payload as a JSON string, as the producer publishes it), the payload as a JSON
// document, and the payload paths left out of the comparison (Shape's paths, from the example's
// exempt_paths "payload.<path>"), each with all it holds. (The plan names the type Example, as the
// function that reads it; Go cannot hold both names.)
type KindExample struct {
	Subject  string
	Headers  map[string]string
	Envelope json.RawMessage
	Payload  json.RawMessage
	Exempt   []string
}

// exampleFile is the part of ci_lane_examples/<kind>.json that Example reads; the file holds the
// example's notes beside it (pr, payload_rule, example_time).
type exampleFile struct {
	Subject     string            `json:"subject"`
	Headers     map[string]string `json:"headers"`
	Envelope    json.RawMessage   `json:"envelope"`
	Payload     json.RawMessage   `json:"payload"`
	ExemptPaths []string          `json:"exempt_paths"`
}

// Example reads kind's example (ci_lane_examples/<kind>.json). It fails for a kind with no example,
// for an example with no envelope or no payload, and for an exempt path outside the payload or that
// is the whole payload.
func Example(kind string) (KindExample, error) {
	raw, err := examples.ReadFile("ci_lane_examples/" + kind + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return KindExample{}, fmt.Errorf("no example of kind %q in ci_lane_examples", kind)
	}
	if err != nil {
		return KindExample{}, err
	}
	return parseExample(kind, raw)
}

// parseExample reads raw, the file ci_lane_examples/<kind>.json.
func parseExample(kind string, raw []byte) (KindExample, error) {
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
			// Exempting the whole payload would leave nothing to compare.
			return KindExample{}, fmt.Errorf("ci_lane_examples/%s.json: exempt path %q leaves out the whole payload", kind, path)
		}
		out.Exempt = append(out.Exempt, rest)
	}
	return out, nil
}
