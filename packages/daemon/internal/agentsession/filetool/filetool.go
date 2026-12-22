// Package filetool runs the built-in file tools inside legion-toolwrap's held child,
// so files are accessed as the tool user in the workspace.
// It imports only the standard library to keep the tool supervisor small.
package filetool

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

const (
	Read       = "read"
	Write      = "write"
	Edit       = "edit"
	ApplyPatch = "apply_patch"
)

// Check validates the arguments and any patch syntax without touching the workspace.
func Check(name string, args json.RawMessage) error {
	switch name {
	case Read:
		_, err := decode[readArgs](args)
		return err
	case Write:
		_, err := decode[writeArgs](args)
		return err
	case Edit:
		_, err := decode[editArgs](args)
		return err
	case ApplyPatch:
		a, err := decode[patchArgs](args)
		if err != nil {
			return err
		}
		_, err = parsePatch(a.Input)
		return err
	}
	return fmt.Errorf("no file tool %q", name)
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (a readArgs) missing() string {
	if a.Path == "" {
		return "path"
	}
	return ""
}

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (a writeArgs) missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.Content == nil:
		return "content"
	}
	return ""
}

type editArgs struct {
	Path       string  `json:"path"`
	OldString  *string `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

func (a editArgs) missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.OldString == nil:
		return "old_string"
	case a.NewString == nil:
		return "new_string"
	}
	return ""
}

type patchArgs struct {
	Input string `json:"input"`
}

func (a patchArgs) missing() string {
	if a.Input == "" {
		return "input"
	}
	return ""
}

type required interface{ missing() string }

func decode[T required](args json.RawMessage) (T, error) {
	v, err := DecodeArguments[T](args)
	if err != nil {
		return v, fmt.Errorf("the arguments do not fit the tool: %w", err)
	}
	if name := v.missing(); name != "" {
		return v, fmt.Errorf("the arguments miss %s", name)
	}
	return v, nil
}

var argumentFields sync.Map // reflect.Type -> map[string]int

// DecodeArguments reads a flat, tagged tool argument struct. JSON field names are exact and may
// appear once: otherwise a hook that reads an object by key can check a different value from the
// tool's struct decoder.
func DecodeArguments[T any](args json.RawMessage) (T, error) {
	var value T
	dest := reflect.ValueOf(&value).Elem()
	typ := dest.Type()
	fields, ok := argumentFields.Load(typ)
	if !ok {
		if typ.Kind() != reflect.Struct {
			return value, fmt.Errorf("tool arguments need a struct, got %s", typ)
		}
		byName := make(map[string]int, typ.NumField())
		for i := range typ.NumField() {
			field := typ.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.IsExported() && name != "" && name != "-" {
				byName[name] = i
			}
		}
		fields, _ = argumentFields.LoadOrStore(typ, byName)
	}
	byName := fields.(map[string]int)
	dec := json.NewDecoder(bytes.NewReader(args))
	open, err := dec.Token()
	if err != nil {
		return value, err
	}
	if open != json.Delim('{') {
		return value, errors.New("the arguments must be a JSON object")
	}
	var small [8]bool
	seen := small[:]
	if typ.NumField() > len(seen) {
		seen = make([]bool, typ.NumField())
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return value, err
		}
		name, ok := token.(string)
		if !ok {
			return value, errors.New("expected a JSON field name")
		}
		index, ok := byName[name]
		if !ok {
			return value, fmt.Errorf("unknown field %q", name)
		}
		if seen[index] {
			return value, fmt.Errorf("duplicate field %q", name)
		}
		seen[index] = true
		if err := dec.Decode(dest.Field(index).Addr().Interface()); err != nil {
			return value, fmt.Errorf("field %q: %w", name, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return value, err
	}
	if len(bytes.TrimSpace(args[dec.InputOffset():])) != 0 {
		return value, errors.New("unexpected data after the JSON object")
	}
	return value, nil
}

// Main reads the call's arguments on stdin inside the held child. It returns 0 for a
// completed call or 1 for a refusal whose reason it wrote to stdout.
func Main(name string, stdin io.Reader, stdout io.Writer) int {
	args, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stdout, "%s: read the arguments: %v\n", name, err)
		return 1
	}
	out := bufio.NewWriter(stdout)
	defer out.Flush()
	if err := Run(name, args, out); err != nil {
		fmt.Fprintf(out, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

// Run executes a file tool and writes the model-visible text to out.
func Run(name string, args json.RawMessage, out io.Writer) error {
	switch name {
	case Read:
		a, err := decode[readArgs](args)
		if err != nil {
			return err
		}
		return read(a, out)
	case Write:
		a, err := decode[writeArgs](args)
		if err != nil {
			return err
		}
		if err := writeFile(a.Path, []byte(*a.Content)); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %d bytes to %s\n", len(*a.Content), a.Path)
		return nil
	case Edit:
		a, err := decode[editArgs](args)
		if err != nil {
			return err
		}
		return edit(a, out)
	case ApplyPatch:
		a, err := decode[patchArgs](args)
		if err != nil {
			return err
		}
		return applyPatch(a.Input, out)
	}
	return fmt.Errorf("no file tool %q", name)
}

const (
	readLimit     = 2000
	readLineLimit = 2000
)

func read(a readArgs, out io.Writer) error {
	info, err := os.Stat(a.Path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(a.Path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			fmt.Fprintln(out, name)
		}
		return nil
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	first, limit := max(a.Offset, 1), a.Limit
	if limit <= 0 {
		limit = readLimit
	}
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if line == "" && err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if n >= first+limit {
			fmt.Fprintf(out, "[more lines follow line %d; read on with offset %d]\n", n-1, n)
			return nil
		}
		if n >= first {
			line = strings.TrimSuffix(line, "\n")
			if len(line) > readLineLimit {
				line = line[:readLineLimit] + fmt.Sprintf(" [line cut at %d of %d bytes]", readLineLimit, len(line))
			}
			fmt.Fprintf(out, "%6d\t%s\n", n, line)
		}
		if err != nil {
			return nil
		}
	}
}

// writeFile replaces path's content, keeping an existing file's mode, and makes its directories.
func writeFile(path string, content []byte) error {
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return fmt.Errorf("%s is a directory", path)
		}
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, content, mode)
}

func edit(a editArgs, out io.Writer) error {
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return err
	}
	old, repl := *a.OldString, *a.NewString
	if old == "" {
		return errors.New("old_string is empty")
	}
	if old == repl {
		return errors.New("old_string and new_string are the same")
	}
	text := string(data)
	n := strings.Count(text, old)
	switch {
	case n == 0:
		return fmt.Errorf("old_string is not in %s", a.Path)
	case n > 1 && !a.ReplaceAll:
		return fmt.Errorf("old_string occurs %d times in %s: give more of its context, or set replace_all", n, a.Path)
	}
	if err := writeFile(a.Path, []byte(strings.ReplaceAll(text, old, repl))); err != nil {
		return err
	}
	fmt.Fprintf(out, "replaced %d occurrence%s in %s\n", n, plural(n), a.Path)
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// sortedKeys is m's keys in order, so a patch reports its files the same way each time.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
