// Package join turns generated connection rows (legion-connections/2) into lines between Legion's
// programs, and those lines into the explorer's facts (stack-facts/1).
//
// A part of the picture is a program: one process image as it is started. Which programs run a code
// end comes from the placement file, never from the file's folder. Each end keeps its own via: the
// consumer end of a line is described by the consumer's own row, never by a copy of the producer's.
package join

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Site is a place in the code.
type Site struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Col    int    `json:"col"`
	Symbol string `json:"symbol"`
}

// End is a code end of a row, as the generators write it.
type End struct {
	File       string    `json:"file"`
	Line       int       `json:"line"`
	Col        int       `json:"col"`
	Symbol     string    `json:"symbol"`
	Expr       string    `json:"expr,omitempty"`
	Callers    []Site    `json:"callers,omitempty"`
	Reach      *[]string `json:"reach,omitempty"`
	Starter    string    `json:"starter,omitempty"`
	Caller     string    `json:"caller,omitempty"`
	Subscriber string    `json:"subscriber,omitempty"`
	StoreFrom  []string  `json:"store_from,omitempty"`
	MadeAt     []Site    `json:"made_at,omitempty"`
}

func (e End) site() string { return fmt.Sprintf("%s:%d:%d", e.File, e.Line, e.Col) }

func (e End) actor() string { return cmp.Or(e.Starter, e.Caller, e.Subscriber) }

func (e End) actorField() string {
	switch {
	case e.Starter != "":
		return "starter"
	case e.Caller != "":
		return "caller"
	case e.Subscriber != "":
		return "subscriber"
	}
	return ""
}

func actorNode(id string) bool {
	if rest, ok := strings.CutPrefix(id, "prog:"); ok {
		return rest != ""
	}
	if rest, ok := strings.CutPrefix(id, "thing:outside|"); ok {
		return rest != ""
	}
	if _, ok := kubernetesWords(id); ok {
		return true
	}
	return id == "thing:github"
}

func checkActors(r Row) error {
	for _, e := range r.To {
		if e.actor() != "" {
			return fmt.Errorf("a to end names a starter, caller or subscriber (%q); only a from end does", e.actor())
		}
		if len(e.StoreFrom) > 0 || len(e.MadeAt) > 0 {
			return fmt.Errorf("a to end names store_from %q or made_at %v; only a from end does", e.StoreFrom, e.MadeAt)
		}
	}
	for _, e := range r.From {
		if len(e.StoreFrom) > 0 && (e.actor() != "" || slices.Contains(e.StoreFrom, "")) {
			return fmt.Errorf("the from end's store_from %q has an empty name or stands beside a starter, caller or subscriber (%q), which names the node itself", e.StoreFrom, e.actor())
		}
		if len(e.MadeAt) > 0 && (e.actor() != "" || slices.ContainsFunc(e.MadeAt, func(s Site) bool { return s.File == "" || s.Line <= 0 || s.Symbol == "" })) {
			return fmt.Errorf("the from end's made_at %v has a call without a file, a line or a function, or stands beside a starter, caller or subscriber (%q)", e.MadeAt, e.actor())
		}
		if n := len(slices.DeleteFunc([]string{e.Starter, e.Caller, e.Subscriber}, func(s string) bool { return s == "" })); n > 1 {
			return fmt.Errorf("a from end names more than one of starter (%q), caller (%q) and subscriber (%q)", e.Starter, e.Caller, e.Subscriber)
		}
		for _, a := range []struct{ field, id, role string }{{"starter", e.Starter, "start"}, {"caller", e.Caller, "call"}, {"subscriber", e.Subscriber, "subscribe"}} {
			if a.id == "" {
				continue
			}
			if !actorNode(a.id) {
				return fmt.Errorf("the from end's %s %q is not a program id or a thing id (thing:outside|<name>, thing:kubernetes|<group/version>|kind:<Kind>, thing:github)", a.field, a.id)
			}
			if !slices.ContainsFunc(r.Via, func(v Via) bool { return v.Role == a.role }) {
				return fmt.Errorf("the from end's %s %q is on a row with no %s via", a.field, a.id, a.role)
			}
		}
	}
	return nil
}

