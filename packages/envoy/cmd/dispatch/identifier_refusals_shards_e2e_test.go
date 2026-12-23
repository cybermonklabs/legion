//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// One process cannot run every case of TestIdentifierRefusalsLive inside a build Job's limit, so
// the proof runs it as fixed, disjoint shards, each in a Job of its own at the same head and
// inputs, and TestIdentifierRefusalsShardUnion checks the shards' records together. A shard is
// not a development selector: it runs every unit the rules below give it, and the union fails
// unless every required unit ran in exactly one shard.

const (
	idRefUnionDirsEnv            = "IDENTIFIER_REFUSALS_E2E_UNION_DIRS"
	idRefUnionHeadEnv            = "IDENTIFIER_REFUSALS_E2E_UNION_HEAD"
	idRefUnionRecoveryRecordEnv  = "IDENTIFIER_REFUSALS_E2E_UNION_RECOVERY_RECORD"
	idRefUnionSelectionRecordEnv = "IDENTIFIER_REFUSALS_E2E_UNION_SELECTION_RECORD"

	identifierShardRecordName   = "identifier-refusals-shard-record.json"
	identifierShardRecordSchema = "identifier-refusals-shard-record@v1"
	identifierShardCatchAll     = "main-control"
	// identifierProtectedTokensName is the private file beside a run's record that holds every
	// token pair the run protected (identifierSharedRig.protectTokens); its "private-" prefix keeps
	// it out of every scan of public evidence.
	identifierProtectedTokensName = "private-protected-tokens.json"

	identifierUnitEntry  = "entry"
	identifierUnitFamily = "family"
	identifierUnitRead   = "read"
	identifierUnitMixed  = "mixed"
	identifierUnitR4     = "r4"

	identifierPhaseWarning       = "warning-build"
	identifierPhaseNotApplicable = "warning-build/not-applicable"
	identifierPhaseRefusal       = "refusal-build"

	// identifierR4Family runs its cases one by one, so its cases are units of their own.
	identifierR4Family = "r4"
	// identifierReadsFamily reads more entries than one shard can run inside its limit, so each
	// entry it reads is a unit of its own (actRowIsReadEntry); its family unit stands for the
	// readers it runs outside those entries (actRowRunLegacyReaders).
	identifierReadsFamily = "reads"
)

// identifierShardUnit is one unit of work a shard runs: one form of an inventory entry in one
// phase, one registered family other than r4, one entry the reads family reads, one entry
// mixed-build runs, or one R4 case.
type identifierShardUnit struct {
	Kind  string `json:"kind"`
	Phase string `json:"phase,omitempty"`
	Name  string `json:"name"`
	Form  string `json:"form,omitempty"`
	PRow  string `json:"p_row,omitempty"`
}

func (u identifierShardUnit) key() string {
	return u.Kind + "\x00" + u.Phase + "\x00" + u.Name + "\x00" + u.Form
}

func (u identifierShardUnit) describe(routes map[string]identifierShardRoute) string {
	route := func(id string) string {
		if r, ok := routes[id]; ok {
			return fmt.Sprintf(" (%s %s field=%s branch=%s)", r.Method, r.Pattern, r.Field, r.Branch)
		}
		return ""
	}
	switch u.Kind {
	case identifierUnitEntry:
		return u.Phase + "/" + u.Name + "/" + u.Form + route(u.Name)
	case identifierUnitFamily:
		return "family " + u.Name
	case identifierUnitRead:
		return "read " + u.Name + route(u.Name)
	case identifierUnitMixed:
		return "mixed-build " + u.Name + route(u.Name)
	case identifierUnitR4:
		if u.PRow != "" {
			return "r4/" + u.Name + " (" + u.PRow + ")"
		}
		return "r4/" + u.Name
	}
	return strings.ReplaceAll(u.key(), "\x00", "/")
}

func sortIdentifierShardUnits(units []identifierShardUnit) {
	slices.SortFunc(units, func(a, b identifierShardUnit) int { return strings.Compare(a.key(), b.key()) })
}

type identifierShardRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Field   string `json:"field"`
	Branch  string `json:"branch"`
}

// identifierShardRule gives a shard every entry whose ID entries matches, every entry the reads
// family reads whose ID reads matches, every entry mixed-build runs whose ID mixed matches, every
// family it names and every R4 case whose group (the first segment of its name) it names. An entry
// rule names resources, so an entry of a resource no rule names runs in the catch-all. The logs
// family protects the values the keyed, structured-member and stored-identifier families seed,
// which each enforcement build's stop scans its stderr for, so those four share a shard
// (TestIdentifierRefusalsShardAssignment holds it).
type identifierShardRule struct {
	shard    string
	entries  *regexp.Regexp
	reads    *regexp.Regexp
	mixed    *regexp.Regexp
	families []string
	r4Groups []string
}

// Each shard's units take about 6000 s or less of a run's test time, measured by census, so its Job
// ends inside about 2 h with its build. A family that needs the upgraded database
// (identifierFamilyHook.NeedsUpgradedDB) costs its shard about 1800 s more, once, before any family.
var identifierShardRules = []identifierShardRule{
	{shard: "r01-post-1", entries: regexp.MustCompile(`^r01-post-api-v1-issues-`)},
	{shard: "r01-post-2", entries: regexp.MustCompile(`^r01-post-api-v1-(agents|artifacts|asks|comments|delivery|messages|priorities|results)-`)},
	{shard: "r01-post-3", entries: regexp.MustCompile(`^r01-post-api-(v1-projects|v2-(agents|artifacts|priorities|projects|session))-`), r4Groups: []string{"github"}},
	{shard: "r01-post-4", entries: regexp.MustCompile(`^r01-post-api-v2-(comments|issues|messages)-`)},
	{shard: "r01-other-1", entries: regexp.MustCompile(`^r01-delete-`), r4Groups: []string{"client-target", "client-refusal-log"}},
	{shard: "r01-other-2", entries: regexp.MustCompile(`^r01-(patch-|put-api-v1-|put-api-v2-asks-)`)},
	{shard: "r01-other-3", entries: regexp.MustCompile(`^r01-put-api-v2-(comments|issues|messages|projects|results|settings)-`), r4Groups: []string{"outputs"}},
	{shard: "r02-head", entries: regexp.MustCompile(`^r02-head-`), r4Groups: []string{"architecture-title", "architecture-failure", "broadcast-title", "delivery-title", "roster", "ci-refusal"}},
	{shard: "r02-get", entries: regexp.MustCompile(`^r02-get-`), families: []string{"client", "upload-clients", "reply-controls", "delivery-acceptance-controls", "own-session-subscriber-controls"}},
	{shard: "reads-get", reads: regexp.MustCompile(`^r02-get-`), families: []string{identifierReadsFamily}},
	{shard: "reads-head", reads: regexp.MustCompile(`^r02-head-`)},
	{shard: "r02-post-1", entries: regexp.MustCompile(`^r02-post-api-v1-(agents|artifacts)-`), families: []string{"compaction-run"}},
	{shard: "r02-post-2", entries: regexp.MustCompile(`^r02-post-api-v1-(asks|broadcasts|definitions)-`), families: []string{"suggestion-sweep-hold"}},
	{shard: "r02-post-3", entries: regexp.MustCompile(`^r02-post-api-v1-(comments|credential|issues|machine|me|signins)-`)},
	{shard: "r02-post-4", entries: regexp.MustCompile(`^r02-post-api-v2-`)},
	{shard: "r02-put-1", entries: regexp.MustCompile(`^r02-put-api-v1-(asks|comments|projects)-`), r4Groups: []string{"copies", "last-error", "cause"}},
	{shard: "r02-put-2", entries: regexp.MustCompile(`^r02-put-api-(v1-me|v2-credential)-`)},
	{shard: "r02-put-3", entries: regexp.MustCompile(`^r02-put-api-v2-asks-`)},
	// The steps and commit-set rows of the issues resource take most of these two shards.
	{shard: "r02-put-4", entries: regexp.MustCompile(`^r02-put-api-(v1-issues|v2-comments)-`)},
	{shard: "r02-put-5", entries: regexp.MustCompile(`^r02-put-api-v2-issues-`)},
	{shard: "r02-delete-patch-1", entries: regexp.MustCompile(`^r02-delete-api-v1-(artifacts|asks|comments)-`)},
	{shard: "r02-delete-patch-2", entries: regexp.MustCompile(`^r02-(delete-api-v1-(issues|me|messages|projects)|patch-api-v1)-`)},
	{shard: "r02-delete-patch-3", entries: regexp.MustCompile(`^r02-delete-api-v2-`)},
	{shard: "r02-delete-patch-4", entries: regexp.MustCompile(`^r02-patch-api-v2-me-`)},
	{shard: "r02-delete-patch-5", entries: regexp.MustCompile(`^r02-patch-api-v2-(artifacts|asks|comments|messages|projects)-`)},
	{shard: "r03-on-1", entries: regexp.MustCompile(`^r0[3-9]-`)},
	{shard: "r03-on-2", entries: regexp.MustCompile(`^r[1-9][0-9]-`)},
	{shard: "keyed", families: []string{"keyed", "keyed/legacy-refusal-replay", "keyed/w-created-replays", "legacy", "whole-set", "structured-member", "stored-identifier", "free-text", "logs"}},
	{shard: "mixed-build-1", mixed: regexp.MustCompile(`^r01-`), families: []string{famMiscMixedBuildFamily}},
	{shard: "mixed-build-2", mixed: regexp.MustCompile(`^(r02-delete-|r(0[3-9]|[1-9][0-9])-|issue-labels-)`)},
	{shard: "mixed-build-3", mixed: regexp.MustCompile(`^r02-(patch|post)-`)},
	{shard: "mixed-build-4", mixed: regexp.MustCompile(`^r02-put-`)},
	{shard: "r4-native-1", r4Groups: []string{"native", "claim-title", "scalars", "listener-reason"}},
	// The group refusal holds the R4 cases whose processes peak at up to 14 GiB, so it shares its
	// shard with no group that needs memory of its own.
	{shard: "r4-native-2", r4Groups: []string{"refusal", "target-read"}},
	{shard: "main-control", families: []string{identifierMainControlFamily}, r4Groups: []string{"historical"}},
	{shard: "main-control-r01-post-v1", families: []string{"main-control-r01-post-v1"}},
	{shard: "main-control-r01-delete-put", families: []string{"main-control-r01-delete-put"}},
	{shard: "main-control-r02-delete", families: []string{"main-control-r02-delete"}},
	{shard: "main-control-r02-get-head", families: []string{"main-control-r02-get-head"}},
	{shard: "main-control-r02-patch", families: []string{"main-control-r02-patch"}},
	{shard: "main-control-r02-post-v1", families: []string{"main-control-r02-post-v1"}},
	{shard: "main-control-r02-post-put-v2", families: []string{"main-control-r02-post-put-v2"}},
	{shard: "main-control-r02-put-v1", families: []string{"main-control-r02-put-v1"}},
	{shard: "main-control-r03-on", families: []string{"main-control-r03-on"}},
	{shard: "after-w", families: []string{"after-w-controls", "after-w-b-control", "after-w-outages"}},
}

// identifierShards is the fixed list of shards, in the order of their rules;
// scripts/e2e/dispatch-identifier-refusals.sh refuses any other name.
var identifierShards = func() []string {
	names := make([]string, 0, len(identifierShardRules))
	for _, r := range identifierShardRules {
		names = append(names, r.shard)
	}
	return names
}()

func (r identifierShardRule) matches(u identifierShardUnit) bool {
	switch u.Kind {
	case identifierUnitEntry:
		return r.entries != nil && r.entries.MatchString(u.Name)
	case identifierUnitFamily:
		return slices.Contains(r.families, u.Name)
	case identifierUnitRead:
		return r.reads != nil && r.reads.MatchString(u.Name)
	case identifierUnitMixed:
		return r.mixed != nil && r.mixed.MatchString(u.Name)
	case identifierUnitR4:
		group, _, _ := strings.Cut(u.Name, "/")
		return slices.Contains(r.r4Groups, group)
	}
	return false
}

// identifierShardOf is the one shard that runs u: the first rule that matches it, or the catch-all,
// so a new entry, read entry, mixed-build entry, family or case always lands in a shard. An entry's
// phases are not looked at, so every phase of an entry shares a shard: refusal-build compares each
// form with the answer warning-build recorded in the same process.
func identifierShardOf(u identifierShardUnit) string {
	for _, r := range identifierShardRules {
		if r.matches(u) {
			return r.shard
		}
	}
	return identifierShardCatchAll
}

func (in *identifierRefusalsInputs) holds(u identifierShardUnit) bool {
	return in.Shard == "" || identifierShardOf(u) == in.Shard
}

// holdsFamily reports whether the run starts family name: r4 wherever it holds one of its cases,
// reads and mixed-build wherever it holds the family's unit or one of the entries of inv the family
// runs as units of their own, and any other family where it holds the family's unit.
func (in *identifierRefusalsInputs) holdsFamily(name string, inv identifierInventoryFile) bool {
	family := in.holds(identifierShardUnit{Kind: identifierUnitFamily, Name: name})
	switch name {
	case identifierR4Family:
		return slices.ContainsFunc(r4RegisteredCases(), func(c r4Case) bool {
			return in.holds(identifierShardUnit{Kind: identifierUnitR4, Name: c.Name})
		})
	case identifierReadsFamily:
		return family || slices.ContainsFunc(inv.Entries, func(e identifierInventoryEntry) bool {
			return actRowIsReadEntry(e) && in.holds(identifierShardUnit{Kind: identifierUnitRead, Name: e.ID})
		})
	case famMiscMixedBuildFamily:
		return family || slices.ContainsFunc(inv.Entries, func(e identifierInventoryEntry) bool {
			return famMiscIsMixedEntry(e) && in.holds(identifierShardUnit{Kind: identifierUnitMixed, Name: e.ID})
		})
	}
	return family
}

