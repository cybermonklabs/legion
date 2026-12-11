//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// writerCorpusVersion is the version of every corpus a writer run saves, and the only one
// writerReadCorpus reads: version 2 records each row's site and claims, each case's flow and
// refusal, and a release capture's inventory. audit-check.sh's capture slots read the same number.
const writerCorpusVersion = 2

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
	// Site is the primary producer site the step's flow names for the row, and Claims is each
	// catalog variant its detail and actor match on that writer path (writerRun.claim), including
	// both sites of a posted judged row.
	Site   string             `json:"site"`
	Claims []writerCatalogRow `json:"claims"`
}

type writerCaptureCase struct {
	Name string `json:"case"`
	Flow string `json:"flow"`
	// Run is the flow (writerRun.run) the step belongs to: a refusal ends that flow's later steps.
	Run string `json:"run"`
	// Claims is every claim of the case's rows, in row order.
	Claims []writerCatalogRow  `json:"claims"`
	Rows   []writerCapturedRow `json:"rows"`
	// Refusal is the release's own 4xx answer that ended this step and its flow in a capture.
	Refusal *writerResponse `json:"refusal,omitempty"`
}

// writerResponse is one answer a tested broker gave through a rig's front or its airlock proxy: its
// request's method and path and its status, never a query, a header or a body. The path of the
// airlock proxy's answer to a CONNECT is the host and port the CONNECT names.
type writerResponse struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
}

// target reports whether a's path is a request target of its method: a path, or the host and port
// of a CONNECT.
func (a writerResponse) target() bool {
	if a.Method == http.MethodConnect {
		return a.Path != "" && !strings.ContainsAny(a.Path, "/?")
	}
	return strings.HasPrefix(a.Path, "/")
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
	// Inventory is the producer inventory a release capture is held to; a head run has none.
	Inventory *writerInventory `json:"inventory,omitempty"`
}

// The origins of a release inventory: the release's own source, or a stand-in for a source that
// predates everyAuditRow, the earliest commit of main's first-parent line that declares it or, while
// none does, the head's own (writerReleaseInventory).
const (
	writerInventoryOwn          = "own"
	writerInventoryEarliestMain = "earliest-main"
	writerInventoryHead         = "head"
)

// writerInventory is everyAuditRow as one source commit holds it, for the release capture made at
// ReleaseCommit: SourceCommit is that commit for an own inventory and the stand-in's commit for
// one of the others, and SHA256 is the file's.
type writerInventory struct {
	ReleaseCommit string             `json:"release_commit"`
	SourceCommit  string             `json:"source_commit"`
	SHA256        string             `json:"sha256"`
	Origin        string             `json:"origin"`
	Rows          []writerCatalogRow `json:"rows"`
}

// standIn reports whether the inventory stands in for a release source that holds none. Under a
// stand-in, a head row the release does not hold leaves nothing out of its comparison.
func (i *writerInventory) standIn() bool { return i == nil || i.Origin != writerInventoryOwn }

// problem names what keeps i from being a release's inventory, or is nil.
func (i *writerInventory) problem() error {
	switch {
	case i == nil:
		return errors.New("the capture records no release inventory")
	case i.ReleaseCommit == "" || i.SourceCommit == "":
		return errors.New("the release inventory names no release or source commit")
	case len(i.SHA256) != 64:
		return errors.New("the release inventory records no SHA-256 of its file")
	case i.Origin != writerInventoryOwn && i.Origin != writerInventoryEarliestMain && i.Origin != writerInventoryHead:
		return fmt.Errorf("the release inventory's origin %q is none of own, earliest-main and head", i.Origin)
	case i.Origin == writerInventoryOwn && i.SourceCommit != i.ReleaseCommit:
		return errors.New("an own release inventory was read at a commit other than its release's")
	case len(i.Rows) == 0:
		return errors.New("the release inventory names no catalog variant")
	}
	return nil
}

// source is i without its rows, as evidence records it.
func (i *writerInventory) source() map[string]any {
	return map[string]any{"release_commit": i.ReleaseCommit, "source_commit": i.SourceCommit, "sha256": i.SHA256, "origin": i.Origin, "variants": len(i.Rows)}
}

