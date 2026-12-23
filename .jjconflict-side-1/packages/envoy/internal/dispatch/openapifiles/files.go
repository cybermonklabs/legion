// Package openapifiles stores an OpenAPI snapshot one path and component per file.
// The assembled JSON is a build output; the entries keep API changes reviewable.
package openapifiles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func Directory(path string) string { return strings.TrimSuffix(path, ".json") }

func encode(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	return append(data, '\n'), err
}

// Split keeps the document's fixed metadata separate from each independently editable entry.
func Split(data []byte) (map[string][]byte, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	var paths map[string]json.RawMessage
	if err := json.Unmarshal(document["paths"], &paths); err != nil {
		return nil, err
	}
	var components map[string]map[string]json.RawMessage
	if err := json.Unmarshal(document["components"], &components); err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	put := func(name string, value any) error {
		rendered, err := encode(value)
		if err == nil {
			files[name] = rendered
		}
		return err
	}
	for name, value := range paths {
		if err := put(filepath.Join("paths", url.PathEscape(name)+".json"), value); err != nil {
			return nil, err
		}
	}
	for section, entries := range components {
		for name, value := range entries {
			if err := put(filepath.Join("components", url.PathEscape(section), url.PathEscape(name)+".json"), value); err != nil {
				return nil, err
			}
		}
		components[section] = map[string]json.RawMessage{}
	}
	metadata, err := json.Marshal(components)
	if err != nil {
		return nil, err
	}
	document["components"] = metadata
	document["paths"] = json.RawMessage(`{}`)
	if err := put("metadata.json", document); err != nil {
		return nil, err
	}
	return files, nil
}

func entries(path string) (map[string][]byte, error) {
	directory := Directory(path)
	files := make(map[string][]byte)
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if filepath.Ext(path) != ".json" {
			return fmt.Errorf("unexpected OpenAPI entry %s", path)
		}
		name, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		files[name], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, ok := files["metadata.json"]; !ok {
		return nil, fmt.Errorf("%s has no metadata.json", directory)
	}
	return files, nil
}

// Read assembles the committed entries, without requiring Bun or a generated JSON file.
func Read(path string) ([]byte, error) {
	files, err := entries(path)
	if err != nil {
		return nil, err
	}
	return Assemble(files)
}

// Assemble joins an entry set, including one read from a historical git archive.
func Assemble(files map[string][]byte) ([]byte, error) {
	var err error
	var document map[string]json.RawMessage
	if err := json.Unmarshal(files["metadata.json"], &document); err != nil {
		return nil, err
	}
	paths := make(map[string]json.RawMessage)
	var components map[string]map[string]json.RawMessage
	if err := json.Unmarshal(document["components"], &components); err != nil {
		return nil, err
	}
	for name, data := range files {
		if name == "metadata.json" {
			continue
		}
		parts := strings.Split(filepath.ToSlash(name), "/")
		key, err := url.PathUnescape(strings.TrimSuffix(parts[len(parts)-1], ".json"))
		if err != nil {
			return nil, err
		}
		switch {
		case len(parts) == 2 && parts[0] == "paths":
			paths[key] = data
		case len(parts) == 3 && parts[0] == "components":
			section, err := url.PathUnescape(parts[1])
			if err != nil {
				return nil, err
			}
			if components[section] == nil {
				return nil, fmt.Errorf("unknown component section %s", section)
			}
			components[section][key] = data
		default:
			return nil, fmt.Errorf("unexpected OpenAPI entry %s", name)
		}
	}
	document["paths"], err = json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	document["components"], err = json.Marshal(components)
	if err != nil {
		return nil, err
	}
	// The emitter's root is a struct, not an alphabetically sorted JSON map.
	// Raw entry values preserve the OpenAPI library's field order (default responses first).
	return encode(struct {
		OpenAPI    json.RawMessage `json:"openapi"`
		Info       json.RawMessage `json:"info"`
		Paths      json.RawMessage `json:"paths"`
		Components json.RawMessage `json:"components"`
	}{document["openapi"], document["info"], document["paths"], document["components"]})
}

// Check detects changed, missing and surplus entries, rather than comparing a stale aggregate.
func Check(path string, data []byte) error {
	want, err := Split(data)
	if err != nil {
		return err
	}
	got, err := entries(path)
	if err != nil {
		return err
	}
	for name, expected := range want {
		if !bytes.Equal(got[name], expected) {
			return fmt.Errorf("%s is stale: regenerate with envoy-dispatch openapi", filepath.Join(Directory(path), name))
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("%s is no longer emitted", filepath.Join(Directory(path), name))
		}
	}
	return nil
}

// Write updates entries and removes only JSON entries the emitter no longer produces.
func Write(path string, data []byte) error {
	files, err := Split(data)
	if err != nil {
		return err
	}
	directory := Directory(path)
	if _, err := os.Stat(directory); err == nil {
		old, err := entries(path)
		if err != nil {
			return err
		}
		for name := range old {
			if _, ok := files[name]; !ok {
				if err := os.Remove(filepath.Join(directory, name)); err != nil {
					return err
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for name, rendered := range files {
		destination := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(destination, rendered, 0o644); err != nil {
			return err
		}
	}
	return nil
}