// identifierShardRecord is what one run of TestIdentifierRefusalsLive ran, and with what. Manifest
// holds every field of the wrapper's manifest.json; every shard of one proof shares each of them
// but the ones identifierManifestStamp names, once identifierManifestNormal has taken the Job's own
// stamps out of it. ManifestSHA256 is the digest of the manifest file, which holds those stamps.
type identifierShardRecord struct {
	Schema          string                          `json:"schema"`
	Shard           string                          `json:"shard"`
	Mode            string                          `json:"mode"`
	HeadCommit      string                          `json:"head_commit"`
	TestedMain      string                          `json:"tested_main"`
	WarningCommit   string                          `json:"warning_commit"`
	InventorySHA256 string                          `json:"inventory_sha256"`
	RequiredSHA256  string                          `json:"required_sha256"`
	Manifest        map[string]string               `json:"manifest"`
	ManifestSHA256  string                          `json:"manifest_sha256"`
	StaticFailures  []string                        `json:"static_failures"`
	Routes          map[string]identifierShardRoute `json:"routes"`
	Required        []identifierShardUnit           `json:"required"`
	Ran             []identifierShardUnit           `json:"ran"`
	TestPassed      bool                            `json:"test_passed"`
	// WrapperVerdict is "pass" only where the wrapper's own checks of the run passed: the wrapper
	// writes it after the test, and a record without it is a failed shard.
	WrapperVerdict string `json:"wrapper_verdict,omitempty"`
	// DifferenceInventorySummarySHA256 is the digest of the summary.json the run's difference
	// inventory wrote, so the union takes no other run's inventory at the same commits for it.
	DifferenceInventorySummarySHA256 string `json:"difference_inventory_summary_sha256,omitempty"`
}

// identifierManifestFields flattens the wrapper's manifest.json into one value per dotted path. A
// null keeps its path, as "null", so a role or seeder that one shard lacks still compares.
func identifierManifestFields(doc map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		if m, ok := v.(map[string]any); ok {
			for key, child := range m {
				if path != "" {
					key = path + "." + key
				}
				walk(key, child)
			}
			return
		}
		switch v := v.(type) {
		case nil:
			out[path] = "null"
		case string:
			out[path] = v
		default:
			out[path] = fmt.Sprint(v)
		}
	}
	walk("", doc)
	return out
}

// identifierManifestStamp names why a manifest field may differ between the Jobs of one proof, and
// is "" for a field that every shard must share once identifierManifestNormal has taken the Job's
// own work directory and merge commit out of it.
func identifierManifestStamp(path string) string {
	switch path {
	case "checkout_head":
		return "the merge commit the Job's own checkout made"
	case "work_dir":
		return "the Job's own work directory"
	case "issuer_sha256":
		return "an executable the Job built"
	case "build_seconds":
		return "the Job's own build time"
	case "shard":
		return "the shard's own name"
	}
	switch path[strings.LastIndexByte(path, '.')+1:] {
	case "dispatch_sha256", "listener_sha256", "executable_sha256":
		return "an executable the Job built"
	}
	return ""
}

// identifierManifestNormal is value with the Job's own work directory and merge commit replaced:
// the stamps that a build path, H's commit, archive source and harness label, and a go version -m
// line carry.
func identifierManifestNormal(fields map[string]string, value string) string {
	if dir := fields["work_dir"]; dir != "" {
		value = strings.ReplaceAll(value, dir, "<work_dir>")
	}
	if head := fields["checkout_head"]; head != "" {
		value = strings.ReplaceAll(value, head, "<checkout_head>")
	}
	return value
}

func identifierShardUnitsSHA256(units []identifierShardUnit) string {
	sum := sha256.Sum256([]byte(strings.Join(identifierShardUnitKeys(units), "\n")))
	return hex.EncodeToString(sum[:])
}

// writeIdentifierShardRecord writes the run's record into its evidence directory. It is a cleanup
// of TestIdentifierRefusalsLive registered before every cleanup that can fail, so it runs after
// them and the record holds the test's whole verdict.
func writeIdentifierShardRecord(t *testing.T, in identifierRefusalsInputs, inventorySHA256 string, rule *identifierEntryRule, coverage *identifierCoverageTracker) {
	rec := identifierShardRecord{
		Schema:          identifierShardRecordSchema,
		Shard:           in.Shard,
		Mode:            in.Mode,
		TestedMain:      in.Base.DispatchCommit,
		WarningCommit:   in.Warning.DispatchCommit,
		InventorySHA256: inventorySHA256,
		Manifest:        map[string]string{},
		Routes:          map[string]identifierShardRoute{},
		Ran:             coverage.units(),
		TestPassed:      !t.Failed(),
	}
	if in.Manifest != "" {
		raw, err := os.ReadFile(in.Manifest)
		if err != nil {
			t.Errorf("shard record: read manifest: %v", err)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Errorf("shard record: decode manifest %s: %v", in.Manifest, err)
			return
		}
		sum := sha256.Sum256(raw)
		rec.ManifestSHA256 = hex.EncodeToString(sum[:])
		rec.Manifest = identifierManifestFields(doc)
		rec.HeadCommit = rec.Manifest["head_commit"]
	}
	if rule != nil {
		rec.StaticFailures = rule.staticFailures()
		rec.Required = rule.required
		rec.Routes = rule.routes
	}
	if inv, _ := identifierInventoryGlobal(); inv != nil {
		raw, err := os.ReadFile(filepath.Join(inv.dir, idRefInventorySummaryFile))
		if err != nil {
			t.Errorf("shard record: difference inventory summary: %v", err)
			return
		}
		rec.DifferenceInventorySummarySHA256 = sha256HexString(string(raw))
	}
	rec.RequiredSHA256 = identifierShardUnitsSHA256(rec.Required)
	pRows := map[string]string{}
	for _, c := range r4RegisteredCases() {
		pRows[c.Name] = c.PRow
	}
	for i := range rec.Ran {
		if rec.Ran[i].Kind == identifierUnitR4 {
			rec.Ran[i].PRow = pRows[rec.Ran[i].Name]
		}
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Errorf("shard record: encode: %v", err)
		return
	}
	if err := os.MkdirAll(in.EvidenceDir, 0o755); err != nil {
		t.Errorf("shard record: %v", err)
		return
	}
	path := filepath.Join(in.EvidenceDir, identifierShardRecordName)
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Errorf("shard record: %v", err)
		return
	}
	t.Logf("shard record %s: shard=%q required=%d ran=%d test_passed=%t", path, rec.Shard, len(rec.Required), len(rec.Ran), rec.TestPassed)
}

type identifierShardRecordFile struct {
	path   string
	record identifierShardRecord
}

func loadIdentifierShardRecords(dirs []string) ([]identifierShardRecordFile, []string) {
	var records []identifierShardRecordFile
	var problems []string
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != identifierShardRecordName {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var rec identifierShardRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", path, err))
				return nil
			}
			records = append(records, identifierShardRecordFile{path: path, record: rec})
			return nil
		})
		if err != nil {
			problems = append(problems, fmt.Sprintf("read shard records under %s: %v", dir, err))
		}
	}
	return records, problems
}

// writeIdentifierProtectedTokens writes tokens, every token pair the run protected, to its private
// file in dir, beside the run's record, for the union's scan of every shard's evidence
// (identifierShardEvidenceLeaks).
func writeIdentifierProtectedTokens(t testing.TB, dir string, tokens []identifierSideTokenPair) {
	data, err := json.Marshal(tokens)
	if err != nil {
		t.Errorf("protected tokens: encode: %v", err)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Errorf("protected tokens: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, identifierProtectedTokensName), append(data, '\n'), 0o600); err != nil {
		t.Errorf("protected tokens: %v", err)
		return
	}
	t.Logf("kept %d protected token pair(s) in %s", len(tokens), identifierProtectedTokensName)
}

// scanIdentifierEvidence scans every file under dir for tokens, but the private ones, whose
// "private-" names mark the fixture values they hold by design, and answers how many files it read.
func scanIdentifierEvidence(dir string, tokens []identifierSideTokenPair) (int, []identifierLeakFinding, error) {
	files := 0
	var findings []identifierLeakFinding
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), "private-") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if len(tokens) == 0 {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		findings = append(findings, scanDispatchLogLines(strings.Split(string(raw), "\n"), identifierLeakScanConfig{
			CaseID: "evidence/" + filepath.ToSlash(rel),
			Tokens: tokens,
		})...)
		return nil
	})
	return files, findings, err
}

// identifierShardEvidenceLeaks scans every file each record's evidence directory keeps (the
// directory holding the record), but the private ones, for every token pair any shard protected,
// read from each run's private file: a token one shard seeded must reach no shard's public output.
// A record whose directory holds no readable token file is a problem, since its tokens would go
// unscanned.
func identifierShardEvidenceLeaks(records []identifierShardRecordFile) (report, problems []string) {
	var tokens []identifierSideTokenPair
	seen := map[[2]string]bool{}
	for _, f := range records {
		path := filepath.Join(filepath.Dir(f.path), identifierProtectedTokensName)
		raw, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, fmt.Sprintf("shard %s (%s) keeps no readable %s, so its protected tokens go unscanned: %v", f.record.Shard, f.path, identifierProtectedTokensName, err))
			continue
		}
		var own []identifierSideTokenPair
		if err := json.Unmarshal(raw, &own); err != nil {
			problems = append(problems, fmt.Sprintf("shard %s (%s): decode %s: %v", f.record.Shard, f.path, identifierProtectedTokensName, err))
			continue
		}
		for _, tok := range own {
			if key := [2]string{tok.Left, tok.Right}; !seen[key] {
				seen[key] = true
				tokens = append(tokens, tok)
			}
		}
	}
	for _, f := range records {
		dir := filepath.Dir(f.path)
		files, findings, err := scanIdentifierEvidence(dir, tokens)
		if err != nil {
			problems = append(problems, fmt.Sprintf("shard %s: scan the evidence under %s: %v", f.record.Shard, dir, err))
			continue
		}
		report = append(report, fmt.Sprintf("shard %s: scanned %d public evidence file(s) under %s for the %d protected token pair(s) of every shard; findings=%d", f.record.Shard, files, dir, len(tokens), len(findings)))
		if len(findings) != 0 {
			problems = append(problems, fmt.Sprintf("shard %s's public evidence leaked a protected identifier: %s", f.record.Shard, formatLeakFindingsSummary(findings)))
		}
	}
	return report, problems
}

// identifierShardInventoryDir is the directory beside a shard's record where the wrapper copies the
// run's difference inventory.
const identifierShardInventoryDir = "difference-inventory"

type identifierShardInventory struct {
	summary       identifierInventorySummary
	summarySHA256 string
	differences   []identifierDifferenceRecord
	comparisons   []identifierComparisonRecord
	cases         []identifierInventoryCaseRecord
}

// readIdentifierShardInventory reads the difference inventory in dir: its summary, and each JSONL
// file whole, which must be the file the summary names by its digest, so a copy cut short, grown or
// changed after the run wrote its summary is no inventory of that run.
func readIdentifierShardInventory(dir string) (identifierShardInventory, error) {
	var inv identifierShardInventory
	raw, err := os.ReadFile(filepath.Join(dir, idRefInventorySummaryFile))
	if err != nil {
		return inv, err
	}
	inv.summarySHA256 = sha256HexString(string(raw))
	if err := json.Unmarshal(raw, &inv.summary); err != nil {
		return inv, fmt.Errorf("decode %s: %w", idRefInventorySummaryFile, err)
	}
	if err := readIdentifierInventoryRecords(dir, idRefInventoryDifferencesFile, inv.summary.Files, &inv.differences); err != nil {
		return inv, err
	}
	if err := readIdentifierInventoryRecords(dir, idRefInventoryComparisonsFile, inv.summary.Files, &inv.comparisons); err != nil {
		return inv, err
	}
	err = readIdentifierInventoryRecords(dir, idRefInventoryCasesFile, inv.summary.Files, &inv.cases)
	return inv, err
}

func readIdentifierInventoryRecords[T any](dir, name string, digests map[string]string, out *[]T) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	dec := json.NewDecoder(io.TeeReader(f, sum))
	for n := 1; ; n++ {
		var rec T
		err := dec.Decode(&rec)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s record %d: %w", name, n, err)
		}
		*out = append(*out, rec)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != digests[name] {
		return fmt.Errorf("%s has sha256 %s, and %s names %q", name, got, idRefInventorySummaryFile, digests[name])
	}
	return nil
}

// identifierCollectFailingReasons are the not-compared reasons of a case record whose case fails
// outside collect mode, each with where it fails. Every other reason the inventory records names a
// case that passes in either mode: no-w-to-b-comparison-in-case, unreachable-entry, no-b-in-mode,
// w-route-absent, shadowed-by-entry and unreachable-for-credential name a comparison the case makes
// no attempt at by design; w-to-b-comparisons-compared-no-area leaves each difference its
// comparisons found to differences.jsonl; ran-only-in-warning-build is recorded in collect mode
// alone, and outside it no check reads those forms.
var identifierCollectFailingReasons = map[string]string{
	"w-answer-not-observed":                    "compareWarningAnswer fails the case, since its comparison with W's stored answer cannot run",
	"did-not-run":                              "inventory/every-entry-ran fails each required form that did not run",
	"not-built-at-head":                        "inventory/every-entry-ran fails each static finding",
	idRefInventoryFailedBeforeComparisonReason: "the case failed",
	"skipped":                                  "the wrapper fails a run with a skipped case",
}