// Via is one thing an end sends, serves, writes or reads (world.go's via).
type Via struct {
	Medium   string `json:"medium"`
	Store    string `json:"store,omitempty"`
	Name     string `json:"name"`
	Pattern  bool   `json:"pattern,omitempty"`
	Role     string `json:"role"`
	Waits    bool   `json:"waits,omitempty"`
	Group    string `json:"group,omitempty"`
	How      string `json:"how"`
	Open     string `json:"open,omitempty"`
	Escaped  *bool  `json:"escaped,omitempty"`
	OnlyWhen string `json:"only_when,omitempty"`
	Answers  string `json:"answers,omitempty"`
	Opened   *Site  `json:"opened,omitempty"`
	Defines  string `json:"defines,omitempty"`
	Owner    string `json:"owner,omitempty"`
}

// Row is one generated row with its place in its file and its content id.
type Row struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Call string `json:"call,omitempty"`
	From []End  `json:"from"`
	Join struct {
		By     string `json:"by"`
		Detail string `json:"detail"`
	} `json:"join"`
	Via      []Via `json:"via,omitempty"`
	To       []End `json:"-"`
	ToOpen   string
	ToThing  string
	Resolved bool
	ID       string
	Source   string
	Index    int
}

// Entry is a program entry point that the reach rows give (legion-connections/2 with reach).
type Entry struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Starts []struct {
		Row  *int   `json:"row"`
		File string `json:"file"`
		Line int    `json:"line"`
	} `json:"starts"`
}

// Declaration is where a function is declared (the generator's functions table).
type Declaration struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

// RowFile is one generated file.
type RowFile struct {
	Path            string
	Label           string
	SHA256          string
	Format          string                     `json:"format"`
	Commit          string                     `json:"commit"`
	Kinds           map[string]json.RawMessage `json:"kinds"`
	Entries         []Entry                    `json:"entries"`
	ReachByFunction map[string][]string        `json:"reach_by_function"`
	Functions       map[string]Declaration     `json:"functions"`
	Rows            []Row                      `json:"-"`
	Took            []string
}

