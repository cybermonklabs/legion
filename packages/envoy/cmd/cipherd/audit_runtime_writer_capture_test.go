//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The catalog is the existing, independently reviewed producer inventory, not audit.Forms.
// Both old-binary captures and the head receive the SAME file through AUDIT_WRITER_CATALOG.
type writerCatalogRow struct {
	Kind    string `json:"kind"`
	Site    string `json:"site"`
	Variant string `json:"variant"`
}

type writerSubstitution struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type writerCapturedRow struct {
	Kind         string          `json:"kind"`
	Actor        string          `json:"actor"`
	EnrollmentID string          `json:"enrollment_id"`
	RequestID    string          `json:"request_id"`
	GrantID      string          `json:"grant_id"`
	Detail       json.RawMessage `json:"detail"`
}

type writerCaptureCase struct {
	Name   string              `json:"case"`
	Flow   string              `json:"flow"`
	Claims []writerCatalogRow  `json:"claims"`
	Rows   []writerCapturedRow `json:"rows"`
}

type writerCorpus struct {
	Version       int                  `json:"version"`
	Complete      bool                 `json:"complete"`
	Source        string               `json:"source"`
	BrokerSHA256  string               `json:"broker_sha256"`
	CatalogSHA256 string               `json:"catalog_sha256"`
	Command       string               `json:"command"`
	SQL           string               `json:"sql"`
	Substitutions []writerSubstitution `json:"substitutions"`
	Cases         []writerCaptureCase  `json:"cases"`
}

func writerCatalog(path string) ([]writerCatalogRow, string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, text, 0)
	if err != nil {
		return nil, "", err
	}
	var rows []writerCatalogRow
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "everyAuditRow" || len(value.Values) != 1 {
				continue
			}
			list, ok := value.Values[0].(*ast.CompositeLit)
			if !ok {
				return nil, "", fmt.Errorf("everyAuditRow is not a literal inventory")
			}
			for _, element := range list.Elts {
				entry, ok := element.(*ast.CompositeLit)
				if !ok || len(entry.Elts) != 3 {
					return nil, "", fmt.Errorf("invalid producer inventory entry")
				}
				var fields [3]string
				for i, item := range entry.Elts {
					literal, ok := item.(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						return nil, "", fmt.Errorf("non-string producer inventory entry")
					}
					fields[i], err = strconv.Unquote(literal.Value)
					if err != nil {
						return nil, "", err
					}
				}
				rows = append(rows, writerCatalogRow{fields[0], fields[1], fields[2]})
			}
		}
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("everyAuditRow was not found")
	}
	digest := sha256.Sum256(text)
	return rows, hex.EncodeToString(digest[:]), nil
}

// Replace only exact generated string values, or exact generated strings embedded in broker
// prose. No key is removed, no number is decoded as float64, and no array is reordered. Times
// enter the same explicit list as identities; the caller supplies the original SQL text.
func writerNormalize(raw []byte, substitutions []writerSubstitution) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("detail has trailing JSON")
	}
	rules := append([]writerSubstitution(nil), substitutions...)
	sort.SliceStable(rules, func(i, j int) bool { return len(rules[i].From) > len(rules[j].From) })
	for i, rule := range rules {
		if rule.From == "" || rule.To == "" {
			return nil, fmt.Errorf("empty normalization rule")
		}
		for _, before := range rules[:i] {
			if before.From == rule.From && before.To != rule.To {
				return nil, fmt.Errorf("ambiguous normalization rule")
			}
		}
	}
	pairs := make([]string, 0, 2*len(rules))
	for _, rule := range rules {
		pairs = append(pairs, rule.From, rule.To)
	}
	replacer := strings.NewReplacer(pairs...)
	var visit func(any) any
	visit = func(v any) any {
		switch v := v.(type) {
		case string:
			// One replacement pass: generated output can never become another rule's input.
			return replacer.Replace(v)
		case []any:
			for i := range v {
				v[i] = visit(v[i])
			}
			return v
		case map[string]any:
			for k, item := range v {
				v[k] = visit(item)
			}
			return v
		default:
			return v
		}
	}
	return json.Marshal(visit(value))
}

func writerHashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writerNormalizedCorpus(corpus writerCorpus) (writerCorpus, error) {
	raw, err := json.Marshal(corpus.Cases)
	if err != nil {
		return corpus, err
	}
	normalized, err := writerNormalize(raw, corpus.Substitutions)
	if err != nil {
		return corpus, err
	}
	// Decode into a new slice, so partial captures do not mutate the live producer inventory.
	corpus.Cases = nil
	err = json.Unmarshal(normalized, &corpus.Cases)
	return corpus, err
}