// writerReleaseInventory reads the build's record of one release's inventory, the JSON that
// AUDIT_RELEASE_INVENTORY carries (audit-check.sh release_inventory): the files the release's
// capture may be held to, each with its origin, its commit and the SHA-256 the build recorded, in
// order: the release's own file at the release commit, the file at each commit of main's
// first-parent line that changed it, oldest first, and the head's. The capture is held to the first
// file that declares everyAuditRow as writerCatalog parses it. A file that parses and declares none
// predates the inventory, whatever its comments or strings name, and the next file is read. A
// record the build could not resolve or that lists its files out of that order, a file that differs
// from its record or that does not parse, and a head file that declares none are no inventory.
func writerReleaseInventory(record string) (*writerInventory, error) {
	var r struct {
		State         string `json:"state"`
		Reason        string `json:"reason"`
		ReleaseCommit string `json:"release_commit"`
		Candidates    []struct {
			Origin string `json:"origin"`
			Commit string `json:"commit"`
			SHA256 string `json:"sha256"`
			File   string `json:"file"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		return nil, fmt.Errorf("AUDIT_RELEASE_INVENTORY holds no inventory record: %w", err)
	}
	if r.State != "resolved" {
		return nil, fmt.Errorf("the build could not read the release's producer inventory: %s", r.Reason)
	}
	if len(r.Candidates) == 0 {
		return nil, errors.New("the release inventory record lists no inventory file")
	}
	for i, c := range r.Candidates {
		switch {
		case (i == len(r.Candidates)-1) != (c.Origin == writerInventoryHead),
			c.Origin == writerInventoryOwn && (i != 0 || c.Commit != r.ReleaseCommit),
			c.Origin != writerInventoryOwn && c.Origin != writerInventoryEarliestMain && c.Origin != writerInventoryHead:
			return nil, fmt.Errorf("the release inventory record lists a file of origin %q out of the order own, main, head", c.Origin)
		case c.Commit == "" || !filepath.IsAbs(c.File):
			return nil, errors.New("the release inventory record lists a file with no commit or no absolute path")
		}
	}
	for _, c := range r.Candidates {
		recorded, err := writerHashFile(c.File)
		if err != nil {
			return nil, err
		}
		if recorded != c.SHA256 {
			return nil, fmt.Errorf("the %s inventory file of %s hashes %s, not the %s the build recorded", c.Origin, c.Commit, recorded, c.SHA256)
		}
		rows, digest, err := writerCatalog(c.File)
		if errors.Is(err, errWriterNoInventory) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("everyAuditRow read at %s: %w", c.Commit, err)
		}
		if digest != c.SHA256 {
			return nil, fmt.Errorf("the %s inventory file of %s changed while it was read", c.Origin, c.Commit)
		}
		inventory := &writerInventory{ReleaseCommit: r.ReleaseCommit, SourceCommit: c.Commit, SHA256: digest, Origin: c.Origin, Rows: rows}
		if err := inventory.problem(); err != nil {
			return nil, err
		}
		return inventory, nil
	}
	return nil, errors.New("no recorded inventory file declares everyAuditRow, the head's included")
}

// errWriterNoInventory is writerCatalog's error for a Go file that parses and declares no
// everyAuditRow: a source that predates the inventory, whatever its comments and strings name.
var errWriterNoInventory = errors.New("everyAuditRow was not found")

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
	declared := false
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || !slices.ContainsFunc(value.Names, func(name *ast.Ident) bool { return name.Name == "everyAuditRow" }) {
				continue
			}
			declared = true
			if len(value.Names) != 1 || len(value.Values) != 1 {
				return nil, "", fmt.Errorf("everyAuditRow is not a literal inventory")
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
	if !declared {
		return nil, "", errWriterNoInventory
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("everyAuditRow names no producer row")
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

// writerReadCorpus reads a complete release capture: the current version, a complete corpus of
// real producer cases matched by name, each of a flow, a refusal only as a 4xx answer of the
// release's own route that ends its flow, and the release's inventory.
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
	if corpus.Version != writerCorpusVersion || !corpus.Complete || corpus.Source == "" || len(corpus.BrokerSHA256) != 64 || corpus.CatalogSHA256 == "" || len(corpus.Cases) == 0 {
		return corpus, fmt.Errorf("incomplete real compatibility capture")
	}
	if err := corpus.Inventory.problem(); err != nil {
		return corpus, err
	}
	if err := writerCaseProblem(corpus.Cases); err != nil {
		return corpus, err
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

// writerCaseProblem names what keeps cases from being matched by name: a case named twice or not
// at all, a case of no flow, a refusal that is no 4xx answer of the release's own route, or a
// case after its flow's refused step.
func writerCaseProblem(cases []writerCaptureCase) error {
	names, refused := map[string]bool{}, map[string]string{}
	for _, c := range cases {
		switch {
		case c.Name == "" || names[c.Name]:
			return fmt.Errorf("the capture names case %q twice or not at all", c.Name)
		case c.Run == "":
			return fmt.Errorf("case %q names no flow", c.Name)
		case refused[c.Run] != "":
			return fmt.Errorf("case %q follows %q, the refused step of its flow", c.Name, refused[c.Run])
		}
		names[c.Name] = true
		if c.Refusal != nil {
			if c.Refusal.Status < 400 || c.Refusal.Status > 499 || c.Refusal.Method == "" || !c.Refusal.target() {
				return fmt.Errorf("case %q records a refusal that is no 4xx answer of the release's own route", c.Name)
			}
			refused[c.Run] = c.Name
		}
	}
	return nil
}

// writerSameRow reports whether a and b are one row: kind, actor, linked identities, site, claims
// in order and the detail's bytes, which normalization leaves with every optional key's absence,
// primitive type and array order.
func writerSameRow(a, b writerCapturedRow) bool {
	return a.Kind == b.Kind && a.Actor == b.Actor && a.EnrollmentID == b.EnrollmentID && a.RequestID == b.RequestID &&
		a.GrantID == b.GrantID && a.Site == b.Site && slices.Equal(a.Claims, b.Claims) && bytes.Equal(a.Detail, b.Detail)
}

func writerSameCase(a, b writerCaptureCase) bool {
	return a.Name == b.Name && a.Flow == b.Flow && slices.Equal(a.Claims, b.Claims) && slices.EqualFunc(a.Rows, b.Rows, writerSameRow)
}

// writerMissingClaims is each variant that both corpus's inventory and the head's catalog name and
// that no row of corpus claims: a release capture missing one is incomplete.
func writerMissingClaims(corpus writerCorpus, catalog []writerCatalogRow) []writerCatalogRow {
	if corpus.Inventory == nil {
		return slices.Clone(catalog)
	}
	head, claimed := map[writerCatalogRow]bool{}, map[writerCatalogRow]bool{}
	for _, row := range catalog {
		head[row] = true
	}
	for _, c := range corpus.Cases {
		for _, row := range c.Rows {
			for _, claim := range row.Claims {
				claimed[claim] = true
			}
		}
	}
	var missing []writerCatalogRow
	for _, row := range corpus.Inventory.Rows {
		if head[row] && !claimed[row] {
			missing = append(missing, row)
		}
	}
	return missing
}

// writerRelease is one release capture as the head is compared with it: its cases by name and the
// catalog variants it holds, which its inventory names or its own capture claims. view is the
// release's cases as the comparison reads them, by the capture's own places: the captured cases,
// or under the approved exception their comparison views (exempt), and omitted is each view's
// omitted rows.
type writerRelease struct {
	name    string
	corpus  writerCorpus
	cases   map[string]int
	holds   map[writerCatalogRow]bool
	view    []writerCaptureCase
	omitted [][]writerOmission
}

func newWriterRelease(name string, corpus writerCorpus) writerRelease {
	r := writerRelease{name: name, corpus: corpus, cases: map[string]int{}, holds: map[writerCatalogRow]bool{}, view: corpus.Cases}
	if corpus.Inventory != nil {
		for _, row := range corpus.Inventory.Rows {
			r.holds[row] = true
		}
	}
	for i, c := range corpus.Cases {
		r.cases[c.Name] = i
		for _, row := range c.Rows {
			for _, claim := range row.Claims {
				r.holds[claim] = true
			}
		}
	}
	return r
}

// held reports whether the release holds a head row: the row claims a catalog variant, and the
// release's inventory names, or its own capture claims, every variant the row claims.
func (r writerRelease) held(row writerCapturedRow) bool {
	if len(row.Claims) == 0 {
		return false
	}
	for _, claim := range row.Claims {
		if !r.holds[claim] {
			return false
		}
	}
	return true
}

// The approved exception historical-cancelled-not-pending: after a pending request is cancelled,
// the judge that was already considering it may log one no-op request.judged row. A release that
// wrote it is compared without it, and a head that writes it fails. It applies only while the head
// catalog does not name writerExemptEntry; while the catalog names it, the comparison is the one
// without it. A row is recognized from its captured fields, never from its claims (writerExempt),
// and a release row is left out of the release's comparison view alone (writerRelease.exempt).
const writerExemptRule = "historical-cancelled-not-pending"

// writerExemptEntry is the head catalog entry whose presence switches the approved exception off.
var writerExemptEntry = writerCatalogRow{Kind: "request.judged", Site: "requests.Machine.LogJudged", Variant: "with not_pending"}

// writerExemptKeys are the exact detail keys of a row the approved exception recognizes.
var writerExemptKeys = []string{"asked", "checks", "model", "not_pending", "priced", "reason", "verdict"}

// writerExemptApplies reports whether the approved exception applies under the head's catalog.
func writerExemptApplies(catalog []writerCatalogRow) bool {
	return !slices.Contains(catalog, writerExemptEntry)
}

// writerExempt reports whether row j of one raw captured case is the row the approved exception
// recognizes: kind request.judged and site requests.Machine.LogJudged; a detail of exactly
// writerExemptKeys whose asked is the JSON boolean false, whose not_pending is a non-empty JSON
// string and whose verdict is the JSON string "not pending"; and an earlier request.cancelled row
// of the same raw case with the same non-empty request_id. An expiry, an expired judge hold and a
// cancellation in another case are no such cancellation.
func writerExempt(rows []writerCapturedRow, j int) bool {
	row := rows[j]
	if row.Kind != writerExemptEntry.Kind || row.Site != writerExemptEntry.Site || row.RequestID == "" {
		return false
	}
	var detail map[string]json.RawMessage
	if json.Unmarshal(row.Detail, &detail) != nil || len(detail) != len(writerExemptKeys) {
		return false
	}
	for _, key := range writerExemptKeys {
		if _, ok := detail[key]; !ok {
			return false
		}
	}
	value := func(key string) any {
		var v any
		if json.Unmarshal(detail[key], &v) != nil {
			return nil
		}
		return v
	}
	asked, isBool := value("asked").(bool)
	notPending, _ := value("not_pending").(string)
	verdict, _ := value("verdict").(string)
	return isBool && !asked && notPending != "" && verdict == "not pending" &&
		slices.ContainsFunc(rows[:j], func(earlier writerCapturedRow) bool {
			return earlier.Kind == "request.cancelled" && earlier.RequestID == row.RequestID
		})
}

// writerOmission is one release row that the approved exception leaves out of that release's
// comparison view: its release, its case, its zero-based index in the release's original captured
// case, and the rule.
type writerOmission struct {
	Release     string `json:"release"`
	Case        string `json:"case"`
	OriginalRow int    `json:"original_release_row"`
	Rule        string `json:"rule"`
}

// writerRowClaims is every claim of rows in row order, repetitions included, as a case holds them.
func writerRowClaims(rows []writerCapturedRow) []writerCatalogRow {
	claims := []writerCatalogRow{}
	for _, row := range rows {
		claims = append(claims, row.Claims...)
	}
	return claims
}

// exempt is r compared under the approved exception. Each case that holds a row writerExempt
// recognizes in that raw case is read, in the comparison, as a view without those rows: the
// retained rows unchanged and in order, Claims the retained rows' claims in row order,
// repetitions included, and every other field the case's own. Every other case is its captured
// case. The capture, the cases' places and the variants the release holds, from its original
// inventory and original claims, stay as they are.
func (r writerRelease) exempt() writerRelease {
	r.view = slices.Clone(r.corpus.Cases)
	r.omitted = make([][]writerOmission, len(r.view))
	for i, c := range r.corpus.Cases {
		for j := range c.Rows {
			if writerExempt(c.Rows, j) {
				r.omitted[i] = append(r.omitted[i], writerOmission{Release: r.name, Case: c.Name, OriginalRow: j, Rule: writerExemptRule})
			}
		}
		if r.omitted[i] == nil {
			continue
		}
		kept := make([]writerCapturedRow, 0, len(c.Rows)-len(r.omitted[i]))
		for j, row := range c.Rows {
			if !slices.ContainsFunc(r.omitted[i], func(o writerOmission) bool { return o.OriginalRow == j }) {
				kept = append(kept, row)
			}
		}
		r.view[i].Rows, r.view[i].Claims = kept, writerRowClaims(kept)
	}
	return r
}

// refusalBefore is the release's refusal of a step of flow run that the head wrote at or before
// its case at, or nil.
func (r writerRelease) refusalBefore(run string, at int, order map[string]int) *writerResponse {
	for _, c := range r.corpus.Cases {
		if place, ok := order[c.Name]; ok && c.Refusal != nil && c.Run == run && place <= at {
			return c.Refusal
		}
	}
	return nil
}

// writerReleaseRows is one release's part of one head case, as evidence records it: the head rows
// it holds and those it does not, each unheld row it pairs with a release row of the same kind and
// site and leaves out, whether its capture lacks the case, its refusal, and the rows the approved
// exception omits from its comparison view. No head row is ever omitted, so each head row index is
// the row's original one; a release row index is a comparison-view index in Paired and an original
// one in Omitted.
type writerReleaseRows struct {
	Held   []int `json:"held_original_head_rows"`
	Unheld []int `json:"unheld_original_head_rows"`
	// Paired holds each pair of an original head row and a comparison-view release row.
	Paired [][2]int `json:"paired_original_head_view_release_rows"`
	Lacks  bool     `json:"lacks_case,omitempty"`
	// Refusal is the release's refusal of this step, or for a case it lacks, of the earlier step
	// of the same flow that ended it.
	Refusal *writerResponse `json:"refusal,omitempty"`
	// Omitted is each row of the release's case that the approved exception leaves out of its
	// comparison view.
	Omitted []writerOmission `json:"omitted,omitempty"`
	// Problem fails the case, Unknown leaves it unjudged, and Alignment fails it unless the
	// whole-case rule holds.
	Problem   string `json:"problem,omitempty"`
	Unknown   string `json:"unknown,omitempty"`
	Alignment string `json:"alignment,omitempty"`
	// aligned is the comparison-view release row each held head row aligns with (writerAlign);
	// nil when no alignment exists.
	aligned map[int]int
}

// rows is the release's part of hc, the head's case at place at, and the release's own case as the
// comparison reads it (writerRelease.view). Under a stand-in inventory, a head row the release does
// not hold leaves nothing out and makes the comparison UNKNOWN, in a case the release lacks as in
// one it has. Under its own inventory, the release's rows align with the head's in order
// (writerAlign): each held head row takes one, and each other head row pairs with one of its kind
// and site, which both leave out, or takes none. A release may lack the case only when it holds
// none of its head rows and refused an earlier or the same step of the case's flow.
func (r writerRelease) rows(hc writerCaptureCase, at int, order map[string]int) (*writerReleaseRows, *writerCaptureCase) {
	part := &writerReleaseRows{Held: []int{}, Unheld: []int{}, Paired: [][2]int{}}
	held := make([]bool, len(hc.Rows))
	for j, row := range hc.Rows {
		held[j] = r.held(row)
		if held[j] {
			part.Held = append(part.Held, j)
		} else {
			part.Unheld = append(part.Unheld, j)
		}
	}
	standIn := ""
	if r.corpus.Inventory.standIn() && len(part.Unheld) > 0 {
		origin := "missing"
		if r.corpus.Inventory != nil {
			origin = r.corpus.Inventory.Origin
		}
		standIn = fmt.Sprintf("the release holds none of original head rows %v, and its %s stand-in inventory leaves no row out", part.Unheld, origin)
	}
	i, ok := r.cases[hc.Name]
	if !ok {
		part.Lacks = true
		part.Refusal = r.refusalBefore(hc.Run, at, order)
		switch {
		case len(part.Held) > 0:
			part.Problem = fmt.Sprintf("the capture lacks the case, and the release holds %d of its head rows", len(part.Held))
		case part.Refusal == nil:
			part.Problem = "the capture lacks the case, and its own route refused no earlier step of the case's flow with a 4xx answer"
		default:
			part.Unknown = standIn
		}
		return part, nil
	}
	c := &r.view[i]
	part.Refusal = c.Refusal
	if r.omitted != nil {
		part.Omitted = r.omitted[i]
	}
	if standIn != "" {
		part.Unknown = standIn
		return part, c
	}
	aligned, paired, ok := writerAlign(hc.Rows, held, c.Rows)
	if !ok {
		part.Alignment = fmt.Sprintf("the release's %d comparison-view rows do not align in order with original head rows %v, which it holds and which take one row each, and original head rows %v, which pair with a row of their kind and site or take none", len(c.Rows), part.Held, part.Unheld)
		return part, c
	}
	part.aligned, part.Paired = aligned, paired
	return part, c
}

// writerAlign aligns a release's rows of a case with the head's rows, keeping the order of both:
// each head row the release holds takes the release's next row, and each other head row either
// pairs with the release's next row, when that row has its kind and site, or takes none, a row the
// release never wrote. Every release row is taken. Where a head row may pair or take none, it
// pairs when the rest still align, so it pairs with the earliest row of its kind and site that no
// earlier held row takes and no later held row needs. No value is read: a held row that changed
// stays aligned with the row it takes, and fails there. aligned maps each held head row to its
// release row; ok is false when no alignment exists. The release rows are a comparison view.
func writerAlign(head []writerCapturedRow, held []bool, release []writerCapturedRow) (aligned map[int]int, paired [][2]int, ok bool) {
	n, m := len(head), len(release)
	// rest[j][k] reports whether head rows j.. align with release rows k..
	rest := make([][]bool, n+1)
	for j := range rest {
		rest[j] = make([]bool, m+1)
	}
	rest[n][m] = true
	pairs := func(j, k int) bool {
		return k < m && release[k].Kind == head[j].Kind && release[k].Site == head[j].Site && rest[j+1][k+1]
	}
	for j := n - 1; j >= 0; j-- {
		for k := m; k >= 0; k-- {
			if held[j] {
				rest[j][k] = k < m && rest[j+1][k+1]
			} else {
				rest[j][k] = pairs(j, k) || rest[j+1][k]
			}
		}
	}
	if !rest[0][0] {
		return nil, nil, false
	}
	aligned, paired = map[int]int{}, [][2]int{}
	k := 0
	for j := range head {
		switch {
		case held[j]:
			aligned[j] = k
			k++
		case pairs(j, k):
			paired = append(paired, [2]int{j, k})
			k++
		}
	}
	return aligned, paired, true
}

// writerCaseVerdict is the comparison of one head case with both releases. Shared names the
// release whose rows equal, together, the head rows both releases hold, and Guard is each
// original head row that the approved exception's head-row guard rejects.
type writerCaseVerdict struct {
	Case     string
	Status   auditStatus
	Why      string
	Base     *writerReleaseRows
	Previous *writerReleaseRows
	Shared   string
	Guard    []int
}

// writerCompare compares each head case with the case of the same name in base and previous
// (writerCompareCase), and answers, as "<release>/<case>", each release case the head never wrote.
// While the head's catalog does not name writerExemptEntry, the approved exception applies: the
// head is compared with each release's comparison views (writerRelease.exempt).
func writerCompare(head writerCorpus, base, previous writerRelease, catalog []writerCatalogRow) ([]writerCaseVerdict, []string) {
	exempt := writerExemptApplies(catalog)
	if exempt {
		base, previous = base.exempt(), previous.exempt()
	}
	order := map[string]int{}
	for i, c := range head.Cases {
		order[c.Name] = i
	}
	verdicts := make([]writerCaseVerdict, 0, len(head.Cases))
	for i, hc := range head.Cases {
		verdicts = append(verdicts, writerCompareCase(hc, i, order, base, previous, exempt))
	}
	var extra []string
	for _, r := range []writerRelease{base, previous} {
		for _, c := range r.corpus.Cases {
			if _, ok := order[c.Name]; !ok {
				extra = append(extra, r.name+"/"+c.Name)
			}
		}
	}
	return verdicts, extra
}

// writerCompareCase judges head case hc against both releases (writerRelease.rows). A case both
// releases hold whole keeps the whole-case rule: it equals one release's case. Otherwise a head
// row that one release alone holds equals its aligned row there, and the head rows both hold equal,
// together, their aligned rows of one release, the same one for the whole case. A head row that no
// release holds is left to closed-source-catalog. Under the approved exception (exempt), a head row
// that writerExempt recognizes in hc fails the case first, by its original index, before any
// stand-in UNKNOWN, alignment or whole-case rule; the releases' cases are their comparison views.
func writerCompareCase(hc writerCaptureCase, at int, order map[string]int, base, previous writerRelease, exempt bool) writerCaseVerdict {
	releases := [2]writerRelease{base, previous}
	var parts [2]*writerReleaseRows
	var cases [2]*writerCaptureCase
	for k, r := range releases {
		parts[k], cases[k] = r.rows(hc, at, order)
	}
	v := writerCaseVerdict{Case: hc.Name, Base: parts[0], Previous: parts[1]}
	fail := func(why string) writerCaseVerdict {
		v.Status, v.Why = auditFail, why
		return v
	}
	if exempt {
		for j := range hc.Rows {
			if writerExempt(hc.Rows, j) {
				v.Guard = append(v.Guard, j)
			}
		}
		if len(v.Guard) > 0 {
			return fail(fmt.Sprintf("original head rows %v satisfy %s, which omits rows from release comparison views only, never from the head", v.Guard, writerExemptRule))
		}
	}
	var problems, unknowns []string
	for k, part := range parts {
		if part.Problem != "" {
			problems = append(problems, releases[k].name+": "+part.Problem)
		}
		if part.Unknown != "" {
			unknowns = append(unknowns, releases[k].name+": "+part.Unknown)
		}
	}
	if len(problems) > 0 {
		return fail(strings.Join(problems, "; "))
	}
	if len(unknowns) > 0 {
		v.Status, v.Why = auditUnknown, strings.Join(unknowns, "; ")
		return v
	}
	if cases[0] != nil && cases[1] != nil && len(parts[0].Unheld) == 0 && len(parts[1].Unheld) == 0 {
		switch {
		case writerSameCase(hc, *cases[0]):
			v.Shared = releases[0].name
		case writerSameCase(hc, *cases[1]):
			v.Shared = releases[1].name
		default:
			return fail("both releases hold the whole case, and it equals neither release's comparison-view case")
		}
		v.Status = auditPass
		return v
	}
	for k, part := range parts {
		if cases[k] != nil && part.aligned == nil {
			problems = append(problems, releases[k].name+": "+part.Alignment)
		}
	}
	if len(problems) > 0 {
		return fail(strings.Join(problems, "; "))
	}
	holds := func(k, j int) bool { return cases[k] != nil && slices.Contains(parts[k].Held, j) }
	same := func(k, j int) bool { return writerSameRow(hc.Rows[j], cases[k].Rows[parts[k].aligned[j]]) }
	var both []int
	for j := range hc.Rows {
		switch b, p := holds(0, j), holds(1, j); {
		case b && p:
			both = append(both, j)
		case b && !same(0, j):
			problems = append(problems, fmt.Sprintf("original head row %d differs from comparison-view row %d of %s, the one release that holds it", j, parts[0].aligned[j], releases[0].name))
		case p && !same(1, j):
			problems = append(problems, fmt.Sprintf("original head row %d differs from comparison-view row %d of %s, the one release that holds it", j, parts[1].aligned[j], releases[1].name))
		}
	}
	if len(problems) > 0 {
		return fail(strings.Join(problems, "; "))
	}
	if len(both) > 0 {
		all := func(k int) bool {
			for _, j := range both {
				if !same(k, j) {
					return false
				}
			}
			return true
		}
		switch {
		case all(0):
			v.Shared = releases[0].name
		case all(1):
			v.Shared = releases[1].name
		default:
			return fail(fmt.Sprintf("original head rows %v, which both releases hold, equal the aligned comparison-view rows of neither release", both))
		}
	}
	v.Status = auditPass
	return v
}

// writerHeldCaseToRemove names the case the missing-held-case seed removes from a copy of base:
// the first head case that base holds a row of and whose removal leaves base claiming every
// variant it must (writerMissingClaims), so that only the comparison, not completeness, can
// catch it. It is "" when no case qualifies.
func writerHeldCaseToRemove(head, base writerCorpus, catalog []writerCatalogRow) string {
	release := newWriterRelease("base", base)
	for _, hc := range head.Cases {
		i, ok := release.cases[hc.Name]
		if !ok || !slices.ContainsFunc(hc.Rows, release.held) {
			continue
		}
		rest := base
		rest.Cases = slices.Delete(slices.Clone(base.Cases), i, i+1)
		if len(writerMissingClaims(rest, catalog)) == 0 {
			return hc.Name
		}
	}
	return ""
}

// The approved exception's controls run on private copies of the real base and previous captures
// of this case: the requester cancels a pending request while its judge waits on a Dispatch
// lookup, and the judge then logs the no-op row the exception omits.
const (
	writerExemptRun  = "writer-judged-not-pending"
	writerExemptCase = "request-judged/not-pending"
)

// writerExemptSource is corpus's real case of that cancellation, or why it cannot supply the
// controls: it must be a case of writerExemptRun whose three rows end in the row the approved
// exception recognizes, after row 1, the cancellation of its request.
func writerExemptSource(corpus writerCorpus) (writerCaptureCase, error) {
	i := slices.IndexFunc(corpus.Cases, func(c writerCaptureCase) bool { return c.Name == writerExemptCase })
	if i < 0 {
		return writerCaptureCase{}, fmt.Errorf("the capture holds no case %s", writerExemptCase)
	}
	c := corpus.Cases[i]
	if c.Run != writerExemptRun || len(c.Rows) != 3 || c.Rows[1].Kind != "request.cancelled" || c.Rows[1].RequestID != c.Rows[2].RequestID || !writerExempt(c.Rows, 2) {
		return c, fmt.Errorf("its case %s is no case of %s of three rows whose original row 2, which %s recognizes, follows original row 1, its request's cancellation", writerExemptCase, writerExemptRun, writerExemptRule)
	}
	return c, nil
}

// writerExemptOutcome is a control's comparison of the case: its status, each release row the
// approved exception omitted, by its original index, and each original head row the head-row
// guard rejected.
type writerExemptOutcome struct {
	Status  auditStatus      `json:"status"`
	Omitted []writerOmission `json:"omitted"`
	Guard   []int            `json:"head_guard_original_rows,omitempty"`
}

// writerExemptResult is one named control's required and observed outcome. Why is the
// comparison's own reason, or why the real captures cannot supply the control's inputs.
type writerExemptResult struct {
	Control  string
	Expected writerExemptOutcome
	Actual   writerExemptOutcome
	Why      string
}

// ok reports whether the control observed its required status for its own cause. Missing inputs,
// another status, UNKNOWN, or the status for another cause, fail the control.
func (r writerExemptResult) ok() bool {
	return r.Actual.Status == r.Expected.Status && slices.Equal(r.Actual.Omitted, r.Expected.Omitted) && slices.Equal(r.Actual.Guard, r.Expected.Guard)
}

// writerExemptInputs is one control's private copies of the comparator's inputs: the head's case,
// both release captures and the head catalog.
type writerExemptInputs struct {
	head           writerCaptureCase
	base, previous writerCorpus
	catalog        []writerCatalogRow
}

// releases changes both release copies alike: change takes a copy of a release's cases, holding a
// copy of the cancellation case's rows, and that case's place, and answers the cases to compare.
func (in *writerExemptInputs) releases(change func(cases []writerCaptureCase, at int) []writerCaptureCase) {
	for _, corpus := range []*writerCorpus{&in.base, &in.previous} {
		cases := slices.Clone(corpus.Cases)
		at := slices.IndexFunc(cases, func(c writerCaptureCase) bool { return c.Name == writerExemptCase })
		cases[at].Rows = slices.Clone(cases[at].Rows)
		corpus.Cases = change(cases, at)
	}
}

// judged changes row 2 of both releases' cancellation case, the row the exception recognizes.
func (in *writerExemptInputs) judged(change func(row *writerCapturedRow)) {
	in.releases(func(cases []writerCaptureCase, at int) []writerCaptureCase {
		change(&cases[at].Rows[2])
		return cases
	})
}

// detail changes the detail of row 2 of both releases' cancellation case. writerExemptSource
// parsed that detail as an object, and an object of raw JSON values always encodes.
func (in *writerExemptInputs) detail(change func(detail map[string]json.RawMessage)) {
	in.judged(func(row *writerCapturedRow) {
		var detail map[string]json.RawMessage
		_ = json.Unmarshal(row.Detail, &detail)
		change(detail)
		row.Detail, _ = json.Marshal(detail)
	})
}

// cancellation changes row 1, the cancellation, of both releases' case and of the head, which
// retains it.
func (in *writerExemptInputs) cancellation(change func(row *writerCapturedRow)) {
	in.releases(func(cases []writerCaptureCase, at int) []writerCaptureCase {
		change(&cases[at].Rows[1])
		return cases
	})
	change(&in.head.Rows[1])
}

// headRows makes rows the head's case, with their claims.
func (in *writerExemptInputs) headRows(rows ...writerCapturedRow) {
	in.head.Rows, in.head.Claims = rows, writerRowClaims(rows)
}

// writerExemptControls are the approved exception's named controls. Each starts from the positive
// twin: both release cases as captured, and a head case of base's rows 0 and 1 with their claims,
// compared with the exception on. Each other control changes only what its name says. A predicate
// condition is changed in both releases' row 2, so that a matching other release cannot hide it,
// and also in the head's row where the head retains the row it changes, so that omitting the
// changed release row by mistake would make the case pass. want is the comparison status the
// control requires; omitted reports whether each release's view must omit its row 2, and guard is
// each original head row the head-row guard must reject.
var writerExemptControls = []struct {
	name    string
	want    auditStatus
	omitted bool
	guard   []int
	change  func(in *writerExemptInputs)
}{
	{"positive-twin", auditPass, true, nil, func(*writerExemptInputs) {}},
	{"catalog-names-not-pending", auditFail, false, nil, func(in *writerExemptInputs) {
		in.catalog = append(slices.Clone(in.catalog), writerExemptEntry)
	}},
	{"head-writes-exempt-row", auditFail, true, []int{2}, func(in *writerExemptInputs) {
		source, _ := writerExemptSource(in.base)
		in.headRows(in.head.Rows[0], in.head.Rows[1], source.Rows[2])
	}},
	{"wrong-kind", auditFail, false, nil, func(in *writerExemptInputs) {
		in.judged(func(row *writerCapturedRow) { row.Kind = "request.denied" })
	}},
	{"wrong-site", auditFail, false, nil, func(in *writerExemptInputs) {
		in.judged(func(row *writerCapturedRow) { row.Site = "requests.Machine.applyDecisionAttempt" })
	}},
	{"asked-true", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { d["asked"] = json.RawMessage(`true`) })
	}},
	{"another-verdict", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { d["verdict"] = json.RawMessage(`"refused"`) })
	}},
	{"extra-detail-key", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { d["applied"] = json.RawMessage(`false`) })
	}},
	{"missing-detail-key", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { delete(d, "checks") })
	}},
	{"not-pending-absent", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { delete(d, "not_pending") })
	}},
	{"not-pending-empty", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { d["not_pending"] = json.RawMessage(`""`) })
	}},
	{"not-pending-not-string", auditFail, false, nil, func(in *writerExemptInputs) {
		in.detail(func(d map[string]json.RawMessage) { d["not_pending"] = json.RawMessage(`true`) })
	}},
	{"no-earlier-cancellation", auditFail, false, nil, func(in *writerExemptInputs) {
		in.releases(func(cases []writerCaptureCase, at int) []writerCaptureCase {
			c := &cases[at]
			c.Rows = slices.Delete(c.Rows, 1, 2)
			c.Claims = writerRowClaims(c.Rows)
			return cases
		})
		in.headRows(in.head.Rows[0])
	}},
	{"cancellation-only-later", auditFail, false, nil, func(in *writerExemptInputs) {
		in.releases(func(cases []writerCaptureCase, at int) []writerCaptureCase {
			c := &cases[at]
			c.Rows = []writerCapturedRow{c.Rows[0], c.Rows[2], c.Rows[1]}
			c.Claims = writerRowClaims(c.Rows)
			return cases
		})
	}},
	// The cancellation moves to a case of its own just before the compared one, in both releases.
	{"cancellation-only-in-earlier-case", auditFail, false, nil, func(in *writerExemptInputs) {
		in.releases(func(cases []writerCaptureCase, at int) []writerCaptureCase {
			earlier := cases[at]
			earlier.Name = writerExemptCase + "/earlier-cancellation"
			earlier.Rows = []writerCapturedRow{cases[at].Rows[1]}
			earlier.Claims = writerRowClaims(earlier.Rows)
			c := &cases[at]
			c.Rows = slices.Delete(c.Rows, 1, 2)
			c.Claims = writerRowClaims(c.Rows)
			return slices.Insert(cases, at, earlier)
		})
		in.headRows(in.head.Rows[0])
	}},
	{"another-request-id", auditFail, false, nil, func(in *writerExemptInputs) {
		in.judged(func(row *writerCapturedRow) { row.RequestID += "/another" })
	}},
	{"empty-request-id", auditFail, false, nil, func(in *writerExemptInputs) {
		in.judged(func(row *writerCapturedRow) { row.RequestID = "" })
		in.cancellation(func(row *writerCapturedRow) { row.RequestID = "" })
	}},
	// The head drops row 1, its cancellation: the exception still omits each release's row 2, and
	// the retained rows or their count fail.
	{"non-exempt-head-row-removed", auditFail, true, nil, func(in *writerExemptInputs) {
		in.headRows(in.head.Rows[0])
	}},
}

// writerExemptControlResults runs each of writerExemptControls through the head's own comparison
// (writerCompare), on private copies of the real base and previous captures and of the head's
// catalog without writerExemptEntry, and answers what each observed. The captures stay unchanged.
// These are controls of the comparator, never a comparison of the head's corpus.
func writerExemptControlResults(base, previous writerCorpus, catalog []writerCatalogRow) []writerExemptResult {
	on := slices.DeleteFunc(slices.Clone(catalog), func(row writerCatalogRow) bool { return row == writerExemptEntry })
	var missing []string
	for _, release := range []struct {
		name   string
		corpus writerCorpus
	}{{"base", base}, {"previous", previous}} {
		if _, err := writerExemptSource(release.corpus); err != nil {
			missing = append(missing, release.name+": "+err.Error())
		}
	}
	source, _ := writerExemptSource(base)
	results := make([]writerExemptResult, 0, len(writerExemptControls))
	for _, control := range writerExemptControls {
		r := writerExemptResult{Control: control.name, Expected: writerExemptOutcome{Status: control.want, Omitted: []writerOmission{}, Guard: control.guard}}
		if control.omitted {
			for _, release := range []string{"base", "previous"} {
				r.Expected.Omitted = append(r.Expected.Omitted, writerOmission{Release: release, Case: writerExemptCase, OriginalRow: 2, Rule: writerExemptRule})
			}
		}
		if len(missing) > 0 {
			r.Actual = writerExemptOutcome{Status: auditUnknown, Omitted: []writerOmission{}}
			r.Why = strings.Join(missing, "; ")
			results = append(results, r)
			continue
		}
		in := writerExemptInputs{head: source, base: base, previous: previous, catalog: on}
		in.headRows(slices.Clone(source.Rows[:2])...)
		control.change(&in)
		verdicts, _ := writerCompare(writerCorpus{Cases: []writerCaptureCase{in.head}}, newWriterRelease("base", in.base), newWriterRelease("previous", in.previous), in.catalog)
		v := verdicts[0]
		omitted := append(append([]writerOmission{}, v.Base.Omitted...), v.Previous.Omitted...)
		r.Actual, r.Why = writerExemptOutcome{Status: v.Status, Omitted: omitted, Guard: v.Guard}, v.Why
		results = append(results, r)
	}
	return results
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
// for row, its rows' sites and claims included: the file's indentation is no difference, and a
// changed value still is.
func TestAuditWriterSavedCaptureMatchesTheCorpusThatWroteIt(t *testing.T) {
	t.Parallel()
	claim := writerCatalogRow{Kind: "request.created", Site: "fixture.Site", Variant: "{}"}
	row := writerCapturedRow{Kind: "request.created", Actor: "fixture", Site: claim.Site, Claims: []writerCatalogRow{claim},
		Detail: json.RawMessage(`{"applied":false,"items":["b","a"],"n":9007199254740993,"nested":{"optional":null}}`)}
	corpus := writerCorpus{Version: writerCorpusVersion, Complete: true, Source: "fixture-source", BrokerSHA256: strings.Repeat("a", 64), CatalogSHA256: "fixture-catalog",
		Inventory: &writerInventory{ReleaseCommit: "fixture-commit", SourceCommit: "fixture-commit", SHA256: strings.Repeat("b", 64), Origin: writerInventoryOwn, Rows: []writerCatalogRow{claim}},
		Cases:     []writerCaptureCase{{Name: "fixture", Flow: "fixture flow", Run: "fixture-run", Claims: []writerCatalogRow{claim}, Rows: []writerCapturedRow{row}}}}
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
	if !writerSameCase(normalized.Cases[0], read.Cases[0]) || !slices.Equal(read.Cases[0].Rows[0].Claims, row.Claims) || read.Cases[0].Rows[0].Site != row.Site {
		t.Fatalf("a saved capture differs from the corpus that wrote it: %s, read back %s", normalized.Cases[0].Rows[0].Detail, read.Cases[0].Rows[0].Detail)
	}
	changed := read.Cases[0]
	changedRow := row
	changedRow.Detail = json.RawMessage(`{"applied":true,"items":["b","a"],"n":9007199254740993,"nested":{"optional":null}}`)
	changed.Rows = []writerCapturedRow{changedRow}
	if writerSameCase(normalized.Cases[0], changed) {
		t.Fatal("a changed value matched the capture")
	}
}
