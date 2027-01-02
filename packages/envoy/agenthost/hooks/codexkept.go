package hooks

import (
	"errors"
	"io"
	"os"
	"sync"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

var keptTold = struct {
	sync.Mutex
	damaged map[string]bool
	unread  map[string]bool
}{damaged: map[string]bool{}, unread: map[string]bool{}}

func (r *Invocation) tellDamaged(file, what string, err error) {
	keptTold.Lock()
	seen := keptTold.damaged[file]
	keptTold.damaged[file] = true
	keptTold.Unlock()
	if seen {
		return
	}
	reason := collapseJSSpace(r.Held.MessageFor(err))
	r.Err("envoy: " + what + ", so it counts as missing — " + reason + "\n")
}

func (r *Invocation) sayUnread(path string, err error) {
	keptTold.Lock()
	seen := keptTold.unread[path]
	keptTold.unread[path] = true
	keptTold.Unlock()
	if seen {
		return
	}
	r.Err("envoy: mail waits until it can be read — " + r.Held.MessageFor(err) + "\n")
}

func keptReadFile(file string) ([]byte, error) {
	handle, err := os.Open(file)
	if err != nil {
		return nil, kit.NodeError(err, "open", file, "")
	}
	defer handle.Close()
	content, err := io.ReadAll(handle)
	if err != nil {
		return nil, kit.NodeError(err, "read", "", "")
	}
	return content, nil
}

type keptReadError struct {
	text  string
	cause error
}

func (e *keptReadError) Error() string { return e.text }

func (e *keptReadError) Unwrap() error { return e.cause }

func readKeptJSON[T any](r *Invocation, file string, parse func(value any) (T, error)) (T, bool, error) {
	var zero T
	raw, err := keptReadFile(file)
	if err != nil {
		if kit.HasErrnoCode(err, "ENOENT") {
			return zero, false, nil
		}
		return zero, false, &keptReadError{text: file + " cannot be read: " + r.Held.MessageFor(err), cause: err}
	}
	value, err := parseKeptJSON(raw)
	if err == nil {
		var parsed T
		parsed, err = parse(value)
		if err == nil {
			return parsed, true, nil
		}
	}
	r.tellDamaged(file, file+" is damaged", err)
	return zero, false, nil
}

func parseKeptJSON(raw []byte) (any, error) {
	if _, err := kit.ParseJSON(raw); err != nil {
		return nil, err
	}
	value, err := kit.DecodeJS(trimBOM(raw))
	if err != nil {
		return nil, errors.New("JSON Parse error: Unable to parse JSON string")
	}
	return value, nil
}
