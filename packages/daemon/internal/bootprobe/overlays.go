package bootprobe

import (
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
)

const overlaySharedStorePrefix = "probe-image: overlay-shared-store="

// OverlaySharedStoreLine carries explicit per-file verdicts, never overlay values.
// Keep it adjacent to OKLine: the daemon reads a bounded tail of the probe log.
// An oversized report is deliberately incomplete, so it cannot certify any arm.
func OverlaySharedStoreLine(files map[string]bool) string {
	if files == nil {
		files = map[string]bool{}
	}
	encoded, _ := json.Marshal(files)
	if len(encoded) > 48*1024 {
		encoded = []byte("{}")
	}
	return overlaySharedStorePrefix + string(encoded)
}

// OverlaySharedStore reads exactly one complete, typed report. Missing, duplicate,
// malformed and unknown verdicts supply no usable classification. In particular,
// JSON null must not decode as the boolean false (a safe verdict).
func OverlaySharedStore(output string) (map[string]bool, error) {
	var encoded string
	found := false
	for line := range strings.SplitSeq(output, "\n") {
		rest, ok := strings.CutPrefix(line, overlaySharedStorePrefix)
		if !ok {
			continue
		}
		if found {
			return nil, errors.New("duplicate overlay classification report")
		}
		found, encoded = true, rest
	}
	if !found {
		return nil, errors.New("missing overlay classification report")
	}
	decoder := json.NewDecoder(strings.NewReader(encoded))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("malformed overlay classification report")
	}
	files := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, errors.New("malformed overlay classification path")
		}
		path, ok := token.(string)
		if !ok || !filepath.IsAbs(path) {
			return nil, errors.New("invalid overlay classification path")
		}
		if _, exists := files[path]; exists {
			return nil, errors.New("duplicate overlay classification path")
		}
		token, err = decoder.Token()
		shared, ok := token.(bool)
		if err != nil || !ok {
			return nil, errors.New("unknown overlay classification verdict")
		}
		files[path] = shared
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("incomplete overlay classification report")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("malformed overlay classification tail")
	}
	return files, nil
}