// writerWriteCorpus normalizes corpus once and saves it to path.
func writerWriteCorpus(path string, corpus writerCorpus) error {
	corpus, err := writerNormalizedCorpus(corpus)
	if err != nil {
		return err
	}
	return writerSaveCorpus(path, corpus)
}

// writerSaveCorpus saves an already normalized corpus to path, replacing it whole.
func writerSaveCorpus(path string, corpus writerCorpus) error {
	data, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".writer-corpus-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func writerReadCorpus(path string) (writerCorpus, error) {
	var corpus writerCorpus
	data, err := os.ReadFile(path)
	if err != nil {
		return corpus, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&corpus); err != nil {
		return corpus, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return corpus, fmt.Errorf("compatibility capture has trailing JSON")
	}
	if corpus.Version != 1 || !corpus.Complete || corpus.Source == "" || len(corpus.BrokerSHA256) != 64 || corpus.CatalogSHA256 == "" || len(corpus.Cases) == 0 {
		return corpus, fmt.Errorf("incomplete real compatibility capture")
	}
	// writerSaveCorpus indents each row's detail with the file; the corpus a run holds keeps it
	// compact, as writerNormalizedCorpus decodes it. Compacting changes no key order, lexeme or
	// value, so the comparison stays exact.
	for i := range corpus.Cases {
		for j := range corpus.Cases[i].Rows {
			var compact bytes.Buffer
			if err := json.Compact(&compact, corpus.Cases[i].Rows[j].Detail); err != nil {
				return corpus, err
			}
			corpus.Cases[i].Rows[j].Detail = compact.Bytes()
		}
	}
	return corpus, nil
}

func writerSameCase(a, b writerCaptureCase) bool {
	return a.Name == b.Name && a.Flow == b.Flow && reflect.DeepEqual(a.Claims, b.Claims) && reflect.DeepEqual(a.Rows, b.Rows)
}

func TestAuditWriterNormalizationPreservesJSONDistinctions(t *testing.T) {
	t.Parallel()
	rules := []writerSubstitution{{"generated-id", "@enrollment:one"}, {"2026-12-06T01:02:03.456789+00:00", "@time:expires_at:SQL-T+00:00"}}
	normalize := func(raw string) string {
		t.Helper()
		got, err := writerNormalize([]byte(raw), rules)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	for _, pair := range [][2]string{
		{`{}`, `{"optional":null}`},
		{`{"applied":false}`, `{"applied":"false"}`},
		{`{"applied":true}`, `{"applied":"unknown"}`},
		{`{"items":[]}`, `{"items":null}`},
		{`{"items":["a","b"]}`, `{"items":["b","a"]}`},
		{`{"n":9007199254740993}`, `{"n":9007199254740992}`},
		{`{"expires_at":"2026-12-06T01:02:03.456789+00:00"}`, `{"expires_at":"2026-12-06 01:02:03.456789+00"}`},
	} {
		if normalize(pair[0]) == normalize(pair[1]) {
			t.Fatal("normalization erased a JSON distinction")
		}
	}
	got := normalize(`{"id":"generated-id","n":9007199254740993,"expires_at":"2026-12-06T01:02:03.456789+00:00","empty":[],"applied":false}`)
	want := `{"applied":false,"empty":[],"expires_at":"@time:expires_at:SQL-T+00:00","id":"@enrollment:one","n":9007199254740993}`
	if got != want {
		t.Fatalf("normalized JSON = %s; want %s", got, want)
	}
}

func TestAuditWriterNormalizationUsesExplicitSubstitutions(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"uuid":"3d9573f8-6801-4546-a634-21173bc1c3f3","time":"2026-12-06T00:00:00Z","key_generated":"same","text":"abc-long abc"}`)
	got, err := writerNormalize(raw, []writerSubstitution{{"abc-long", "@long"}, {"abc", "@short"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"text":"@long @short"`)) || !bytes.Contains(got, []byte(`"uuid":"3d9573f8-6801-4546-a634-21173bc1c3f3"`)) || !bytes.Contains(got, []byte(`"time":"2026-12-06T00:00:00Z"`)) {
		t.Fatal("implicit substitution or incorrect replacement order")
	}
	if _, err := writerNormalize(raw, []writerSubstitution{{"abc", "a"}, {"abc", "b"}}); err == nil {
		t.Fatal("ambiguous substitutions accepted")
	}
}

