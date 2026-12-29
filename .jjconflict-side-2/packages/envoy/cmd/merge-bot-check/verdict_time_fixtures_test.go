package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type verdictFixtureEdit struct {
	Path   []any           `json:"path"`
	Remove bool            `json:"remove"`
	Splice []int           `json:"splice"`
	Value  json.RawMessage `json:"value"`
}

func verdictFixtureNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("testdata", "verdict-time"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		file := entry.Name()
		if entry.IsDir() || file == "source-manifest.json" || !strings.HasSuffix(file, ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(strings.TrimSuffix(file, ".json"), ".patch"))
	}
	return names
}

func verdictFixtureData(t *testing.T, name string) []byte {
	t.Helper()
	dir := filepath.Join("testdata", "verdict-time")
	data, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err == nil {
		return data
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(dir, name+".patch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var patch struct {
		Base  string               `json:"base"`
		Edits []verdictFixtureEdit `json:"edits"`
	}
	read := func(input []byte, dest any) {
		decoder := json.NewDecoder(bytes.NewReader(input))
		decoder.UseNumber()
		if err := decoder.Decode(dest); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	read(data, &patch)
	if filepath.Base(patch.Base) != patch.Base || strings.HasSuffix(patch.Base, ".patch.json") {
		t.Fatalf("%s: invalid base %q", name, patch.Base)
	}
	data, err = os.ReadFile(filepath.Join(dir, patch.Base))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	read(data, &value)
	for _, edit := range patch.Edits {
		var replacement any
		if !edit.Remove {
			read(edit.Value, &replacement)
		}
		value, err = editVerdictFixture(value, edit.Path, edit, replacement)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	data, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func editVerdictFixture(node any, path []any, edit verdictFixtureEdit, replacement any) (any, error) {
	if len(path) == 0 {
		if edit.Splice == nil {
			return replacement, nil
		}
		list, ok := node.([]any)
		inserted, inserting := replacement.([]any)
		if !ok || !inserting || len(edit.Splice) != 2 {
			return nil, fmt.Errorf("invalid splice at %v", edit.Path)
		}
		start, count := edit.Splice[0], edit.Splice[1]
		if start < 0 || count < 0 || start > len(list) || count > len(list)-start {
			return nil, fmt.Errorf("splice outside array at %v", edit.Path)
		}
		out := make([]any, 0, len(list)+len(inserted)-count)
		out = append(out, list[:start]...)
		out = append(out, inserted...)
		return append(out, list[start+count:]...), nil
	}
	switch part := path[0].(type) {
	case string:
		fields, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected object at %v", edit.Path)
		}
		if edit.Remove && len(path) == 1 {
			delete(fields, part)
			return fields, nil
		}
		value, err := editVerdictFixture(fields[part], path[1:], edit, replacement)
		fields[part] = value
		return fields, err
	case json.Number:
		list, ok := node.([]any)
		index, err := strconv.Atoi(string(part))
		if !ok || err != nil || index < 0 || index >= len(list) {
			return nil, fmt.Errorf("invalid index at %v", edit.Path)
		}
		value, err := editVerdictFixture(list[index], path[1:], edit, replacement)
		list[index] = value
		return list, err
	default:
		return nil, fmt.Errorf("invalid path %v", edit.Path)
	}
}