// identifierShardInventories is the union's gate on a collect census. In collect mode each
// comparison with W's stored answer (refusal-build, reads, reply-controls,
// keyed/legacy-refusal-replay, keyed/w-created-replays) records its W-to-B differences in
// differences.jsonl and counts its W-to-H differences in cases.jsonl in place of failing its case,
// and a refusal-build form with no W answer is recorded as not compared, so the shard passes with
// them; an R4 case's W-to-B differences are recorded too, and still fail it. Once any record's
// manifest names a difference inventory, every shard must keep its whole inventory beside its
// record (readIdentifierShardInventory), whose summary.json is the one its record names by digest
// and whose run is the record's mode, H commit, tested main and W commit: a shard that recorded
// nothing must not pass for one that found no difference. Each group of W-to-B difference records
// fails the union, and so does each case family's W-to-H count and each case recorded for a reason
// in identifierCollectFailingReasons. A difference a rule explained is no record, only a compat
// binding of its comparison that names the rule's entry. coverage counts the records read and, for
// each list entry, the comparisons whose bindings name it; it is "", and the gate adds no problem,
// for a census with no inventory.
func identifierShardInventories(records []identifierShardRecordFile) (coverage string, report, problems []string) {
	named := func(r identifierShardRecord) bool {
		v := r.Manifest["difference_inventory"]
		return v != "" && v != "null"
	}
	var ordered []identifierShardRecordFile
	var collecting []string
	for _, s := range identifierShards {
		for _, f := range records {
			if f.record.Shard == s {
				ordered = append(ordered, f)
				if named(f.record) {
					collecting = append(collecting, s)
				}
			}
		}
	}
	if len(collecting) == 0 {
		return "", nil, nil
	}

	// A W-to-B group is keyed as the inventory's own difference groups are (groupLocked); a W-to-H
	// group by its cases' family alone.
	type groupKey struct {
		family, comparator, area, kind, location, detail string
		left, right                                      identifierInventorySideShape
	}
	type group struct {
		count                 int
		cases                 map[string]bool
		firstCase, firstShard string
	}
	add := func(groups map[groupKey]*group, k groupKey, n int, caseID, shard string) {
		g := groups[k]
		if g == nil {
			g = &group{cases: map[string]bool{}, firstCase: caseID, firstShard: shard}
			groups[k] = g
		}
		g.count += n
		g.cases[caseID] = true
	}
	wToB, wToH := map[groupKey]*group{}, map[groupKey]*group{}
	modes := []identifierComparisonMode{compareWToB, compareWToH}
	explained := map[string]*[2]int{}
	for _, e := range identifierWToBList {
		explained[e.ID] = &[2]int{}
	}
	var comparisons, differences, unlisted [2]int
	var notCompared []string
	read := 0
	for _, f := range ordered {
		r := f.record
		if !named(r) {
			problems = append(problems, fmt.Sprintf("shard %s (%s) ran without the difference inventory, and shards %s ran with it: the union reads every shard's inventory", r.Shard, f.path, strings.Join(collecting, ", ")))
			continue
		}
		dir := filepath.Join(filepath.Dir(f.path), identifierShardInventoryDir)
		inv, err := readIdentifierShardInventory(dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("shard %s keeps no whole difference inventory in %s: %v; a shard whose inventory the union cannot read could hide a difference", r.Shard, dir, err))
			continue
		}
		head := r.Manifest["roles.H_or_P.commit"]
		if head == "null" {
			head = ""
		}
		another := false
		if r.DifferenceInventorySummarySHA256 != inv.summarySHA256 {
			problems = append(problems, fmt.Sprintf("shard %s's record names difference inventory summary sha256 %q, and %s in %s has %s: it is another run's inventory", r.Shard, r.DifferenceInventorySummarySHA256, idRefInventorySummaryFile, dir, inv.summarySHA256))
			another = true
		}
		for _, c := range []struct{ field, want string }{{"mode", r.Mode}, {"head_commit", head}, {"base_commit", r.TestedMain}, {"warning_commit", r.WarningCommit}} {
			if got := inv.summary.Run[c.field]; got != c.want {
				problems = append(problems, fmt.Sprintf("shard %s's difference inventory in %s was recorded for %s %q, and the shard's run had %q: it is another run's inventory", r.Shard, dir, c.field, got, c.want))
				another = true
			}
		}
		if another {
			continue
		}
		read++
		ownComparisons, ownDifferences := comparisons, differences
		for _, c := range inv.comparisons {
			i := slices.Index(modes, c.Mode)
			if i < 0 || c.Control {
				continue
			}
			comparisons[i]++
			seen, outside := map[string]bool{}, false
			for _, b := range c.Bindings {
				if b.Kind != "compat" && b.Kind != "compat-pattern" {
					continue
				}
				entry, _, _ := strings.Cut(b.Source, ":")
				entry, _, _ = strings.Cut(entry, " ")
				if explained[entry] == nil {
					outside = true
				} else if !seen[entry] {
					seen[entry] = true
					explained[entry][i]++
				}
			}
			if outside {
				unlisted[i]++
			}
		}
		for _, d := range inv.differences {
			if d.Mode != compareWToB {
				continue
			}
			differences[0]++
			add(wToB, groupKey{
				comparator: d.Comparator, area: d.Area, kind: d.Kind, location: d.LocationGroup, detail: d.Detail,
				left:  identifierInventorySideShape{Role: d.Left.Role, Observed: d.Left.Observed, Present: d.Left.Present, Type: d.Left.Type, Class: d.Left.Class},
				right: identifierInventorySideShape{Role: d.Right.Role, Observed: d.Right.Observed, Present: d.Right.Present, Type: d.Right.Type, Class: d.Right.Class},
			}, 1, d.CaseID, r.Shard)
		}
		for _, c := range inv.cases {
			family := identifierInventoryFamily(c.CaseID)
			if m := c.Modes[compareWToH]; m != nil && m.Differences > 0 {
				differences[1] += m.Differences
				add(wToH, groupKey{family: family}, m.Differences, c.CaseID, r.Shard)
			}
			if why, fails := identifierCollectFailingReasons[c.Reason]; fails && c.Status == "not-compared" {
				notCompared = append(notCompared, fmt.Sprintf("case %s (family %s, shard %s) was recorded not compared for %s (%s), and outside collect mode %s", c.CaseID, family, r.Shard, c.Reason, c.Detail, why))
			}
		}
		report = append(report, fmt.Sprintf("shard %s: read its difference inventory in %s: %d W-to-B comparisons with %d unexplained difference records, %d W-to-H comparisons with %d unexplained differences",
			r.Shard, dir, comparisons[0]-ownComparisons[0], differences[0]-ownDifferences[0], comparisons[1]-ownComparisons[1], differences[1]-ownDifferences[1]))
	}

	sorted := func(groups map[groupKey]*group) []groupKey {
		return slices.SortedFunc(maps.Keys(groups), func(a, b groupKey) int {
			if c := groups[b].count - groups[a].count; c != 0 {
				return c
			}
			return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
		})
	}
	shape := func(s identifierInventorySideShape) string {
		observed, present := "unobserved", "absent"
		if s.Observed {
			observed = "observed"
		}
		if s.Present {
			present = "present"
		}
		return fmt.Sprintf("%s=%s/%s,%s,%s", cmp.Or(s.Role, "-"), cmp.Or(s.Class, "-"), cmp.Or(s.Type, "-"), observed, present)
	}
	for _, k := range sorted(wToB) {
		g := wToB[k]
		problems = append(problems, fmt.Sprintf("unexplained W-to-B difference group: %d records in %d cases, area=%s location_group=%s kind=%s detail=%q comparator=%s %s %s; first case %s (shard %s); no rule of %s explains it",
			g.count, len(g.cases), k.area, k.location, k.kind, k.detail, k.comparator, shape(k.left), shape(k.right), g.firstCase, g.firstShard, wToBCompatibilityListVersion))
	}
	for _, k := range sorted(wToH) {
		g := wToH[k]
		problems = append(problems, fmt.Sprintf("unexplained W-to-H differences of family %s: %d in %d cases (the inventory counts them by case and records none by area or location); first case %s (shard %s); no rule of %s explains them",
			k.family, g.count, len(g.cases), g.firstCase, g.firstShard, wToBCompatibilityListVersion))
	}
	problems = append(problems, notCompared...)
	entries := make([]string, 0, len(identifierWToBList))
	for _, e := range identifierWToBList {
		entries = append(entries, fmt.Sprintf("%s=%d/%d", e.ID, explained[e.ID][0], explained[e.ID][1]))
	}
	coverage = fmt.Sprintf("difference inventories of %d shards: %d W-to-B comparisons with %d unexplained difference records, %d W-to-H comparisons with %d unexplained differences; W-to-B/W-to-H comparisons whose bindings name each list entry: %s; with a compat binding of no list entry: %d/%d",
		read, comparisons[0], differences[0], comparisons[1], differences[1], strings.Join(entries, " "), unlisted[0], unlisted[1])
	return coverage, report, problems
}

// identifierShardUnion is the union check: exactly one passed record per shard and no other; one
// head, tested main (the one the proof pinned), warning commit, inventory, required-unit list and
// value of every manifest field but each Job's own stamps; no static finding of
// inventory/every-entry-ran; and every unit that rule requires run in exactly one shard. Each
// problem names its unit by route and field, family or case. The report shows every compared field
// with its one value, and every stamped field with each shard's value.
func identifierShardUnion(records []identifierShardRecordFile, head string) (report, problems []string) {
	if len(records) == 0 {
		return nil, []string{"no shard record found"}
	}
	byShard := map[string][]identifierShardRecordFile{}
	for _, f := range records {
		r := f.record
		switch {
		case r.Schema != identifierShardRecordSchema:
			problems = append(problems, fmt.Sprintf("%s: schema %q, want %q", f.path, r.Schema, identifierShardRecordSchema))
			continue
		case r.Shard == "":
			problems = append(problems, fmt.Sprintf("%s: a run of every unit in one process, not a shard", f.path))
			continue
		case !slices.Contains(identifierShards, r.Shard):
			problems = append(problems, fmt.Sprintf("%s: shard %q is not one of %s", f.path, r.Shard, strings.Join(identifierShards, ", ")))
			continue
		}
		byShard[r.Shard] = append(byShard[r.Shard], f)
		if !r.TestPassed || r.WrapperVerdict != "pass" {
			problems = append(problems, fmt.Sprintf("shard %s did not pass (%s): test_passed=%t wrapper_verdict=%q", r.Shard, f.path, r.TestPassed, r.WrapperVerdict))
		}
		if r.HeadCommit == "" || r.ManifestSHA256 == "" {
			problems = append(problems, fmt.Sprintf("shard %s (%s) names no head commit or manifest: it did not run through the wrapper", r.Shard, f.path))
		}
		if got := identifierShardUnitsSHA256(r.Required); r.RequiredSHA256 != got {
			problems = append(problems, fmt.Sprintf("shard %s (%s): required_sha256 %s is not %s, the digest of its required units", r.Shard, f.path, r.RequiredSHA256, got))
		}
		if r.Mode == idRefModeComplete && r.Manifest["expected_tested_main"] != r.TestedMain {
			problems = append(problems, fmt.Sprintf("shard %s (%s) tested main %q, and its pinned EXPECTED_TESTED_MAIN is %q", r.Shard, f.path, r.TestedMain, r.Manifest["expected_tested_main"]))
		}
	}
	var kept []identifierShardRecordFile
	for _, s := range identifierShards {
		switch found := byShard[s]; len(found) {
		case 0:
			problems = append(problems, "no record for shard "+s)
		case 1:
			kept = append(kept, found[0])
		default:
			paths := make([]string, 0, len(found))
			for _, f := range found {
				paths = append(paths, f.path)
			}
			problems = append(problems, fmt.Sprintf("shard %s has %d records: %s", s, len(found), strings.Join(paths, ", ")))
		}
	}
	if len(kept) == 0 {
		return report, problems
	}

	identity := func(r identifierShardRecord) map[string]string {
		m := map[string]string{
			"mode":             r.Mode,
			"head_commit":      r.HeadCommit,
			"tested_main":      r.TestedMain,
			"warning_commit":   r.WarningCommit,
			"inventory_sha256": r.InventorySHA256,
			"required_sha256":  r.RequiredSHA256,
		}
		for path, v := range r.Manifest {
			if identifierManifestStamp(path) == "" {
				m["manifest."+path] = identifierManifestNormal(r.Manifest, v)
			}
		}
		return m
	}
	fields := map[string]bool{}
	stamped := map[string]bool{}
	for _, f := range kept {
		for k := range identity(f.record) {
			fields[k] = true
		}
		for path := range f.record.Manifest {
			if identifierManifestStamp(path) != "" {
				stamped[path] = true
			}
		}
	}
	report = append(report, fmt.Sprintf("%d shards; a manifest value shows <work_dir> and <checkout_head> where it held its Job's own work directory and merge commit", len(kept)))
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		shardsByValue := map[string][]string{}
		for _, f := range kept {
			v := identity(f.record)[field]
			shardsByValue[v] = append(shardsByValue[v], f.record.Shard)
		}
		if len(shardsByValue) == 1 {
			for v := range shardsByValue {
				report = append(report, fmt.Sprintf("same in every shard: %s = %q", field, v))
			}
			continue
		}
		var groups []string
		for _, v := range slices.Sorted(maps.Keys(shardsByValue)) {
			groups = append(groups, fmt.Sprintf("%q (%s)", v, strings.Join(shardsByValue[v], ", ")))
		}
		problems = append(problems, fmt.Sprintf("the shards disagree on %s: %s", field, strings.Join(groups, "; ")))
	}
	stampedValues := func(value func(identifierShardRecord) string) string {
		values := make([]string, 0, len(kept))
		for _, f := range kept {
			values = append(values, fmt.Sprintf("%s=%q", f.record.Shard, value(f.record)))
		}
		return strings.Join(values, " ")
	}
	for _, path := range slices.Sorted(maps.Keys(stamped)) {
		report = append(report, fmt.Sprintf("stamped by each Job (%s): manifest.%s: %s", identifierManifestStamp(path), path,
			stampedValues(func(r identifierShardRecord) string { return r.Manifest[path] })))
	}
	report = append(report, fmt.Sprintf("stamped by each Job (the manifest file, which holds those stamps): manifest_sha256: %s",
		stampedValues(func(r identifierShardRecord) string { return r.ManifestSHA256 })))
	if got := kept[0].record.HeadCommit; got != head {
		problems = append(problems, fmt.Sprintf("shard %s ran at head %q, and the union runs at %q", kept[0].record.Shard, got, head))
	}
	ref := kept[0].record

	reportedBy := map[string][]string{}
	for _, f := range kept {
		for _, s := range f.record.StaticFailures {
			reportedBy[s] = append(reportedBy[s], f.record.Shard)
		}
	}
	for _, s := range slices.Sorted(maps.Keys(reportedBy)) {
		problems = append(problems, fmt.Sprintf("inventory/every-entry-ran: %s (shards %s)", s, strings.Join(reportedBy[s], ", ")))
	}

	routes := map[string]identifierShardRoute{}
	type ranUnit struct {
		unit   identifierShardUnit
		shards []string
	}
	ran := map[string]*ranUnit{}
	for _, f := range kept {
		for id, r := range f.record.Routes {
			routes[id] = r
		}
		for _, u := range f.record.Ran {
			k := u.key()
			if ran[k] == nil {
				ran[k] = &ranUnit{unit: u}
			}
			ran[k].shards = append(ran[k].shards, f.record.Shard)
		}
	}
	required := map[string]bool{}
	for _, u := range ref.Required {
		k := u.key()
		required[k] = true
		switch r := ran[k]; {
		case r == nil:
			problems = append(problems, fmt.Sprintf("%s ran in no shard (the assignment gives it to shard %s)", u.describe(routes), identifierShardOf(u)))
		case len(r.shards) > 1:
			problems = append(problems, fmt.Sprintf("%s ran in %d shards: %s", u.describe(routes), len(r.shards), strings.Join(r.shards, ", ")))
		}
	}
	var unexpected []identifierShardUnit
	for k, r := range ran {
		if !required[k] {
			unexpected = append(unexpected, r.unit)
		}
	}
	sortIdentifierShardUnits(unexpected)
	for _, u := range unexpected {
		problems = append(problems, fmt.Sprintf("%s ran in shard %s, and inventory/every-entry-ran requires no such unit", u.describe(routes), strings.Join(ran[u.key()].shards, ", ")))
	}
	return report, problems
}

