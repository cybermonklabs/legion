package dispatchtool

import (
	"bytes"
	"encoding/json"
	"os"
)

const (
	rolloutChunkBytes   = 256 << 10
	rolloutLineMaxBytes = 1 << 20
)

var turnContextMark = []byte(`"turn_context"`)

func latestTurnCwd(path string) string {
	if path == "" {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	end := info.Size()
	var pending []byte
	dropping := false
	for end > 0 {
		size := min(end, rolloutChunkBytes)
		chunk := make([]byte, size)
		if _, err := file.ReadAt(chunk, end-size); err != nil {
			return ""
		}
		end -= size
		if dropping {
			cut := bytes.LastIndexByte(chunk, '\n')
			if cut < 0 {
				continue
			}
			dropping, chunk, pending = false, chunk[:cut], nil
		}
		joined := append(chunk, pending...)
		lines := bytes.Split(joined, []byte{'\n'})
		first := 0
		if end > 0 {
			first = 1
		}
		for i := len(lines) - 1; i >= first; i-- {
			if cwd := turnContextCwd(lines[i]); cwd != "" {
				return cwd
			}
		}
		pending = nil
		if end > 0 {
			pending = lines[0]
			if len(pending) > rolloutLineMaxBytes {
				dropping, pending = true, nil
			}
		}
	}
	return ""
}

func turnContextCwd(line []byte) string {
	if !bytes.Contains(line, turnContextMark) {
		return ""
	}
	var row struct {
		Type    string `json:"type"`
		Payload struct {
			Cwd any `json:"cwd"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "turn_context" {
		return ""
	}
	cwd, _ := row.Payload.Cwd.(string)
	return cwd
}