// ReadRowFile reads "PATH" or "PATH#kind,kind" (only those kinds).
func ReadRowFile(spec string) (*RowFile, error) {
	path, kinds, _ := strings.Cut(spec, "#")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	f := &RowFile{Path: path, Label: filepath.Base(path), SHA256: hex.EncodeToString(sum[:])}
	if kinds != "" {
		f.Took = strings.Split(kinds, ",")
	}
	var raw struct {
		Rows []json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Format != "legion-connections/2" {
		return nil, fmt.Errorf("%s: format %q, want legion-connections/2", path, f.Format)
	}
	for i, msg := range raw.Rows {
		r, err := parseRow(msg)
		if err != nil {
			return nil, fmt.Errorf("%s row %d: %w", path, i, err)
		}
		if f.Took != nil && !slices.Contains(f.Took, r.Kind) {
			continue
		}
		r.Source, r.Index = f.Label, i
		f.Rows = append(f.Rows, r)
	}
	return f, nil
}

func parseRow(msg json.RawMessage) (Row, error) {
	var r Row
	if err := json.Unmarshal(msg, &r); err != nil {
		return r, err
	}
	var to struct {
		To json.RawMessage `json:"to"`
	}
	if err := json.Unmarshal(msg, &to); err != nil {
		return r, err
	}
	if t := bytes.TrimSpace(to.To); len(t) > 0 && t[0] == '[' {
		if err := json.Unmarshal(t, &r.To); err != nil {
			return r, err
		}
		r.Resolved = len(r.To) > 0
	} else if len(t) > 0 && t[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(t, &obj); err != nil {
			return r, err
		}
		for k := range obj {
			if k != "open" && k != "thing" {
				return r, fmt.Errorf("the row's \"to\" has the key %q, which no rule reads", k)
			}
		}
		var other struct {
			Open  string `json:"open"`
			Thing string `json:"thing"`
		}
		if err := json.Unmarshal(t, &other); err != nil {
			return r, err
		}
		if _, ok := obj["thing"]; ok {
			if _, open := obj["open"]; open || !toThing(other.Thing) {
				return r, fmt.Errorf("the row's \"to\" names the thing %q: a thing is \"outside|<program>\", \"nats|stream:<STREAM>\" or \"nats\", with no \"open\"", other.Thing)
			}
		}
		r.ToOpen, r.ToThing = other.Open, other.Thing
		if r.ToThing == "nats" && (len(r.Via) == 0 || slices.ContainsFunc(r.Via, func(v Via) bool { return v.Role != "subscribe" && v.Role != "call" })) {
			return r, fmt.Errorf("the row's \"to\" names the NATS server, which only a connection (call) or a subscription to a subject the server sends may name")
		}
	}
	for _, v := range r.Via {
		if v.Defines == "" {
			continue
		}
		if v.Medium != "jetstream" || (v.Role != "create" && v.Role != "update" && v.Role != "delete") || (v.Defines != "stream" && v.Defines != "consumer") {
			return r, fmt.Errorf("the via %s %q defines %q: only a jetstream create, update or delete defines, and only a \"stream\" or a \"consumer\"", v.Medium, v.Role, v.Defines)
		}
	}
	for _, v := range r.Via {
		if v.Owner != "" && !tableVia(v) {
			return r, fmt.Errorf("the via %s %q names the owner %q: only a postgres via that names a table of a store has an owner", v.Medium, v.Role, v.Owner)
		}
	}
	if err := checkActors(r); err != nil {
		return r, err
	}
	id, err := RowID(msg)
	if err != nil {
		return r, err
	}
	r.ID = id
	return r, nil
}

func toThing(s string) bool {
	if name, ok := strings.CutPrefix(s, "outside|"); ok {
		return name != ""
	}
	if name, ok := strings.CutPrefix(s, "nats|stream:"); ok {
		return name != "" && !strings.ContainsAny(name, "*>| ")
	}
	return s == "nats"
}

// RowID is "sha256:" and the lowercase hex SHA-256 of the row as Python's
// json.dumps(row, sort_keys=True, separators=(",", ":"), ensure_ascii=False) writes it in UTF-8,
// after deleting "reach" from every end in "from" and in a list "to". Reach is left out because
// only the merged generator adds it: the same row then has the same id in a lane's own file.
func RowID(msg json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(msg))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	if m, ok := v.(map[string]any); ok {
		for _, side := range []string{"from", "to"} {
			if ends, ok := m[side].([]any); ok {
				for _, e := range ends {
					if em, ok := e.(map[string]any); ok {
						delete(em, "reach")
					}
				}
			}
		}
	}
	return HashJSON(v), nil
}

// HashJSON is "sha256:" and the hash of v's canonical JSON (Canonical).
func HashJSON(v any) string {
	var b bytes.Buffer
	Canonical(&b, v)
	sum := sha256.Sum256(b.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Canonical writes v (decoded with UseNumber, or built from maps, slices, strings, numbers and
// booleans) as Python's json.dumps(v, sort_keys=True, separators=(",", ":"), ensure_ascii=False).
func Canonical(w io.Writer, v any) {
	switch x := v.(type) {
	case nil:
		io.WriteString(w, "null")
	case bool:
		io.WriteString(w, strconv.FormatBool(x))
	case json.Number:
		io.WriteString(w, x.String())
	case int:
		io.WriteString(w, strconv.Itoa(x))
	case string:
		writeString(w, x)
	case []any:
		io.WriteString(w, "[")
		for i, e := range x {
			if i > 0 {
				io.WriteString(w, ",")
			}
			Canonical(w, e)
		}
		io.WriteString(w, "]")
	case []string:
		io.WriteString(w, "[")
		for i, e := range x {
			if i > 0 {
				io.WriteString(w, ",")
			}
			writeString(w, e)
		}
		io.WriteString(w, "]")
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		io.WriteString(w, "{")
		for i, k := range keys {
			if i > 0 {
				io.WriteString(w, ",")
			}
			writeString(w, k)
			io.WriteString(w, ":")
			Canonical(w, x[k])
		}
		io.WriteString(w, "}")
	default:
		data, err := json.Marshal(x)
		if err != nil {
			panic(err)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var y any
		if err := dec.Decode(&y); err != nil {
			panic(err)
		}
		Canonical(w, y)
	}
}

func writeString(w io.Writer, s string) {
	var b strings.Builder
	b.WriteByte('"')
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	io.WriteString(w, b.String())
}
