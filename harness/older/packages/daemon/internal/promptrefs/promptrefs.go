package promptrefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Kind int

const (
	TaskAgents Kind = iota
	Skills
	kinds
)

var Kinds = [kinds]Kind{TaskAgents, Skills}

var namePattern = [kinds]string{
	TaskAgents: `[a-z0-9][a-z0-9._-]*`,
	Skills:     `[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?`,
}

var (
	reference = [kinds]*regexp.Regexp{
		TaskAgents: regexp.MustCompile(`agent="(` + namePattern[TaskAgents] + `)"`),
		Skills:     regexp.MustCompile(`skill://(` + namePattern[Skills] + `)`),
	}
	whole = [kinds]*regexp.Regexp{
		TaskAgents: regexp.MustCompile(`^` + namePattern[TaskAgents] + `$`),
		Skills:     regexp.MustCompile(`^` + namePattern[Skills] + `$`),
	}
)

var variable = [kinds]string{TaskAgents: "LEGION_PROMPT_AGENTS", Skills: "LEGION_PROMPT_SKILLS"}

func (k Kind) Variable() string { return variable[k] }

type Names [kinds]map[string][]string

func New() Names {
	var names Names
	for i := range names {
		names[i] = map[string][]string{}
	}
	return names
}

func (names Names) add(kind Kind, name, file string) {
	if !slices.Contains(names[kind][name], file) {
		names[kind][name] = append(names[kind][name], file)
	}
}

func (names Names) Text(file string, body []byte) {
	for _, kind := range Kinds {
		for _, match := range reference[kind].FindAllSubmatch(body, -1) {
			names.add(kind, string(match[1]), file)
		}
	}
}

func (names Names) Collect(base, dir string) error {
	under, err := filepath.Rel(base, dir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	return filepath.WalkDir(resolved, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(resolved, path)
		if err != nil {
			return err
		}
		names.Text(filepath.Join(under, rel), body)
		return nil
	})
}

func (names Names) Merge(other Names) {
	for _, kind := range Kinds {
		for name, files := range other[kind] {
			for _, file := range files {
				names.add(kind, name, file)
			}
		}
	}
}

func (names Names) Zero() bool {
	for _, named := range names {
		if named != nil {
			return false
		}
	}
	return true
}

func (names Names) Encode() string {
	encoded := map[string]map[string][]string{}
	for _, kind := range Kinds {
		encoded[kind.Variable()] = names[kind]
	}
	raw, _ := json.Marshal(encoded)
	return string(raw)
}

func Decode(raw string) (Names, error) {
	read := New()
	seen := map[Kind]bool{}
	dec := json.NewDecoder(strings.NewReader(raw))
	err := members(dec, "the encoding", func(key string) error {
		kind := Kind(slices.Index(variable[:], key))
		switch {
		case kind < 0:
			return errors.New("unknown kind " + key)
		case seen[kind]:
			return errors.New(key + " appears twice")
		}
		seen[kind] = true
		return members(dec, key, func(name string) error {
			switch _, twice := read[kind][name]; {
			case twice:
				return fmt.Errorf("%s name %s appears twice", key, name)
			case !whole[kind].MatchString(name):
				return fmt.Errorf("%s name %q is not one a prompt can write", key, name)
			}
			var files []string
			if err := dec.Decode(&files); err != nil {
				return fmt.Errorf("%s name %s: %w", key, name, err)
			}
			if len(files) == 0 {
				return fmt.Errorf("%s name %s is named by no file", key, name)
			}
			for _, file := range files {
				read.add(kind, name, file)
			}
			return nil
		})
	})
	if err == nil {
		switch _, next := dec.Token(); {
		case next == io.EOF:
		case next == nil:
			err = errors.New("more than one JSON value")
		default:
			err = errors.New("trailing data after the object")
		}
	}
	for _, kind := range Kinds {
		if err == nil && !seen[kind] {
			err = errors.New("no " + kind.Variable())
		}
	}
	if err != nil {
		return Names{}, fmt.Errorf("the role prompt references %q are not promptrefs.Encode's encoding: %w", raw, err)
	}
	return read, nil
}

func members(dec *json.Decoder, what string, member func(key string) error) error {
	open, err := dec.Token()
	if err != nil {
		return err
	}
	if open != json.Delim('{') {
		return fmt.Errorf("%s is %s, not an object", what, scalarKind(open))
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		if err := member(key.(string)); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func scalarKind(value any) string {
	if value == nil {
		return "null"
	}
	switch value.(type) {
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case json.Delim:
		return "an array"
	}
	panic(fmt.Sprintf("promptrefs: scalarKind: %#v is not a shape members can hand it", value))
}