func TestAuditWriterTimestampNormalizationKeepsSQLText(t *testing.T) {
	t.Parallel()
	first := "2026-12-06T01:02:03.123456+00:00"
	second := "2027-01-07T02:03:04.1+00:00"
	if writerTimeShape(first) != writerTimeShape(second) {
		t.Fatal("generated dates and legitimate SQL fractional precision did not normalize")
	}
	for _, other := range []string{
		"2026-12-06T01:02:03.123456Z",
		"2026-12-06 01:02:03.123456+00",
		"2026-12-06T01:02:03.123456789+00:00",
	} {
		if writerTimeShape(first) == writerTimeShape(other) {
			t.Fatal("timestamp normalization erased the SQL spelling, timezone or supported precision")
		}
	}
	raw := []byte(`{"expires_at":"` + first + `","token_expires_at":"` + second + `"}`)
	got, err := writerNormalize(raw, []writerSubstitution{
		{first, "@time:expires_at:" + writerTimeShape(first)},
		{second, "@time:token_expires_at:" + writerTimeShape(second)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte("+00:00")) || bytes.Contains(got, []byte(first)) {
		t.Fatal("explicit instant substitutions lost the timestamp representation")
	}
}
func writerTimeShape(value string) string {
	// Keep SQL-vs-RFC timestamp spelling and timezone text, not generated date/time digits.
	if len(value) < 19 {
		return value
	}
	shape := value[:19]
	for _, digit := range "0123456789" {
		shape = strings.ReplaceAll(shape, string(digit), "0")
	}
	rest := value[19:]
	if strings.HasPrefix(rest, ".") {
		i := 1
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		fraction := ".<fraction>"
		if i-1 > 6 {
			fraction = ".<nanosecond-fraction>"
		}
		rest = fraction + rest[i:]
	}
	return shape + rest
}

func TestAuditWriterPartialCaptureNormalizesWithoutChangingLiveRows(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"id":"generated-id","applied":false,"optional":null,"items":["b","a"],"n":9007199254740993}`)
	corpus := writerCorpus{
		Substitutions: []writerSubstitution{{"generated-id", "@request:one"}},
		Cases: []writerCaptureCase{{
			Name: "unit-normalization",
			Rows: []writerCapturedRow{{Kind: "request.judged", Detail: raw}},
		}},
	}
	path := filepath.Join(t.TempDir(), "corpus.partial.json")
	if err := writerWriteCorpus(path, corpus); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved writerCorpus
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	want := `{"applied":false,"id":"@request:one","items":["b","a"],"n":9007199254740993,"optional":null}`
	compact, err := writerNormalize(saved.Cases[0].Rows[0].Detail, nil)
	if err != nil || string(compact) != want || saved.Complete {
		t.Fatalf("partial capture changed JSON distinctions or completeness: %s, %v", compact, err)
	}
	if !bytes.Equal(corpus.Cases[0].Rows[0].Detail, raw) || !bytes.Contains(raw, []byte("generated-id")) {
		t.Fatal("saving a normalized partial capture changed the live producer rows")
	}
	if _, err := writerReadCorpus(path); err == nil {
		t.Fatal("a partial capture was accepted as real compatibility evidence")
	}
}

// A complete capture read back from its file is the same case as the corpus that wrote it, row
// for row: the file's indentation is no difference, and a changed value still is.
func TestAuditWriterSavedCaptureMatchesTheCorpusThatWroteIt(t *testing.T) {
	t.Parallel()
	row := writerCapturedRow{Kind: "request.created", Actor: "fixture", Detail: json.RawMessage(`{"applied":false,"items":["b","a"],"n":9007199254740993,"nested":{"optional":null}}`)}
	corpus := writerCorpus{Version: 1, Complete: true, Source: "fixture-source", BrokerSHA256: strings.Repeat("a", 64), CatalogSHA256: "fixture-catalog",
		Cases: []writerCaptureCase{{Name: "fixture", Flow: "fixture flow", Claims: []writerCatalogRow{{Kind: "request.created", Site: "fixture.Site", Variant: "{}"}}, Rows: []writerCapturedRow{row}}}}
	normalized, err := writerNormalizedCorpus(corpus)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "corpus.json")
	if err := writerSaveCorpus(path, normalized); err != nil {
		t.Fatal(err)
	}
	read, err := writerReadCorpus(path)
	if err != nil {
		t.Fatal(err)
	}
	if !writerSameCase(normalized.Cases[0], read.Cases[0]) {
		t.Fatalf("a saved capture differs from the corpus that wrote it: %s, read back %s", normalized.Cases[0].Rows[0].Detail, read.Cases[0].Rows[0].Detail)
	}
	changed := read.Cases[0]
	changed.Rows = []writerCapturedRow{{Kind: row.Kind, Actor: row.Actor, Detail: json.RawMessage(`{"applied":true,"items":["b","a"],"n":9007199254740993,"nested":{"optional":null}}`)}}
	if writerSameCase(normalized.Cases[0], changed) {
		t.Fatal("a changed value matched the capture")
	}
}
