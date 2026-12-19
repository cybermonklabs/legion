// Package fixturetext is test support for redaction fixtures. A credential-shaped value is
// stored as {"parts": [...]}, and only the test joins it, before calling a cleaner.
package fixturetext

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Join returns JSON with each parts-valued text joined, leaving every other value as supplied.
// The R44 comparison writes this result into the old readers' temporary fixture directory, so
// their unchanged code still reads plain strings.
func Join(raw []byte) ([]byte, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw[decoder.InputOffset():])) != 0 {
		return nil, fmt.Errorf("fixture holds more than one JSON value")
	}
	var join func(any) (any, error)
	join = func(value any) (any, error) {
		switch value := value.(type) {
		case []any:
			for i, member := range value {
				joined, err := join(member)
				if err != nil {
					return nil, err
				}
				value[i] = joined
			}
		case map[string]any:
			if parts, ok := value["parts"]; ok {
				list, ok := parts.([]any)
				if !ok || len(value) != 1 {
					return nil, fmt.Errorf("fixture text must hold only string parts")
				}
				var text strings.Builder
				for _, part := range list {
					part, ok := part.(string)
					if !ok {
						return nil, fmt.Errorf("fixture text must hold only string parts")
					}
					text.WriteString(part)
				}
				return text.String(), nil
			}
			for key, member := range value {
				joined, err := join(member)
				if err != nil {
					return nil, err
				}
				value[key] = joined
			}
		}
		return value, nil
	}
	joined, err := join(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(joined)
}

// Decode reads joined fixture values into the same plain-string types the tests used before.
func Decode(raw []byte, into any) error {
	joined, err := Join(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(joined, into)
}

// Answers adapts actual text to each want's stored representation, in the table's order.
// It returns a parts-valued want only when the actual text equals its joined value; otherwise
// it returns the actual text, so contracttest.Cases still fails, naming the case and its want.
// Plain wants go through the same comparison. Each caller makes one adapter per Cases call.
func Answers(t testing.TB, path string) func(testing.TB, string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []struct {
			Want json.RawMessage `json:"want"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	index := 0
	return func(t testing.TB, actual string) any {
		t.Helper()
		if index >= len(table.Cases) {
			t.Fatalf("%s: no want for answer %d", path, index)
		}
		want := table.Cases[index].Want
		index++
		var text string
		if err := Decode(want, &text); err != nil {
			t.Fatalf("%s: decode the case's want %s: %v", path, want, err)
		}
		if actual == text {
			return want
		}
		return actual
	}
}
