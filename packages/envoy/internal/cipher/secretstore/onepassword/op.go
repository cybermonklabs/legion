package onepassword

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type opClient struct {
	vault string
	run   secretstore.RunChild
}

func NewOpClient(vault string, run secretstore.RunChild) Client {
	return opClient{vault: vault, run: run}
}

type opError struct {
	command string
	err     error
	stderr  string
}

func (e *opError) Error() string { return e.command + ": " + e.err.Error() }

func (e *opError) Unwrap() error { return e.err }

const opMissingItem = "isn't an item"

var (
	opDeniedWords  = []string{"forbidden", "permission", "not allowed", "unauthorized"}
	opLimitedWords = []string{"rate limit", "too many requests"}
)

func (c opClient) op(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return runOp(ctx, c.run, stdin, args...)
}

func runOp(ctx context.Context, run secretstore.RunChild, stdin []byte, args ...string) ([]byte, error) {
	path, err := exec.LookPath("op")
	if err != nil {
		return nil, errors.New("no op is on PATH: install the 1Password CLI, then sign in with it")
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := run(cmd); err != nil {
		failed := &opError{command: opCommand(args), err: err, stderr: stderr.String()}
		said := strings.ToLower(failed.stderr)
		switch {
		case containsAny(said, opLimitedWords):
			return nil, fmt.Errorf("%w: %w", ErrRateLimited, failed)
		case containsAny(said, opDeniedWords):
			return nil, fmt.Errorf("%w: %w", ErrDenied, failed)
		case ctx.Err() != nil:
			return nil, fmt.Errorf("%w: %w", ctx.Err(), failed)
		}
		return nil, failed
	}
	return stdout.Bytes(), nil
}

func opCommand(args []string) string {
	words := []string{"op"}
	for i, a := range args {
		if strings.HasPrefix(a, "-") || i == 2 {
			break
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

type opObject = map[string]json.RawMessage

// opItem is the keys of op's item JSON this package reads.
type opItem struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Version   uint32     `json:"version"`
	State     string     `json:"state"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	Sections  []opObject `json:"sections"`
	Fields    []opObject `json:"fields"`
}

func opState(id, state string) (State, error) {
	switch state {
	case "", "ACTIVE":
		return StateActive, nil
	case "ARCHIVED":
		return StateArchived, nil
	}
	return "", fmt.Errorf("op answered item %s in state %q, which this build does not know", id, state)
}

func opString(o opObject, key string) string {
	var s string
	_ = json.Unmarshal(o[key], &s)
	return s
}

func opSectionID(o opObject) string {
	var section struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(o["section"], &section)
	return section.ID
}

func opJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

var opFields = fieldOps[opObject]{
	isCredential: func(f opObject) bool { return opString(f, "id") == credentialField && opSectionID(f) == "" },
	sectionOf:    opSectionID,
	labelOf:      func(f opObject) string { return opString(f, "label") },
	valueOf:      func(f opObject) string { return opString(f, "value") },
	withValue: func(f opObject, value string) opObject {
		f = maps.Clone(f)
		f["value"] = opJSON(value)
		return f
	},
	newCredential: func(value string) opObject {
		return opObject{"id": opJSON(credentialField), "type": opJSON("CONCEALED"), "label": opJSON(credentialField), "value": opJSON(value)}
	},
	newCipher: func(section, label, value string) opObject {
		return opObject{
			"id": opJSON(cipherFieldPrefix + label), "section": opJSON(map[string]string{"id": section}),
			"type": opJSON("STRING"), "label": opJSON(label), "value": opJSON(value),
		}
	},
}

var opSections = sectionOps[opObject]{
	idOf:      func(s opObject) string { return opString(s, "id") },
	labelOf:   func(s opObject) string { return opString(s, "label") },
	newCipher: func(id string) opObject { return opObject{"id": opJSON(id), "label": opJSON(cipherSection)} },
}

func opItemOf(raw json.RawMessage) (Item, error) {
	var item opItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return Item{}, fmt.Errorf("op answered an item this build cannot read: %w", err)
	}
	state, err := opState(item.ID, item.State)
	if err != nil {
		return Item{}, err
	}
	credential, cipher := readFields(item.Fields, cipherSections(item.Sections, opSections), opFields)
	return Item{
		ID: item.ID, Title: item.Title, State: state, Version: item.Version, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
		Credential: credential, Cipher: cipher, base: bytes.Clone(raw),
	}, nil
}

func opValues(out []byte) ([]json.RawMessage, error) {
	var values []json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var value json.RawMessage
		if err := decoder.Decode(&value); errors.Is(err, io.EOF) {
			return values, nil
		} else if err != nil {
			return nil, fmt.Errorf("op printed output this build cannot read: %w", err)
		}
		if trimmed := bytes.TrimSpace(value); len(trimmed) > 0 && trimmed[0] == '[' {
			var list []json.RawMessage
			if err := json.Unmarshal(trimmed, &list); err != nil {
				return nil, fmt.Errorf("op printed output this build cannot read: %w", err)
			}
			values = append(values, list...)
			continue
		}
		values = append(values, value)
	}
}

func (c opClient) List(ctx context.Context) ([]Overview, error) {
	out, err := c.op(ctx, nil, "item", "list", "--vault", c.vault, "--include-archive", "--format", "json")
	if err != nil {
		return nil, err
	}
	values, err := opValues(out)
	if err != nil {
		return nil, err
	}
	overviews := make([]Overview, 0, len(values))
	for _, raw := range values {
		var o opItem
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, fmt.Errorf("op item list answered an item this build cannot read: %w", err)
		}
		state, err := opState(o.ID, o.State)
		if err != nil {
			return nil, err
		}
		overviews = append(overviews, Overview{ID: o.ID, Title: o.Title, State: state, UpdatedAt: o.UpdatedAt})
	}
	return overviews, nil
}

func (c opClient) Get(ctx context.Context, ids ...string) ([]Item, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	asked := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		asked = append(asked, map[string]string{"id": id})
	}
	out, err := c.op(ctx, opJSON(asked), "item", "get", "-", "--vault", c.vault, "--reveal", "--include-archive", "--format", "json")
	var failed *opError
	if errors.As(err, &failed) && strings.Contains(failed.stderr, opMissingItem) {
		return nil, fmt.Errorf("op item get found no item of %s in vault %s: %w", strings.Join(ids, ", "), c.vault, secretstore.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	values, err := opValues(out)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Item, len(values))
	for _, raw := range values {
		item, err := opItemOf(raw)
		if err != nil {
			return nil, err
		}
		byID[item.ID] = item
	}
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		item, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("op item get answered no item %s of vault %s: %w", id, c.vault, secretstore.ErrNotFound)
		}
		items = append(items, item)
	}
	return items, nil
}

func (c opClient) Create(ctx context.Context, item Item) (Item, error) {
	template := opWrite(opObject{"category": opJSON("API_CREDENTIAL")}, item)
	out, err := c.op(ctx, opJSON(template), "item", "create", "--vault", c.vault, "--format", "json", "-")
	if err != nil {
		return Item{}, err
	}
	return opItemOf(out)
}

func (c opClient) Put(ctx context.Context, item Item) (Item, error) {
	raw, ok := item.base.([]byte)
	if !ok {
		return Item{}, ErrUnreadPut
	}
	var top opObject
	if err := json.Unmarshal(raw, &top); err != nil {
		return Item{}, fmt.Errorf("the item op answered is no JSON object: %w", err)
	}
	top["version"] = opJSON(item.Version)
	out, err := c.op(ctx, opJSON(opWrite(top, item)), "item", "edit", item.ID, "--vault", c.vault, "--format", "json")
	if err != nil {
		return Item{}, err
	}
	return opItemOf(out)
}

func (c opClient) PutTags(ctx context.Context, item Item, set map[string]string, removed []string) (Item, error) {
	if len(set) == 0 && len(removed) == 0 {
		return item, nil
	}
	args := []string{"item", "edit", item.ID, "--vault", c.vault, "--format", "json"}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		args = append(args, cipherSection+"."+opEscape(name)+"[text]="+set[name])
	}
	for _, name := range slices.Sorted(slices.Values(removed)) {
		args = append(args, cipherSection+"."+opEscape(name)+"[delete]")
	}
	out, err := c.op(ctx, nil, args...)
	if err != nil {
		return Item{}, err
	}
	return opItemOf(out)
}

var opFieldEscaper = strings.NewReplacer(`\`, `\\`, `.`, `\.`, `=`, `\=`)

func opEscape(name string) string {
	return opFieldEscaper.Replace(name)
}

func (c opClient) Archive(ctx context.Context, id string) error {
	_, err := c.op(ctx, nil, "item", "delete", id, "--vault", c.vault, "--archive")
	return err
}

func opWrite(top opObject, item Item) opObject {
	top = maps.Clone(top)
	var sections, fields []opObject
	_ = json.Unmarshal(top["sections"], &sections)
	_ = json.Unmarshal(top["fields"], &fields)
	sections, written := writeItem(sections, fields, item, opSections, opFields)
	top["title"] = opJSON(item.Title)
	if len(sections) > 0 {
		top["sections"] = opJSON(sections)
	}
	top["fields"] = opJSON(written)
	return top
}