func identifierShardUnitKeys(units []identifierShardUnit) []string {
	keys := make([]string, 0, len(units))
	for _, u := range units {
		keys = append(keys, u.key())
	}
	slices.Sort(keys)
	return keys
}

// identifierRecoveryRecord is what the union reads of the recovery exercise's record, the
// inputs.json that dispatch-identifier-refusals-recovery.sh writes into its evidence: the run's
// role and fill pass, the kind of recovery image R it ran, signed or unsigned candidate, that R and
// the head it ran at.
type identifierRecoveryRecord struct {
	Role        string `json:"recovery_role"`
	FillPass    string `json:"fill_pass"`
	Kind        string `json:"recovery_kind"`
	Image       string `json:"recovery_image"`
	IndexDigest string `json:"recovery_index_digest"`
	HeadCommit  string `json:"head_commit"`
}

// identifierRecoverySelection is what the union reads of the record that selected R: R's kind
// ("" for a signed R, as the launcher reads it), and the digest of R's linux/amd64 platform
// manifest and of its index ("" for an image with none), the two fields the recovery exercise's
// launcher holds its --recovery-image and --recovery-index-digest to.
type identifierRecoverySelection struct {
	Selected struct {
		Kind           string `json:"kind"`
		PlatformDigest string `json:"amd64_platform_digest"`
		IndexDigest    string `json:"index_digest"`
	} `json:"selected"`
}

// identifierRecoveryRecordCheck holds the recovery exercise's record at recordPath to the recovery
// image R that the selection record at selectionPath selects. No shard runs R, so the proof
// reaches R only through that exercise: its record must be of a recovery run, since a rehearsal
// labels its target rehearsal and never R, and of a fill pass a proof takes, since the negative
// control never passes; and it must name the kind of R as its recovery_kind, R's platform digest as
// the digest of its recovery_image, R's index digest as its recovery_index_digest, and head, the
// head of the shards and of the union, as its head_commit.
func identifierRecoveryRecordCheck(recordPath, selectionPath, head string) (report, problems []string) {
	read := func(what, env, path string, into any) bool {
		if path == "" {
			problems = append(problems, fmt.Sprintf("no %s: %s names none", what, env))
			return false
		}
		raw, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(raw, into)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("cannot read the %s %s: %v", what, path, err))
			return false
		}
		return true
	}
	var record identifierRecoveryRecord
	var selection identifierRecoverySelection
	haveRecord := read("recovery exercise record", "IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD", recordPath, &record)
	haveSelection := read("selection record of R", "IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD", selectionPath, &selection)
	if !haveRecord || !haveSelection {
		return nil, problems
	}
	r := selection.Selected
	kind := cmp.Or(r.Kind, "signed")
	report = append(report, fmt.Sprintf("the recovery exercise record %s names recovery_role %q, fill_pass %q, recovery_kind %q, recovery_image %q, recovery_index_digest %q and head_commit %q; the selection record %s selects R of kind %q, with platform digest %q and index digest %q",
		recordPath, record.Role, record.FillPass, record.Kind, record.Image, record.IndexDigest, record.HeadCommit, selectionPath, kind, r.PlatformDigest, r.IndexDigest))
	if record.Role != idRefRecoveryRoleRecovery {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names recovery_role %q, not %q: a rehearsal labels its target rehearsal, never R", recordPath, record.Role, idRefRecoveryRoleRecovery))
	}
	if proofPasses := []string{idRefRecoveryFillNatural, idRefRecoveryFillForced, idRefRecoveryFillRetention}; !slices.Contains(proofPasses, record.FillPass) {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names fill_pass %q, not one a proof runs (%s): the negative control never passes", recordPath, record.FillPass, strings.Join(proofPasses, ", ")))
	}
	if record.Kind != kind {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names recovery_kind %q, and the selection record %s selects R of kind %q", recordPath, record.Kind, selectionPath, kind))
	}
	if !identifierRehearsalBareDigestRe.MatchString(r.PlatformDigest) {
		problems = append(problems, fmt.Sprintf("the selection record %s names no recovery image R: its selected.amd64_platform_digest %q is not sha256:<64 hex>", selectionPath, r.PlatformDigest))
	}
	if _, digest, _ := strings.Cut(record.Image, "@"); digest != r.PlatformDigest {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names recovery_image %q, which is not R: the selection record %s selects platform digest %q", recordPath, record.Image, selectionPath, r.PlatformDigest))
	}
	if record.IndexDigest != r.IndexDigest {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names recovery_index_digest %q, which is not R's: the selection record %s selects index digest %q", recordPath, record.IndexDigest, selectionPath, r.IndexDigest))
	}
	if record.HeadCommit != head {
		problems = append(problems, fmt.Sprintf("the recovery exercise record %s names head_commit %q, and the shards and the union are at head %q", recordPath, record.HeadCommit, head))
	}
	return report, problems
}

// identifierShardUnionCheck is the union over the shard records under dirs at head and the
// recovery exercise's record at recoveryRecord, held to the R the selection record at
// selectionRecord selects: its report lines and problems (identifierShardUnion,
// identifierRecoveryRecordCheck, identifierShardEvidenceLeaks and identifierShardInventories), the
// inventories' coverage, and, where there is no problem, its verdict line, which ends with that
// coverage in a collect census. The wrapper's PASS line takes the coverage from the verdict line at
// the head the union runs at.
func identifierShardUnionCheck(dirs []string, head, recoveryRecord, selectionRecord string) (report, problems []string, coverage, verdict string) {
	records, problems := loadIdentifierShardRecords(dirs)
	unionReport, unionProblems := identifierShardUnion(records, head)
	recoveryReport, recoveryProblems := identifierRecoveryRecordCheck(recoveryRecord, selectionRecord, head)
	evidenceReport, evidenceProblems := identifierShardEvidenceLeaks(records)
	coverage, inventoryReport, inventoryProblems := identifierShardInventories(records)
	report = slices.Concat(unionReport, recoveryReport, evidenceReport, inventoryReport)
	problems = slices.Concat(problems, unionProblems, recoveryProblems, evidenceProblems, inventoryProblems)
	if len(problems) != 0 {
		return report, problems, coverage, ""
	}
	verdict = fmt.Sprintf("every one of %d shards passed at head %s, each unit inventory/every-entry-ran requires ran in exactly one of them, no shard's public evidence holds a protected token, and the recovery exercise record names the recovery image R the selection record selects and that head", len(records), head)
	if coverage != "" {
		verdict += "; no shard recorded a W-to-B or W-to-H difference no list rule explains, or a case not compared for a reason that fails it outside collect mode; " + coverage
	}
	return report, problems, coverage, verdict
}

// TestIdentifierRefusalsShardUnion runs no stack: the wrapper's IDENTIFIER_REFUSALS_UNION mode
// gives it the directories that hold every shard's record, the commit it runs at, the recovery
// exercise's record and the record that selected the recovery image R, which it holds the exercise
// to (identifierRecoveryRecordCheck). It also scans every shard's public evidence for every
// shard's protected tokens (identifierShardEvidenceLeaks), which only the union can do: a shard's
// go-test.log and record are whole only after its run. In a collect census it fails on every
// difference the shards recorded in place of failing on it, and on every case recorded not
// compared for a reason that fails it outside collect mode (identifierShardInventories); its
// verdict line counts what it read.
func TestIdentifierRefusalsShardUnion(t *testing.T) {
	dirs := filepath.SplitList(os.Getenv(idRefUnionDirsEnv))
	head := strings.TrimSpace(os.Getenv(idRefUnionHeadEnv))
	if len(dirs) == 0 {
		t.Fatalf("%s names no directory of shard records: run the union as IDENTIFIER_REFUSALS_UNION=<dir> bash scripts/e2e/dispatch-identifier-refusals.sh", idRefUnionDirsEnv)
	}
	if !idRefFullCommitRe.MatchString(head) {
		t.Fatalf("%s=%q must be the full commit the union runs at", idRefUnionHeadEnv, head)
	}
	report, problems, coverage, verdict := identifierShardUnionCheck(dirs, head, os.Getenv(idRefUnionRecoveryRecordEnv), os.Getenv(idRefUnionSelectionRecordEnv))
	for _, line := range report {
		t.Log(line)
	}
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) != 0 {
		if coverage != "" {
			t.Log(coverage)
		}
		return
	}
	t.Log(verdict)
}

