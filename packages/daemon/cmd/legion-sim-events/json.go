package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A refusal unwinds a nested wire decoder. Only this private error is recovered at the command
// boundary; programmer panics are not converted into a successful or incomplete validation.
type refusal struct{ message string }

func reject(format string, args ...any) { panic(refusal{fmt.Sprintf(format, args...)}) }
func require(ok bool, format string, args ...any) {
	if !ok {
		reject(format, args...)
	}
}

type object map[string]any

func parseJSON(data []byte, where string) any {
	require(utf8.Valid(data), "%s: invalid UTF-8", where)
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var read func() any
	read = func() any {
		t, err := d.Token()
		if err != nil {
			reject("%s: JSON: %v", where, err)
		}
		switch t {
		case json.Delim('{'):
			m := object{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					reject("%s: JSON: %v", where, err)
				}
				key := k.(string)
				_, exists := m[key]
				require(!exists, "%s: duplicate member %s", where, key)
				m[key] = read()
			}
			end, err := d.Token()
			require(err == nil && end == json.Delim('}'), "%s: unterminated object", where)
			return m
		case json.Delim('['):
			a := []any{}
			for d.More() {
				a = append(a, read())
			}
			end, err := d.Token()
			require(err == nil && end == json.Delim(']'), "%s: unterminated array", where)
			return a
		default:
			return t
		}
	}
	v := read()
	_, err := d.Token()
	require(err == io.EOF, "%s: trailing JSON", where)
	return v
}
func asObject(v any, at string) object {
	m, ok := v.(object)
	require(ok, "%s: expected object", at)
	return m
}
func (m object) fields(required, optional string) {
	allowed := map[string]bool{}
	for _, k := range strings.Fields(required) {
		_, ok := m[k]
		require(ok, "missing required member %s", k)
		allowed[k] = true
	}
	for _, k := range strings.Fields(optional) {
		allowed[k] = true
	}
	for k := range m {
		require(allowed[k], "unknown member %s", k)
	}
}
func str(v any, at string) string {
	s, ok := v.(string)
	require(ok, "%s: expected string", at)
	return s
}
func text(v any, at string) string {
	s := str(v, at)
	require(s != "", "%s: empty identity/value", at)
	return s
}
func (m object) s(k string) string { return text(m[k], k) }
func nullableText(v any, at string) string {
	if v == nil {
		return ""
	}
	return text(v, at)
}
func integer(v any, at string) int64 {
	n, ok := v.(json.Number)
	require(ok, "%s: expected JSON integer", at)
	x, err := n.Int64()
	require(err == nil, "%s: expected exact INT64 integer, got %s", at, n)
	return x
}
func natural(v any, at string) int64 {
	x := integer(v, at)
	require(x >= 0, "%s: negative count", at)
	return x
}
func ns(v any, at string) int64 {
	s := str(v, at)
	n, err := strconv.ParseInt(s, 10, 64)
	require(err == nil && strconv.FormatInt(n, 10) == s, "%s: expected canonical decimal INT64 string", at)
	return n
}
func positiveID(v any, at string) string {
	s := text(v, at)
	n := ns(v, at)
	require(n > 0, "%s: expected positive numeric identity", at)
	return s
}
func boolean(v any, at string) bool {
	x, ok := v.(bool)
	require(ok, "%s: expected boolean", at)
	return x
}
func list(v any, at string) []any {
	a, ok := v.([]any)
	require(ok, "%s: expected non-null array", at)
	return a
}
func stringsOf(v any, at string) []string {
	a := list(v, at)
	out := make([]string, len(a))
	for i, x := range a {
		out[i] = text(x, at)
	}
	return out
}
func setOf(v any, at string) map[string]bool {
	out := map[string]bool{}
	for _, s := range stringsOf(v, at) {
		require(!out[s], "%s: duplicate identity %s", at, s)
		out[s] = true
	}
	return out
}
func stamp(v any, at string) int64 {
	s := text(v, at)
	t, err := time.Parse(time.RFC3339Nano, s)
	require(err == nil && strings.HasSuffix(s, "Z"), "%s: expected UTC RFC3339 timestamp", at)
	n := t.UnixNano()
	require(time.Unix(0, n).Equal(t), "%s: timestamp outside INT64 nanosecond range", at)
	return n
}
func iso(n int64) string { return time.Unix(0, n).UTC().Format(time.RFC3339Nano) }
func in(word string, allowed ...string) bool {
	for _, s := range allowed {
		if word == s {
			return true
		}
	}
	return false
}
func digest(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }

var hex256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var repository = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func digestText(v any, at string) string {
	s := text(v, at)
	require(hex256.MatchString(s), "%s: expected lower-case SHA-256", at)
	return s
}
func readBytes(path, at string) []byte {
	require(path != "", "%s: required input is missing", at)
	b, err := os.ReadFile(path)
	if err != nil {
		reject("%s: %v", at, err)
	}
	return b
}
func readObject(path, at string) (object, string) {
	b := readBytes(path, at)
	return asObject(parseJSON(b, at), at), digest(b)
}
func fileMatches(path, want, at string) []byte {
	require(path != "", "%s: missing input; expected sha256 %s", at, want)
	b := readBytes(path, at)
	got := digest(b)
	require(got == want, "%s: sha256 %s, expected %s", at, got, want)
	return b
}

// hashReader is the lower-case SHA-256 of a raw file read through once without buffering it.
func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func canonical(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		reject("canonical input: %v", err)
	}
	return append(b, '\n')
}
func equal(a, b any) bool         { x, _ := json.Marshal(a); y, _ := json.Marshal(b); return bytes.Equal(x, y) }
func nullableEqual(a, b any) bool { return equal(a, b) }
func add(a, b int64, at string) int64 {
	z := a + b
	require((b <= 0 || z >= a) && (b >= 0 || z <= a), "%s: INT64 overflow", at)
	return z
}
func rational(v any, at string) *big.Rat {
	var s string
	switch n := v.(type) {
	case json.Number:
		s = n.String()
	case string:
		s = n
	default:
		reject("%s: expected exact numeric value", at)
	}
	x, ok := new(big.Rat).SetString(s)
	require(ok && x.Sign() >= 0, "%s: invalid nonnegative rational %s", at, s)
	return x
}
