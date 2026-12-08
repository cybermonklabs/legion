// Package replayfixture writes and reads the recordings of the contracts-test-replay entry.
package replayfixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/contracttest"
)

const ID = "contracts-test-replay"
const PinFile = "packages/envoy/contracttest/testdata/register/contracts-test-replay.pin"

// recording is this fixture's own wire shape, not a copy of another entry's model.
type recording struct {
	Pin string `json:"pin"`
}

// Read decodes one fixed recording of either fixture pin.
func Read(data []byte) error {
	var value recording
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	if value.Pin != "fixture:replay/test@1" && value.Pin != "fixture:replay/test@2" {
		return fmt.Errorf("unknown fixture pin %q", value.Pin)
	}
	return nil
}

// Record reads the fixture's pin file under root and writes the fixed recording of that pin.
func Record(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, PinFile))
	if err != nil {
		return "", err
	}
	pin := strings.TrimSpace(string(data))
	rendered, err := json.MarshalIndent(recording{Pin: pin}, "", "  ")
	if err != nil {
		return "", err
	}
	if err := Read(rendered); err != nil {
		return "", err
	}
	path := filepath.Join(root, contracttest.ReplayDirectory(ID, pin), "answer.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(rendered, '\n'), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