// TestIdentifierRefusalsShardAssignment holds the shard rules to the registry and inventory this
// build compiles: every rule names registered units and no unit two rules name, every shard holds
// a unit, and the wrapper refuses no shard this file lists; and it holds the split of reads and of
// mixed-build to the rules over an inventory of its own (identifierShardReadEntriesHold,
// identifierShardMixedEntriesHold). It runs no stack.
func TestIdentifierRefusalsShardAssignment(t *testing.T) {
	inv := loadIdentifierInventory(t)
	idRefRegistryMu.Lock()
	builderIDs := make([]string, 0, len(idRefEntryBuilders))
	for id := range idRefEntryBuilders {
		builderIDs = append(builderIDs, id)
	}
	families := make([]string, 0, len(idRefFamilyOrder))
	for _, name := range idRefFamilyOrder {
		if name != identifierR4Family {
			families = append(families, name)
		}
	}
	idRefRegistryMu.Unlock()
	cases := r4RegisteredCases()

	var units []identifierShardUnit
	for _, e := range inv.Entries {
		units = append(units, identifierShardUnit{Kind: identifierUnitEntry, Name: e.ID})
		if actRowIsReadEntry(e) {
			units = append(units, identifierShardUnit{Kind: identifierUnitRead, Name: e.ID})
		}
		if famMiscIsMixedEntry(e) {
			units = append(units, identifierShardUnit{Kind: identifierUnitMixed, Name: e.ID})
		}
	}
	for _, id := range builderIDs {
		units = append(units, identifierShardUnit{Kind: identifierUnitEntry, Name: id})
	}
	for _, name := range families {
		units = append(units, identifierShardUnit{Kind: identifierUnitFamily, Name: name})
	}
	for _, c := range cases {
		units = append(units, identifierShardUnit{Kind: identifierUnitR4, Name: c.Name})
	}

	held := map[string]int{}
	for _, u := range units {
		shard := identifierShardOf(u)
		if !slices.Contains(identifierShards, shard) {
			t.Errorf("%s: shard %q is not in the list", u.describe(nil), shard)
		}
		var named []string
		for _, r := range identifierShardRules {
			if r.matches(u) {
				named = append(named, r.shard)
			}
		}
		if len(named) > 1 {
			t.Errorf("%s: rules of shards %s all name it, so their order decides its shard", u.describe(nil), strings.Join(named, ", "))
		}
		if u.Kind == identifierUnitEntry {
			for _, phase := range []string{identifierPhaseWarning, identifierPhaseNotApplicable, identifierPhaseRefusal} {
				if s := identifierShardOf(identifierShardUnit{Kind: u.Kind, Phase: phase, Name: u.Name, Form: "ordinary"}); s != shard {
					t.Errorf("%s: %s runs in shard %s, its other phases in %s", u.Name, phase, s, shard)
				}
			}
		}
		held[shard]++
	}
	for _, s := range identifierShards {
		if held[s] == 0 {
			t.Errorf("shard %s holds no registered entry, read entry, mixed-build entry, family or R4 case", s)
		}
	}
	if !slices.Contains(identifierShards, identifierShardCatchAll) {
		t.Errorf("the catch-all %q is not a shard", identifierShardCatchAll)
	}

	seen := map[string]bool{}
	for _, r := range identifierShardRules {
		if seen[r.shard] {
			t.Errorf("shard %s has two rules", r.shard)
		}
		seen[r.shard] = true
		if r.entries != nil && !slices.ContainsFunc(inv.Entries, func(e identifierInventoryEntry) bool { return r.entries.MatchString(e.ID) }) {
			t.Errorf("shard %s: entry rule %s matches no inventory entry", r.shard, r.entries)
		}
		if r.reads != nil && !slices.ContainsFunc(inv.Entries, func(e identifierInventoryEntry) bool { return actRowIsReadEntry(e) && r.reads.MatchString(e.ID) }) {
			t.Errorf("shard %s: read rule %s matches no entry the reads family reads", r.shard, r.reads)
		}
		if r.mixed != nil && !slices.ContainsFunc(inv.Entries, func(e identifierInventoryEntry) bool { return famMiscIsMixedEntry(e) && r.mixed.MatchString(e.ID) }) {
			t.Errorf("shard %s: mixed-build rule %s matches no entry mixed-build runs", r.shard, r.mixed)
		}
		for _, name := range r.families {
			if name == identifierR4Family {
				t.Errorf("shard %s names family r4, whose cases its R4 groups assign", r.shard)
			} else if !slices.Contains(families, name) {
				t.Errorf("shard %s names family %q, which no file registers", r.shard, name)
			}
		}
		for _, group := range r.r4Groups {
			if !slices.ContainsFunc(cases, func(c r4Case) bool { return strings.HasPrefix(c.Name+"/", group+"/") }) {
				t.Errorf("shard %s names R4 group %q, which holds no registered case", r.shard, group)
			}
		}
	}

	together := []string{"logs", "keyed", "structured-member", "stored-identifier"}
	want := identifierShardOf(identifierShardUnit{Kind: identifierUnitFamily, Name: together[0]})
	for _, name := range together[1:] {
		if got := identifierShardOf(identifierShardUnit{Kind: identifierUnitFamily, Name: name}); got != want {
			t.Errorf("family %s runs in shard %s and logs in %s: logs scans its stderr for that family's protected values", name, got, want)
		}
	}

	script := filepath.Join("..", "..", "..", "..", "scripts", "e2e", "dispatch-identifier-refusals.sh")
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("read the wrapper: %v", err)
	}
	m := regexp.MustCompile(`(?m)^identifier_shards=\(([^)]*)\)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("%s holds no identifier_shards=(...) line", script)
	}
	if got := strings.Fields(string(m[1])); !slices.Equal(got, identifierShards) {
		t.Errorf("the wrapper's shards are %v, this file's %v", got, identifierShards)
	}

	for _, s := range identifierShards {
		t.Logf("shard %s holds %d registered units", s, held[s])
	}

	t.Run("read entries", identifierShardReadEntriesHold)
	t.Run("mixed-build entries", identifierShardMixedEntriesHold)
}

// identifierShardReadEntriesHold holds the reads family's split to the shard rules: each entry the
// family reads is a read unit in reads-get or reads-head by its method, while the same entry's
// phases stay in r02-get or r02-head; the family's own unit is reads-get's; a read entry no rule
// names falls to the catch-all; and a shard starts the family only where it holds one of the
// family's units.
func identifierShardReadEntriesHold(t *testing.T) {
	const (
		get   = "r02-get-api-v1-inbox-q-session-person-token"
		head  = "r02-head-api-v1-inbox-q-session-person-token"
		stray = "r02-trace-api-v1-inbox-q-session-person-token"
		label = "r06-get-api-v1-issues-q-label"
		write = "r02-get-api-v1-things-q-session"
	)
	read := func(id string) identifierShardUnit { return identifierShardUnit{Kind: identifierUnitRead, Name: id} }
	refusal := func(id string) identifierShardUnit {
		return identifierShardUnit{Kind: identifierUnitEntry, Phase: identifierPhaseRefusal, Name: id, Form: "ordinary"}
	}
	entry := func(id string, row int, class string) identifierInventoryEntry {
		return identifierInventoryEntry{ID: id, Row: row, Class: class}
	}
	inv := identifierInventoryFile{Entries: []identifierInventoryEntry{
		entry(get, 2, entryClassReads), entry(head, 2, entryClassReads), entry(label, 6, entryClassReads), entry(write, 2, "refuses"),
	}}
	withStray := identifierInventoryFile{Entries: append(slices.Clone(inv.Entries), entry(stray, 2, entryClassReads))}

	for _, c := range []struct {
		unit identifierShardUnit
		want string
	}{
		{read(get), "reads-get"},
		{read(head), "reads-head"},
		{read(stray), identifierShardCatchAll},
		{refusal(get), "r02-get"},
		{refusal(head), "r02-head"},
		{identifierShardUnit{Kind: identifierUnitFamily, Name: identifierReadsFamily}, "reads-get"},
	} {
		if got := identifierShardOf(c.unit); got != c.want {
			t.Errorf("%s runs in shard %s, want %s", c.unit.describe(nil), got, c.want)
		}
	}
	for _, e := range withStray.Entries {
		if got, want := actRowIsReadEntry(e), e.ID != label && e.ID != write; got != want {
			t.Errorf("entry %s (row %d, class %s): a read entry=%t, want %t", e.ID, e.Row, e.Class, got, want)
		}
	}

	for _, c := range []struct {
		shard  string
		inv    identifierInventoryFile
		reads  []string
		family bool
	}{
		{shard: "", inv: withStray, reads: []string{get, head, stray}, family: true},
		{shard: "reads-get", inv: withStray, reads: []string{get}, family: true},
		{shard: "reads-head", inv: withStray, reads: []string{head}, family: true},
		{shard: "r02-get", inv: withStray},
		{shard: "r02-head", inv: withStray},
		{shard: identifierShardCatchAll, inv: inv},
		{shard: identifierShardCatchAll, inv: withStray, reads: []string{stray}, family: true},
	} {
		in := identifierRefusalsInputs{Shard: c.shard}
		var held []string
		for _, e := range c.inv.Entries {
			if actRowIsReadEntry(e) && in.holds(read(e.ID)) {
				held = append(held, e.ID)
			}
		}
		if !slices.Equal(held, c.reads) {
			t.Errorf("shard %q holds the read entries %v, want %v", c.shard, held, c.reads)
		}
		if got := in.holdsFamily(identifierReadsFamily, c.inv); got != c.family {
			t.Errorf("shard %q over %d inventory entries starts the reads family=%t, want %t", c.shard, len(c.inv.Entries), got, c.family)
		}
	}
}

// identifierShardMixedEntriesHold holds mixed-build's split to the shard rules: each entry the
// family runs (famMiscIsMixedEntry) is a mixed-build unit in a mixed-build shard by its ID, while the
// same entry's phases stay in the shard of its entry rule; the family's own unit is mixed-build-1's;
// an entry no rule names falls to the catch-all; and a shard starts the family only where it holds
// one of the family's units.
func identifierShardMixedEntriesHold(t *testing.T) {
	const (
		post      = "r01-post-api-v1-issues-key-comments-actor-id"
		put       = "r02-put-api-v2-issues-key-steps-id-q-session-person-token"
		row       = "r09-post-api-v1-issues-key-artifacts-name-json"
		labels    = "issue-labels-create-v1"
		stray     = "r02-trace-api-v1-things-q-session-person-token"
		noControl = "r02-put-api-v2-issues-key-steps-id-q-session-broker-other-session"
		compat    = "r01-put-api-v1-issues-key-plans-id-actor-id"
	)
	mixed := func(id string) identifierShardUnit { return identifierShardUnit{Kind: identifierUnitMixed, Name: id} }
	refusal := func(id string) identifierShardUnit {
		return identifierShardUnit{Kind: identifierUnitEntry, Phase: identifierPhaseRefusal, Name: id, Form: "ordinary"}
	}
	control := &identifierInventoryControl{}
	entry := func(id, class string, ctl *identifierInventoryControl) identifierInventoryEntry {
		return identifierInventoryEntry{ID: id, Class: class, Control: ctl}
	}
	inv := identifierInventoryFile{Entries: []identifierInventoryEntry{
		entry(post, entryClassRefuses, control), entry(put, entryClassRefuses, control), entry(row, entryClassRefuses, control),
		entry(labels, entryClassRefuses, control), entry(noControl, entryClassRefuses, nil), entry(compat, entryClassCompat, nil),
	}}
	withStray := identifierInventoryFile{Entries: append(slices.Clone(inv.Entries), entry(stray, entryClassRefuses, control))}

	for _, c := range []struct {
		unit identifierShardUnit
		want string
	}{
		{mixed(post), "mixed-build-1"},
		{mixed(row), "mixed-build-2"},
		{mixed(labels), "mixed-build-2"},
		{mixed(put), "mixed-build-4"},
		{mixed(stray), identifierShardCatchAll},
		{refusal(post), "r01-post-1"},
		{refusal(put), "r02-put-5"},
		{refusal(row), "r03-on-1"},
		{identifierShardUnit{Kind: identifierUnitFamily, Name: famMiscMixedBuildFamily}, "mixed-build-1"},
	} {
		if got := identifierShardOf(c.unit); got != c.want {
			t.Errorf("%s runs in shard %s, want %s", c.unit.describe(nil), got, c.want)
		}
	}
	for _, e := range withStray.Entries {
		if got, want := famMiscIsMixedEntry(e), e.ID != noControl && e.ID != compat; got != want {
			t.Errorf("entry %s (class %s, control %t): a mixed-build entry=%t, want %t", e.ID, e.Class, e.Control != nil, got, want)
		}
	}

	for _, c := range []struct {
		shard   string
		inv     identifierInventoryFile
		entries []string
		family  bool
	}{
		{shard: "", inv: withStray, entries: []string{post, put, row, labels, stray}, family: true},
		{shard: "mixed-build-1", inv: withStray, entries: []string{post}, family: true},
		{shard: "mixed-build-2", inv: withStray, entries: []string{row, labels}, family: true},
		{shard: "mixed-build-3", inv: withStray},
		{shard: "mixed-build-4", inv: withStray, entries: []string{put}, family: true},
		{shard: "r01-post-1", inv: withStray},
		{shard: identifierShardCatchAll, inv: inv},
		{shard: identifierShardCatchAll, inv: withStray, entries: []string{stray}, family: true},
	} {
		in := identifierRefusalsInputs{Shard: c.shard}
		var held []string
		for _, e := range c.inv.Entries {
			if famMiscIsMixedEntry(e) && in.holds(mixed(e.ID)) {
				held = append(held, e.ID)
			}
		}
		if !slices.Equal(held, c.entries) {
			t.Errorf("shard %q holds the mixed-build entries %v, want %v", c.shard, held, c.entries)
		}
		if got := in.holdsFamily(famMiscMixedBuildFamily, c.inv); got != c.family {
			t.Errorf("shard %q over %d inventory entries starts mixed-build=%t, want %t", c.shard, len(c.inv.Entries), got, c.family)
		}
	}
}

// TestIdentifierRefusalsShardUnionNamesEachFault drives identifierShardUnion over records it
// writes itself: a whole passing set, whose shards differ in what each Job stamps, then the set
// with one fault each. It drives the union's check of the recovery exercise's record over a set it
// writes: the record of a recovery exercise that ran the selected R at the union's head, which
// passes, then one that names another image, index digest or head, a rehearsal's and a negative
// control's record, no record, no selection record and a selection record that names no R. It
// drives the union's evidence scan over shard directories it writes: one shard's public log holding
// a token only another shard protected, and a shard that keeps no token file. It drives the
// union's inventory gate over a collect census it writes: inventories whose differences list rules
// explained and whose cases are not compared for reasons that pass outside collect mode, which
// pass, are counted by entry and pass the union's own test, then one fault each: W-to-B records
// differing in one key field each, W-to-H counts of two families, a case not compared for each
// reason that fails outside collect mode, and a shard whose inventory is missing, cut, grown,
// changed, undecodable, of another run or not recorded at all. It runs no stack.
func TestIdentifierRefusalsShardUnionNamesEachFault(t *testing.T) {
	const (
		head       = "1111111111111111111111111111111111111111"
		testedMain = "2222222222222222222222222222222222222222"
		otherMain  = "8888888888888888888888888888888888888888"
	)
	inv := identifierInventoryFile{Entries: []identifierInventoryEntry{
		{ID: "r01-post-api-v1-things-title", Method: "POST", Pattern: "/api/v1/things", Field: "title", Class: "refuses", Ordinary: identifierInventoryOrdinary{Status: 201}},
		{ID: "r02-get-api-v1-things-q-session", Method: "GET", Pattern: "/api/v1/things", Field: "?session", Class: "refuses", WarningBuild: "absent", Ordinary: identifierInventoryOrdinary{Status: 200}},
		{ID: "r02-put-api-v1-things-key-owner", Method: "PUT", Pattern: "/api/v1/things/{key}", Field: "owner", Class: "refuses", Ordinary: identifierInventoryOrdinary{Status: 200}},
		{ID: "r02-get-api-v1-inbox-q-session-person-token", Row: 2, Method: "GET", Pattern: "/api/v1/inbox", Field: "?session", Branch: "person-token", Class: entryClassReads, Ordinary: identifierInventoryOrdinary{Status: 200}},
		{ID: "r02-head-api-v1-inbox-q-session-person-token", Row: 2, Method: "HEAD", Pattern: "/api/v1/inbox", Field: "?session", Branch: "person-token", Class: entryClassReads, Ordinary: identifierInventoryOrdinary{Status: 200}},
		{ID: "r02-patch-api-v1-things-key-q-session-person-token", Row: 2, Method: "PATCH", Pattern: "/api/v1/things/{key}", Field: "?session", Branch: "person-token", Class: entryClassRefuses, Control: &identifierInventoryControl{Form: "leading", WarningStatus: 200}, Ordinary: identifierInventoryOrdinary{Status: 200}},
	}}
	byID := map[string]identifierInventoryEntry{}
	builders := map[string]registeredEntryBuilder{}
	formSpecs := map[string]map[string]identifierFormSpec{}
	for _, e := range inv.Entries {
		byID[e.ID] = e
		builders[e.ID] = registeredEntryBuilder{ID: e.ID, Key: e.key(), Forms: requiredFormsForEntry(e)}
		formSpecs[e.ID] = map[string]identifierFormSpec{}
		for _, form := range requiredFormsForEntry(e) {
			spec, err := classifyIdentifierForm(e, byID, form)
			if err != nil {
				t.Fatal(err)
			}
			formSpecs[e.ID][form] = spec
		}
	}
	families := map[string]identifierFamilyHook{
		"keyed":                 {Name: "keyed", Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		identifierReadsFamily:   {Name: identifierReadsFamily, Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		famMiscMixedBuildFamily: {Name: famMiscMixedBuildFamily, Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		"main-control":          {Name: "main-control", Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		identifierR4Family:      {Name: identifierR4Family, Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
	}
	order := []string{"keyed", identifierReadsFamily, famMiscMixedBuildFamily, "main-control", identifierR4Family}
	cases := []r4Case{{Name: "github/workflow/all-failures", PRow: "P07"}, {Name: "native/decoded-interest", PRow: "P02"}}
	rule := identifierEveryEntryRanRule(idRefModeComplete, inv, builders, formSpecs, order, families, cases)
	if failures := rule.staticFailures(); len(failures) != 0 {
		t.Fatalf("the whole registry has static findings: %v", failures)
	}

	records := func(mutate func(map[string]*identifierShardRecord)) []identifierShardRecordFile {
		recs := map[string]*identifierShardRecord{}
		for i, s := range identifierShards {
			work := fmt.Sprintf("/work/tmp/dispatch-identifier-refusals.%08d", i)
			merge := fmt.Sprintf("c0ffee%034d", i)
			recs[s] = &identifierShardRecord{
				Schema: identifierShardRecordSchema, Shard: s, Mode: idRefModeComplete, HeadCommit: head,
				TestedMain: testedMain, WarningCommit: "3333333333333333333333333333333333333333",
				InventorySHA256: strings.Repeat("4", 64), RequiredSHA256: identifierShardUnitsSHA256(rule.required),
				Manifest: map[string]string{
					"mode": idRefModeComplete, "head_commit": head, "incorporated_main": testedMain, "expected_tested_main": testedMain,
					"checkout_head": merge, "checkout_tree": strings.Repeat("5", 40), "work_dir": work, "shard": s, "build_seconds": fmt.Sprint(600 + i),
					"roles.B.source_tree": strings.Repeat("6", 40), "roles.B.cli_sha256": strings.Repeat("7", 64),
					"roles.H_or_P.commit": merge, "roles.H_or_P.archive_source": "checkout:" + merge,
					"roles.H_or_P.dispatch_bin": work + "/bin/envoy-dispatch-head", "roles.H_or_P.dispatch_sha256": fmt.Sprintf("e%063d", i),
					"roles.H_or_P.apihost_harness.label": "api-host harness against revision " + merge + " (not cmd/dispatch, not serving image)",
					"issuer_sha256":                      fmt.Sprintf("f%063d", i),
				},
				ManifestSHA256: fmt.Sprintf("d%063d", i), StaticFailures: rule.staticFailures(), Routes: rule.routes, Required: rule.required,
				TestPassed: true, WrapperVerdict: "pass",
			}
		}
		for _, u := range rule.required {
			r := recs[identifierShardOf(u)]
			r.Ran = append(r.Ran, u)
		}
		if mutate != nil {
			mutate(recs)
		}
		var out []identifierShardRecordFile
		for _, s := range identifierShards {
			if r := recs[s]; r != nil {
				out = append(out, identifierShardRecordFile{path: s + "/" + identifierShardRecordName, record: *r})
			}
		}
		for s, r := range recs {
			if !slices.Contains(identifierShards, s) {
				out = append(out, identifierShardRecordFile{path: s + "/" + identifierShardRecordName, record: *r})
			}
		}
		return out
	}
	report, problems := identifierShardUnion(records(nil), head)
	if len(problems) != 0 {
		t.Fatalf("a whole passing set fails the union: %v", problems)
	}
	for _, want := range []string{
		`same in every shard: manifest.roles.H_or_P.dispatch_bin = "<work_dir>/bin/envoy-dispatch-head"`,
		`same in every shard: inventory_sha256 = "` + strings.Repeat("4", 64) + `"`,
		"stamped by each Job (an executable the Job built): manifest.roles.H_or_P.dispatch_sha256: r01-post-1=",
		"stamped by each Job (the manifest file, which holds those stamps): manifest_sha256: r01-post-1=",
	} {
		if !slices.ContainsFunc(report, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Errorf("no report line starts %q; report: %v", want, report)
		}
	}

	refusal := identifierShardUnit{Kind: identifierUnitEntry, Phase: identifierPhaseRefusal, Name: "r01-post-api-v1-things-title", Form: "lf"}
	getRead := identifierShardUnit{Kind: identifierUnitRead, Name: "r02-get-api-v1-inbox-q-session-person-token"}
	headRead := identifierShardUnit{Kind: identifierUnitRead, Name: "r02-head-api-v1-inbox-q-session-person-token"}
	mixedEntry := identifierShardUnit{Kind: identifierUnitMixed, Name: "r02-patch-api-v1-things-key-q-session-person-token"}
	githubCase := identifierShardUnit{Kind: identifierUnitR4, Name: "github/workflow/all-failures"}
	missingBuilder := inv
	missingBuilder.Entries = append(slices.Clone(inv.Entries), identifierInventoryEntry{ID: "r02-patch-api-v1-things-key-label", Method: "PATCH", Pattern: "/api/v1/things/{key}", Field: "labels[]"})
	brokenRule := identifierEveryEntryRanRule(idRefModeComplete, missingBuilder, builders, formSpecs, order, families, cases)
	manifestField := func(shard, path, value string) func(map[string]*identifierShardRecord) {
		return func(r map[string]*identifierShardRecord) {
			m := maps.Clone(r[shard].Manifest)
			m[path] = value
			r[shard].Manifest = m
		}
	}
	for _, c := range []struct {
		name   string
		mutate func(map[string]*identifierShardRecord)
		head   string
		want   string
	}{
		{name: "missing shard", mutate: func(r map[string]*identifierShardRecord) { delete(r, "r02-get") }, want: "no record for shard r02-get"},
		{name: "unknown shard", mutate: func(r map[string]*identifierShardRecord) { x := *r["r02-get"]; x.Shard = "r99"; r["r99"] = &x }, want: `shard "r99" is not one of`},
		{name: "not a shard", mutate: func(r map[string]*identifierShardRecord) { x := *r["r02-get"]; x.Shard = ""; r["whole"] = &x }, want: "not a shard"},
		{name: "failed shard", mutate: func(r map[string]*identifierShardRecord) { r["r02-put-1"].TestPassed = false }, want: "shard r02-put-1 did not pass"},
		{name: "no wrapper verdict", mutate: func(r map[string]*identifierShardRecord) { r["r02-put-1"].WrapperVerdict = "" }, want: "shard r02-put-1 did not pass"},
		{name: "another head", mutate: func(r map[string]*identifierShardRecord) {
			r["r03-on-1"].HeadCommit = "7777777777777777777777777777777777777777"
		}, want: "the shards disagree on head_commit"},
		{name: "another tested main", mutate: func(r map[string]*identifierShardRecord) {
			r["r03-on-1"].TestedMain = otherMain
			manifestField("r03-on-1", "incorporated_main", otherMain)(r)
			manifestField("r03-on-1", "expected_tested_main", otherMain)(r)
		}, want: "the shards disagree on tested_main"},
		{name: "tested main not the pinned one", mutate: manifestField("r03-on-1", "expected_tested_main", otherMain), want: "and its pinned EXPECTED_TESTED_MAIN is"},
		{name: "another input", mutate: manifestField("r03-on-1", "roles.B.cli_sha256", strings.Repeat("9", 64)), want: "the shards disagree on manifest.roles.B.cli_sha256"},
		{name: "another source tree", mutate: manifestField("r03-on-1", "roles.B.source_tree", strings.Repeat("9", 40)), want: "the shards disagree on manifest.roles.B.source_tree"},
		{name: "a build path beyond the work directory", mutate: manifestField("r03-on-1", "roles.H_or_P.dispatch_bin", "/elsewhere/bin/envoy-dispatch-head"), want: "the shards disagree on manifest.roles.H_or_P.dispatch_bin"},
		{name: "another inventory", mutate: func(r map[string]*identifierShardRecord) { r["r4-native-1"].InventorySHA256 = strings.Repeat("9", 64) }, want: "the shards disagree on inventory_sha256"},
		{name: "union at another head", head: "7777777777777777777777777777777777777777", want: "and the union runs at"},
		{name: "missing unit", mutate: func(r map[string]*identifierShardRecord) {
			s := r[identifierShardOf(refusal)]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.key() == refusal.key() })
		}, want: "refusal-build/r01-post-api-v1-things-title/lf (POST /api/v1/things field=title branch=) ran in no shard"},
		{name: "duplicated unit", mutate: func(r map[string]*identifierShardRecord) {
			r["r4-native-1"].Ran = append(r["r4-native-1"].Ran, refusal)
		}, want: "refusal-build/r01-post-api-v1-things-title/lf (POST /api/v1/things field=title branch=) ran in 2 shards"},
		{name: "duplicated family", mutate: func(r map[string]*identifierShardRecord) {
			r["r01-post-1"].Ran = append(r["r01-post-1"].Ran, identifierShardUnit{Kind: identifierUnitFamily, Name: "keyed"})
		}, want: "family keyed ran in 2 shards"},
		{name: "missing read entry", mutate: func(r map[string]*identifierShardRecord) {
			s := r[identifierShardOf(headRead)]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.key() == headRead.key() })
		}, want: "read r02-head-api-v1-inbox-q-session-person-token (HEAD /api/v1/inbox field=?session branch=person-token) ran in no shard (the assignment gives it to shard reads-head)"},
		{name: "duplicated read entry", mutate: func(r map[string]*identifierShardRecord) { r["r02-get"].Ran = append(r["r02-get"].Ran, getRead) },
			want: "read r02-get-api-v1-inbox-q-session-person-token (GET /api/v1/inbox field=?session branch=person-token) ran in 2 shards: r02-get, reads-get"},
		{name: "duplicated reads family", mutate: func(r map[string]*identifierShardRecord) {
			r["reads-head"].Ran = append(r["reads-head"].Ran, identifierShardUnit{Kind: identifierUnitFamily, Name: identifierReadsFamily})
		}, want: "family reads ran in 2 shards: reads-get, reads-head"},
		{name: "missing mixed-build entry", mutate: func(r map[string]*identifierShardRecord) {
			s := r[identifierShardOf(mixedEntry)]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.key() == mixedEntry.key() })
		}, want: "mixed-build r02-patch-api-v1-things-key-q-session-person-token (PATCH /api/v1/things/{key} field=?session branch=person-token) ran in no shard (the assignment gives it to shard mixed-build-3)"},
		{name: "duplicated mixed-build entry", mutate: func(r map[string]*identifierShardRecord) {
			r["r02-delete-patch-2"].Ran = append(r["r02-delete-patch-2"].Ran, mixedEntry)
		}, want: "mixed-build r02-patch-api-v1-things-key-q-session-person-token (PATCH /api/v1/things/{key} field=?session branch=person-token) ran in 2 shards: r02-delete-patch-2, mixed-build-3"},
		{name: "duplicated mixed-build family", mutate: func(r map[string]*identifierShardRecord) {
			r["mixed-build-3"].Ran = append(r["mixed-build-3"].Ran, identifierShardUnit{Kind: identifierUnitFamily, Name: famMiscMixedBuildFamily})
		}, want: "family mixed-build ran in 2 shards: mixed-build-1, mixed-build-3"},
		{name: "missing case", mutate: func(r map[string]*identifierShardRecord) {
			s := r[identifierShardOf(githubCase)]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.Kind == identifierUnitR4 })
		}, want: "r4/github/workflow/all-failures (P07) ran in no shard"},
		{name: "removed builder", mutate: func(r map[string]*identifierShardRecord) {
			for _, s := range r {
				s.StaticFailures = brokenRule.staticFailures()
			}
		}, want: "lack a registered builder (first 20): r02-patch-api-v1-things-key-label (PATCH /api/v1/things/{key} field=labels[] branch=)"},
		{name: "another required set", mutate: func(r map[string]*identifierShardRecord) {
			r["r02-post-1"].Required = r["r02-post-1"].Required[1:]
			r["r02-post-1"].RequiredSHA256 = identifierShardUnitsSHA256(r["r02-post-1"].Required)
		}, want: "the shards disagree on required_sha256"},
		{name: "required digest not its units", mutate: func(r map[string]*identifierShardRecord) { r["r02-post-1"].Required = r["r02-post-1"].Required[1:] }, want: "the digest of its required units"},
	} {
		t.Run(c.name, func(t *testing.T) {
			at := head
			if c.head != "" {
				at = c.head
			}
			_, problems := identifierShardUnion(records(c.mutate), at)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, c.want) }) {
				t.Errorf("no problem names %q; problems: %v", c.want, problems)
			}
		})
	}

	// recoveryRecord writes the record of a recovery exercise that ran the signed R (rPlatform,
	// rIndex) at head, as dispatch-identifier-refusals-recovery.sh writes the inputs.json of its
	// evidence, with edit's changes, and answers its path; recoverySelection writes a record that
	// selects the image whose platform digest is platform, with rIndex, and with edit's changes to
	// its selected object.
	rPlatform, rIndex := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	writeJSON := func(t *testing.T, path string, v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	recoveryRecord := func(t *testing.T, edit func(inputs map[string]any)) string {
		inputs := map[string]any{
			"recovery_role": "recovery", "fill_pass": "natural", "recovery_kind": "signed", "recovery_image": "registry.example.test/envoy@" + rPlatform,
			"recovery_commit": testedMain, "recovery_index_digest": rIndex, "selection_record_sha256": strings.Repeat("c", 64),
			"head_commit": head, "warning_commit": "3333333333333333333333333333333333333333", "derived_migrations": []string{},
		}
		if edit != nil {
			edit(inputs)
		}
		return writeJSON(t, filepath.Join(t.TempDir(), "inputs.json"), inputs)
	}
	recoverySelection := func(t *testing.T, platform string, edit func(selected map[string]any)) string {
		selected := map[string]any{"tag": "none (signed main image)", "tag_commit": testedMain, "amd64_platform_digest": platform, "index_digest": rIndex}
		if edit != nil {
			edit(selected)
		}
		return writeJSON(t, filepath.Join(t.TempDir(), "selection-record.json"), map[string]any{
			"selected":            selected,
			"startup_expectation": map[string]any{"migrations": []string{}, "recovery_only": []string{}},
		})
	}
	candidate := func(selected map[string]any) { selected["kind"] = "unsigned-candidate" }

	t.Run("recovery record", func(t *testing.T) {
		root := t.TempDir()
		for _, f := range records(nil) {
			dir := filepath.Join(root, f.record.Shard)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeJSON(t, filepath.Join(dir, identifierShardRecordName), f.record)
			writeJSON(t, filepath.Join(dir, identifierProtectedTokensName), []identifierSideTokenPair{})
		}
		ofR, selectingR := recoveryRecord(t, nil), recoverySelection(t, rPlatform, nil)
		report, problems, _, verdict := identifierShardUnionCheck([]string{root}, head, ofR, selectingR)
		if len(problems) != 0 {
			t.Fatalf("a whole passing set and the record of a recovery exercise that ran R at its head fail the union: %v", problems)
		}
		wantReport := "the recovery exercise record " + ofR + ` names recovery_role "recovery", fill_pass "natural", recovery_kind "signed", recovery_image "registry.example.test/envoy@` + rPlatform + `"`
		if !slices.ContainsFunc(report, func(line string) bool { return strings.HasPrefix(line, wantReport) }) {
			t.Errorf("no report line starts %q; report: %v", wantReport, report)
		}
		if !strings.HasSuffix(verdict, ", and the recovery exercise record names the recovery image R the selection record selects and that head") {
			t.Errorf("the union's verdict line does not name the recovery exercise's R: %s", verdict)
		}
		ofCandidate := recoveryRecord(t, func(m map[string]any) { m["recovery_kind"] = "unsigned-candidate" })
		if _, problems, _, _ := identifierShardUnionCheck([]string{root}, head, ofCandidate, recoverySelection(t, rPlatform, candidate)); len(problems) != 0 {
			t.Errorf("the record of a recovery exercise that ran an unsigned candidate R, held to the record that selected it, fails the union: %v", problems)
		}
		selectingCandidate := recoverySelection(t, rPlatform, candidate)
		otherImage := "registry.example.test/envoy@sha256:" + strings.Repeat("c", 64)
		otherIndex := "sha256:" + strings.Repeat("d", 64)
		for _, c := range []struct{ name, record, selection, want string }{
			{name: "another image", record: recoveryRecord(t, func(m map[string]any) { m["recovery_image"] = otherImage }), selection: selectingR,
				want: fmt.Sprintf("names recovery_image %q, which is not R: the selection record %s selects platform digest %q", otherImage, selectingR, rPlatform)},
			{name: "another index digest", record: recoveryRecord(t, func(m map[string]any) { m["recovery_index_digest"] = otherIndex }), selection: selectingR,
				want: fmt.Sprintf("names recovery_index_digest %q, which is not R's: the selection record %s selects index digest %q", otherIndex, selectingR, rIndex)},
			{name: "a record of another head", record: recoveryRecord(t, func(m map[string]any) { m["head_commit"] = otherMain }), selection: selectingR,
				want: fmt.Sprintf("names head_commit %q, and the shards and the union are at head %q", otherMain, head)},
			{name: "no record", selection: selectingR, want: "no recovery exercise record: IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD names none"},
			{name: "no selection record", record: ofR, want: "no selection record of R: IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD names none"},
			{name: "a selection record that names no R", record: recoveryRecord(t, func(m map[string]any) { m["recovery_image"] = "registry.example.test/envoy" }), selection: recoverySelection(t, "", nil),
				want: `names no recovery image R: its selected.amd64_platform_digest "" is not sha256:<64 hex>`},
			{name: "a rehearsal record", record: recoveryRecord(t, func(m map[string]any) { m["recovery_role"] = idRefRecoveryRoleRehearsal }), selection: selectingR,
				want: `names recovery_role "rehearsal", not "recovery": a rehearsal labels its target rehearsal, never R`},
			{name: "a negative control record", record: recoveryRecord(t, func(m map[string]any) { m["fill_pass"] = idRefRecoveryFillControl }), selection: selectingR,
				want: `names fill_pass "negative-control", not one a proof runs (natural, forced, forced-retention): the negative control never passes`},
			{name: "a record of another kind", record: ofR, selection: selectingCandidate,
				want: fmt.Sprintf(`names recovery_kind "signed", and the selection record %s selects R of kind "unsigned-candidate"`, selectingCandidate)},
			{name: "a record that names no kind", record: recoveryRecord(t, func(m map[string]any) { delete(m, "recovery_kind") }), selection: selectingR,
				want: fmt.Sprintf(`names recovery_kind "", and the selection record %s selects R of kind "signed"`, selectingR)},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, problems, _, _ := identifierShardUnionCheck([]string{root}, head, c.record, c.selection)
				if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, c.want) }) {
					t.Errorf("no problem names %q; problems: %v", c.want, problems)
				}
			})
		}
	})

	t.Run("evidence scan", func(t *testing.T) {
		root := t.TempDir()
		write := func(rel, content string) {
			path := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		shard := func(name string, token identifierSideTokenPair) identifierShardRecordFile {
			write(filepath.Join(name, identifierShardRecordName), "{}\n")
			write(filepath.Join(name, "go-test.log"), "--- PASS: TestIdentifierRefusalsLive (1.00s)\n")
			write(filepath.Join(name, "private-answers", "private-answers-0000000000000000-b-to-h-1.json"), `{"body":"`+token.Left+`\r`+token.Right+`"}`)
			writeIdentifierProtectedTokens(t, filepath.Join(root, name), []identifierSideTokenPair{token})
			return identifierShardRecordFile{path: filepath.Join(root, name, identifierShardRecordName), record: identifierShardRecord{Shard: name}}
		}
		shards := []identifierShardRecordFile{
			shard("r01-post", identifierSideTokenPair{FieldID: "labels[]", Left: "UNIONEVIDA", Right: "UNIONEVIDB"}),
			shard("r02-get", identifierSideTokenPair{FieldID: "session", Left: "UNIONOTHERA", Right: "UNIONOTHERB"}),
		}
		if _, problems := identifierShardEvidenceLeaks(shards); len(problems) != 0 {
			t.Fatalf("shards whose protected tokens sit in private files alone fail the evidence scan: %v", problems)
		}
		write(filepath.Join("r02-get", "go-test.log"), "    case.go:1: POST /api/v1/issues/UNIONEVIDA%0DUNIONEVIDB\n")
		_, problems := identifierShardEvidenceLeaks(shards)
		if !slices.ContainsFunc(problems, func(p string) bool {
			return strings.Contains(p, "shard r02-get's public evidence leaked a protected identifier") && strings.Contains(p, "field=labels[]")
		}) {
			t.Errorf("r02-get's public log holding r01-post's protected token passed the evidence scan; problems: %v", problems)
		}
		if err := os.Remove(filepath.Join(root, "r01-post", identifierProtectedTokensName)); err != nil {
			t.Fatal(err)
		}
		_, problems = identifierShardEvidenceLeaks(shards)
		if !slices.ContainsFunc(problems, func(p string) bool {
			return strings.Contains(p, "shard r01-post") && strings.Contains(p, "keeps no readable "+identifierProtectedTokensName)
		}) {
			t.Errorf("a shard keeping no token file passed the evidence scan; problems: %v", problems)
		}
	})

	t.Run("difference inventories", func(t *testing.T) {
		const explainedCase = "TestIdentifierRefusalsLive/refusal-build/r01-post-api-v1-things-title/lf"
		// inventory is one shard's difference inventory as its run writes it, beside its record unless
		// keep is false. before changes its JSONL files before the summary takes their digests, after
		// once it has; recordedSummary, where set, is the summary the record names by digest in place
		// of the one written.
		type inventory struct {
			keep            bool
			run             map[string]string
			differences     []identifierDifferenceRecord
			comparisons     []identifierComparisonRecord
			cases           []identifierInventoryCaseRecord
			before, after   func(files map[string][]byte)
			recordedSummary string
		}
		// write writes inv into dir and answers the digest of the summary.json it wrote.
		write := func(t *testing.T, dir string, inv inventory) string {
			files := map[string][]byte{idRefInventoryDifferencesFile: nil, idRefInventoryComparisonsFile: nil, idRefInventoryCasesFile: nil}
			add := func(name string, v any) {
				line, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				files[name] = append(append(files[name], line...), '\n')
			}
			for _, d := range inv.differences {
				add(idRefInventoryDifferencesFile, d)
			}
			for _, c := range inv.comparisons {
				add(idRefInventoryComparisonsFile, c)
			}
			for _, c := range inv.cases {
				add(idRefInventoryCasesFile, c)
			}
			if inv.before != nil {
				inv.before(files)
			}
			sum := identifierInventorySummary{Record: "summary", CompatList: wToBCompatibilityListVersion, Run: inv.run, Files: map[string]string{}}
			for name, data := range files {
				sum.Files[name] = sha256HexString(string(data))
			}
			raw, err := json.Marshal(sum)
			if err != nil {
				t.Fatal(err)
			}
			if inv.after != nil {
				inv.after(files)
			}
			files[idRefInventorySummaryFile] = raw
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			return sha256HexString(string(raw))
		}
		// passingReasons are the not-compared reasons whose cases pass outside collect mode too.
		passingReasons := []string{idRefInventoryNoWToBReason, idRefInventoryNoAreaReason, "unreachable-entry", "no-b-in-mode", "ran-only-in-warning-build", "w-route-absent", "shadowed-by-entry", "unreachable-for-credential"}
		// census writes under root a collect census's records, each with an empty protected-token
		// file, and each shard's inventory in its own directory: a W-to-B comparison two WB-1 bindings
		// explained, a W-to-H comparison a WB-12a pattern explained, a comparator control, a B-to-H
		// notification record and a case of each of passingReasons, then edit's changes.
		census := func(t *testing.T, root string, edit func(r *identifierShardRecord, inv *inventory)) []identifierShardRecordFile {
			var out []identifierShardRecordFile
			for _, f := range records(nil) {
				r := f.record
				r.Manifest["difference_inventory"] = "/work/evidence/" + identifierShardInventoryDir
				inv := inventory{
					keep: true,
					run:  map[string]string{"mode": r.Mode, "head_commit": r.Manifest["roles.H_or_P.commit"], "base_commit": r.TestedMain, "warning_commit": r.WarningCommit, "non_proof_dev_selector": ""},
					comparisons: []identifierComparisonRecord{
						{Record: "comparison", CaseID: explainedCase, Mode: compareWToB, Comparison: 1, Comparator: "answers", Bindings: []identifierInventoryBinding{
							{Kind: "compat", Source: "WB-1", Path: "$.write_recipients"}, {Kind: "compat", Source: "WB-1:stored", Path: "write_recipients"}, {Kind: "id", Source: "things.id", Path: "$.id"},
						}},
						{Record: "comparison", CaseID: explainedCase, Mode: compareWToH, Comparison: 1, Comparator: "answers", Bindings: []identifierInventoryBinding{
							{Kind: "compat-pattern", Source: "WB-12a kept-role", Path: "$.write_recipients"},
						}},
						{Record: "comparison", CaseID: explainedCase, Mode: compareWToB, Comparison: 1, Control: true, Comparator: "r4-observations", Bindings: []identifierInventoryBinding{{Kind: "compat", Source: "WB-2", Path: "$"}}},
						{Record: "comparison", CaseID: explainedCase, Mode: compareBToH, Comparison: 1, Comparator: "answers"},
					},
					differences: []identifierDifferenceRecord{{
						Record: "difference", Mode: compareBToH, CaseID: explainedCase, Comparison: 1, Comparator: "answers", Area: "effect", Kind: "effect-call",
						Location: "effect:nats-calls-left[1]", LocationGroup: "effect:nats-calls-left[*]", Detail: "call pairs with no call of the other side",
						Left: identifierInventorySide{Role: "B", Observed: true, Present: true, Type: "object", Class: idRefInventoryClassStructure}, Right: identifierInventorySide{Role: "H", Observed: true},
					}},
					cases: []identifierInventoryCaseRecord{{
						Record: "case", CaseID: explainedCase, Status: "compared", Comparisons: 1, ComparedAreas: []string{"body", "headers", "status"},
						Modes: map[identifierComparisonMode]*identifierInventoryModeRecord{compareWToH: {Comparisons: 1}, compareBToH: {Comparisons: 1, Differences: 1}},
					}},
				}
				for _, reason := range passingReasons {
					inv.cases = append(inv.cases, identifierInventoryCaseRecord{Record: "case", CaseID: "TestIdentifierRefusalsLive/refusal-build/" + reason, Status: "not-compared", Reason: reason})
				}
				if edit != nil {
					edit(&r, &inv)
				}
				dir := filepath.Join(root, r.Shard)
				if inv.keep {
					r.DifferenceInventorySummarySHA256 = write(t, filepath.Join(dir, identifierShardInventoryDir), inv)
					if inv.recordedSummary != "" {
						r.DifferenceInventorySummarySHA256 = sha256HexString(inv.recordedSummary)
					}
				}
				data, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, identifierShardRecordName), append(data, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, identifierProtectedTokensName), []byte("[]\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				out = append(out, identifierShardRecordFile{path: filepath.Join(dir, identifierShardRecordName), record: r})
			}
			return out
		}
		status := func(caseID string) identifierDifferenceRecord {
			side := func(role, literal string) identifierInventorySide {
				return identifierInventorySide{Role: role, Observed: true, Present: true, Type: "number", Class: idRefInventoryClassLiteral, Literal: json.RawMessage(literal)}
			}
			return identifierDifferenceRecord{
				Record: "difference", Mode: compareWToB, CompatList: wToBCompatibilityListVersion, CaseID: caseID, Comparison: 1, Comparator: "answers",
				Area: "status", Kind: "status", Location: "status", LocationGroup: "status", Detail: "status mismatch", Left: side("W", "201"), Right: side("B", "200"),
			}
		}
		wToHCase := func(caseID string, differences int) identifierInventoryCaseRecord {
			return identifierInventoryCaseRecord{Record: "case", CaseID: caseID, Status: "compared", Comparisons: 1,
				Modes: map[identifierComparisonMode]*identifierInventoryModeRecord{compareWToH: {Comparisons: 1, Differences: differences}}}
		}
		const (
			putCase   = "TestIdentifierRefusalsLive/refusal-build/r02-put-api-v1-asks-id-owner/crlf"
			rowCase   = "TestIdentifierRefusalsLive/refusal-build/r03-post-api-v1-things-name/crlf"
			headCase  = "TestIdentifierRefusalsLive/refusal-build/r02-head-api-v1-things-q-session/ordinary"
			readsCase = "TestIdentifierRefusalsLive/reads/r02-get-api-v1-inbox-q-session-person-token/lf/clean"
			formCase  = "TestIdentifierRefusalsLive/refusal-build/r02-delete-api-v2-things-key/lf"
		)
		n := len(identifierShards)
		named := func(problems []string, want ...string) bool {
			return slices.ContainsFunc(problems, func(p string) bool {
				return !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(p, w) })
			})
		}
		lines := func(problems []string, prefix string) []string {
			return slices.DeleteFunc(slices.Clone(problems), func(p string) bool { return !strings.HasPrefix(p, prefix) })
		}

		coverage, report, problems := identifierShardInventories(census(t, t.TempDir(), nil))
		if len(problems) != 0 {
			t.Fatalf("a census whose inventories hold rule-explained differences and cases not compared for reasons that pass outside collect mode fails the union: %v", problems)
		}
		for _, want := range []string{
			fmt.Sprintf("difference inventories of %d shards: %d W-to-B comparisons with 0 unexplained difference records, %d W-to-H comparisons with 0 unexplained differences;", n, n, n),
			fmt.Sprintf(": WB-1=%d/0 WB-2=0/0 ", n),
			fmt.Sprintf(" WB-12a=0/%d ", n),
			"with a compat binding of no list entry: 0/0",
		} {
			if !strings.Contains(coverage, want) {
				t.Errorf("the coverage line holds no %q: %s", want, coverage)
			}
		}
		if len(report) != n {
			t.Errorf("the gate reports %d shards' inventories, want %d: %v", len(report), n, report)
		}
		if coverage, report, problems := identifierShardInventories(records(nil)); coverage != "" || len(report) != 0 || len(problems) != 0 {
			t.Errorf("a census with no inventory changes the union: coverage %q, report %v, problems %v", coverage, report, problems)
		}

		t.Run("the union over a whole collect census", func(t *testing.T) {
			root := t.TempDir()
			census(t, root, nil)
			_, problems, _, verdict := identifierShardUnionCheck([]string{root}, head, recoveryRecord(t, nil), recoverySelection(t, rPlatform, nil))
			if len(problems) != 0 {
				t.Fatalf("the union over a whole collect census fails: %v", problems)
			}
			want := fmt.Sprintf("every one of %d shards passed at head %s, each unit inventory/every-entry-ran requires ran in exactly one of them, no shard's public evidence holds a protected token, and the recovery exercise record names the recovery image R the selection record selects and that head; no shard recorded a W-to-B or W-to-H difference no list rule explains, or a case not compared for a reason that fails it outside collect mode; difference inventories of %d shards: %d W-to-B comparisons with 0 unexplained difference records, %d W-to-H comparisons with 0 unexplained differences; W-to-B/W-to-H comparisons whose bindings name each list entry: WB-1=%d/0 WB-2=0/0 ", n, head, n, n, n, n)
			if !strings.HasPrefix(verdict, want) || !strings.Contains(verdict, fmt.Sprintf(" WB-12a=0/%d ", n)) {
				t.Errorf("the union's verdict line does not end with the inventories' coverage, want it to start %q and hold WB-12a=0/%d: %s", want, n, verdict)
			}
		})

		t.Run("every W-to-B group", func(t *testing.T) {
			variants := map[string]func(d *identifierDifferenceRecord){
				"comparator":     func(d *identifierDifferenceRecord) { d.Comparator = "r4-observations" },
				"area":           func(d *identifierDifferenceRecord) { d.Area = "header" },
				"kind":           func(d *identifierDifferenceRecord) { d.Kind = "status-class" },
				"location group": func(d *identifierDifferenceRecord) { d.LocationGroup = "paired-get:status" },
				"detail":         func(d *identifierDifferenceRecord) { d.Detail = "status class mismatch" },
				"left role":      func(d *identifierDifferenceRecord) { d.Left.Role = "P" },
				"left observed":  func(d *identifierDifferenceRecord) { d.Left.Observed = false },
				"left present":   func(d *identifierDifferenceRecord) { d.Left.Present = false },
				"left type":      func(d *identifierDifferenceRecord) { d.Left.Type = "string" },
				"left class":     func(d *identifierDifferenceRecord) { d.Left.Class = idRefInventoryClassText },
				"right role":     func(d *identifierDifferenceRecord) { d.Right.Role = "H" },
				"right observed": func(d *identifierDifferenceRecord) { d.Right.Observed = false },
				"right present":  func(d *identifierDifferenceRecord) { d.Right.Present = false },
				"right type":     func(d *identifierDifferenceRecord) { d.Right.Type = "string" },
				"right class":    func(d *identifierDifferenceRecord) { d.Right.Class = idRefInventoryClassText },
			}
			_, _, problems := identifierShardInventories(census(t, t.TempDir(), func(r *identifierShardRecord, inv *inventory) {
				if r.Shard != "r02-put-1" {
					return
				}
				inv.differences = append(inv.differences, status(putCase))
				for name, vary := range variants {
					d := status(putCase + "/" + name)
					vary(&d)
					inv.differences = append(inv.differences, d)
				}
			}))
			if got := lines(problems, "unexplained W-to-B difference group: "); len(got) != len(variants)+1 {
				t.Errorf("%d records, each differing from the first in one key field, make %d group lines, want %d: %v", len(variants)+1, len(got), len(variants)+1, got)
			}
			for _, name := range append(slices.Sorted(maps.Keys(variants)), "") {
				caseID := strings.TrimSuffix(putCase+"/"+name, "/")
				if !named(problems, "unexplained W-to-B difference group: 1 records in 1 cases, ", "; first case "+caseID+" (shard r02-put-1);") {
					t.Errorf("no group line of its own names the record that differs in %q; problems: %v", cmp.Or(name, "nothing"), problems)
				}
			}
			if !named(problems, "B=literal/number,unobserved,present; first case "+putCase+"/right observed ") {
				t.Errorf("the group whose right side is unobserved does not say so; problems: %v", problems)
			}
		})

		t.Run("every W-to-H family", func(t *testing.T) {
			_, _, problems := identifierShardInventories(census(t, t.TempDir(), func(r *identifierShardRecord, inv *inventory) {
				switch r.Shard {
				case "r02-head":
					inv.cases = append(inv.cases, wToHCase(headCase, 2))
				case "r02-put-1":
					inv.cases = append(inv.cases, wToHCase(putCase, 1))
				case "reads-get":
					inv.cases = append(inv.cases, wToHCase(readsCase, 3))
				}
			}))
			if got := lines(problems, "unexplained W-to-H differences of family "); len(got) != 2 {
				t.Errorf("W-to-H differences of two families make %d family lines, want 2: %v", len(got), got)
			}
			for _, want := range [][]string{
				{"unexplained W-to-H differences of family refusal-build: 3 in 2 cases (the inventory counts them by case and records none by area or location); first case " + headCase + " (shard r02-head); no rule of " + wToBCompatibilityListVersion + " explains them"},
				{"unexplained W-to-H differences of family reads: 3 in 1 cases", "first case " + readsCase + " (shard reads-get)"},
			} {
				if !named(problems, want...) {
					t.Errorf("no problem names %q; problems: %v", want, problems)
				}
			}
		})

		type fault struct {
			name string
			edit func(r *identifierShardRecord, inv *inventory)
			want []string
		}
		in := func(shard string, edit func(r *identifierShardRecord, inv *inventory)) func(r *identifierShardRecord, inv *inventory) {
			return func(r *identifierShardRecord, inv *inventory) {
				if r.Shard == shard {
					edit(r, inv)
				}
			}
		}
		faults := []fault{
			{name: "one unexplained W-to-B record", edit: in("r02-put-1", func(_ *identifierShardRecord, inv *inventory) {
				inv.differences = append(inv.differences, status(putCase))
			}), want: []string{`unexplained W-to-B difference group: 1 records in 1 cases, area=status location_group=status kind=status detail="status mismatch" comparator=answers W=literal/number,observed,present B=literal/number,observed,present; first case ` + putCase + ` (shard r02-put-1); no rule of ` + wToBCompatibilityListVersion + ` explains it`}},
			{name: "one group in two shards", edit: func(r *identifierShardRecord, inv *inventory) {
				switch r.Shard {
				case "r03-on-1":
					inv.differences = append(inv.differences, status(rowCase))
				case "r02-put-1":
					inv.differences = append(inv.differences, status(putCase))
				}
			}, want: []string{"unexplained W-to-B difference group: 2 records in 2 cases, area=status location_group=status", "first case " + putCase + " (shard r02-put-1)"}},
			{name: "a shard that kept no inventory", edit: in("keyed", func(_ *identifierShardRecord, inv *inventory) { inv.keep = false }),
				want: []string{"shard keyed keeps no whole difference inventory in ", idRefInventorySummaryFile, "a shard whose inventory the union cannot read could hide a difference"}},
			{name: "a shard run without the inventory", edit: in("r02-get", func(r *identifierShardRecord, inv *inventory) {
				r.Manifest["difference_inventory"] = "null"
				inv.keep = false
			}), want: []string{"shard r02-get (", "ran without the difference inventory, and shards r01-post-1, "}},
			{name: "another run's inventory at the same commits", edit: in("r02-post-2", func(_ *identifierShardRecord, inv *inventory) {
				inv.recordedSummary = `{"record":"summary","w_to_b_comparisons":2}` + "\n"
			}), want: []string{"shard r02-post-2's record names difference inventory summary sha256 " + strconv.Quote(sha256HexString(`{"record":"summary","w_to_b_comparisons":2}`+"\n")) + ", and " + idRefInventorySummaryFile + " in ", "it is another run's inventory"}},
		}
		for _, c := range []struct{ field, value, had string }{
			{"mode", idRefModeWarningOnly, idRefModeComplete},
			{"head_commit", "7777777777777777777777777777777777777777", fmt.Sprintf("c0ffee%034d", slices.Index(identifierShards, "r4-native-1"))},
			{"base_commit", otherMain, testedMain},
			{"warning_commit", "9999999999999999999999999999999999999999", "3333333333333333333333333333333333333333"},
		} {
			faults = append(faults, fault{name: "an inventory of another " + c.field, edit: in("r4-native-1", func(_ *identifierShardRecord, inv *inventory) {
				inv.run[c.field] = c.value
			}), want: []string{"shard r4-native-1's difference inventory in ", fmt.Sprintf("was recorded for %s %q, and the shard's run had %q", c.field, c.value, c.had)}})
		}
		for _, file := range []string{idRefInventoryDifferencesFile, idRefInventoryComparisonsFile, idRefInventoryCasesFile} {
			for _, change := range []struct {
				name   string
				change func(data []byte) []byte
			}{
				{"grew", func(data []byte) []byte { return append(data, `{"record":"difference","mode":"w-to-b"}`+"\n"...) }},
				{"was cut", func(data []byte) []byte {
					return data[:bytes.LastIndexByte(data[:len(data)-1], '\n')+1]
				}},
				{"changed", func(data []byte) []byte {
					return bytes.Replace(data, []byte("TestIdentifierRefusalsLive"), []byte("TestIdentifierRefusalsLivf"), 1)
				}},
			} {
				faults = append(faults, fault{name: file + " " + change.name + " after its summary", edit: in("after-w", func(_ *identifierShardRecord, inv *inventory) {
					inv.after = func(files map[string][]byte) { files[file] = change.change(files[file]) }
				}), want: []string{"shard after-w keeps no whole difference inventory in ", file + " has sha256 "}})
			}
			faults = append(faults, fault{name: "an undecodable record of " + file, edit: in("main-control", func(_ *identifierShardRecord, inv *inventory) {
				inv.before = func(files map[string][]byte) { files[file] = append(files[file], `{"record":`+"\n"...) }
			}), want: []string{"shard main-control keeps no whole difference inventory in ", file + " record "}})
		}
		faults = append(faults, fault{name: "no " + idRefInventoryDifferencesFile, edit: in("mixed-build-2", func(_ *identifierShardRecord, inv *inventory) {
			inv.after = func(files map[string][]byte) { delete(files, idRefInventoryDifferencesFile) }
		}), want: []string{"shard mixed-build-2 keeps no whole difference inventory in ", identifierShardInventoryDir + "/" + idRefInventoryDifferencesFile + ": no such file"}})
		for _, reason := range slices.Sorted(maps.Keys(identifierCollectFailingReasons)) {
			faults = append(faults, fault{name: "a case not compared for " + reason, edit: in("r02-delete-patch-3", func(_ *identifierShardRecord, inv *inventory) {
				inv.cases = append(inv.cases, identifierInventoryCaseRecord{Record: "case", CaseID: formCase, Status: "not-compared", Reason: reason, Detail: "the census's own detail"})
			}), want: []string{fmt.Sprintf("case %s (family refusal-build, shard r02-delete-patch-3) was recorded not compared for %s (the census's own detail), and outside collect mode %s", formCase, reason, identifierCollectFailingReasons[reason])}})
		}
		for _, c := range faults {
			t.Run(c.name, func(t *testing.T) {
				_, _, problems := identifierShardInventories(census(t, t.TempDir(), c.edit))
				if !named(problems, c.want...) {
					t.Errorf("no problem names %q; problems: %v", c.want, problems)
				}
			})
		}
	})
}
