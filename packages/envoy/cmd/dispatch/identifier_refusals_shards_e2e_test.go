//go:build e2e

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// One process cannot run every case of TestIdentifierRefusalsLive inside a build Job's limit, so
// the proof runs it as fixed, disjoint shards, each in a Job of its own at the same head and
// inputs, and TestIdentifierRefusalsShardUnion checks the shards' records together. A shard is
// not a development selector: it runs every unit the rules below give it, and the union fails
// unless every required unit ran in exactly one shard.

const (
	idRefUnionDirsEnv = "IDENTIFIER_REFUSALS_E2E_UNION_DIRS"
	idRefUnionHeadEnv = "IDENTIFIER_REFUSALS_E2E_UNION_HEAD"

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
	{shard: "main-control", families: []string{identifierMainControlFamily, "after-w-outages"}, r4Groups: []string{"historical"}},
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

// identifierShardUnion is the union check: exactly one passed record per shard and no other; one
// head, tested main (the one the proof pinned), warning commit, inventory, required-unit list,
// recovery image R and value of every manifest field but each Job's own stamps; no static finding
// of inventory/every-entry-ran; and every unit that rule requires run in exactly one shard. Each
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
		for _, p := range []string{"recovery.image", "recovery.index_digest"} {
			if v := r.Manifest[p]; v == "" || v == "null" {
				problems = append(problems, fmt.Sprintf("shard %s (%s) names no %s: every shard records the recovery image R of its proof", r.Shard, f.path, p))
			}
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

// TestIdentifierRefusalsShardUnion runs no stack: the wrapper's IDENTIFIER_REFUSALS_UNION mode
// gives it the directories that hold every shard's record and the commit it runs at. It also scans
// every shard's public evidence for every shard's protected tokens (identifierShardEvidenceLeaks),
// which only the union can do: a shard's go-test.log and record are whole only after its run.
func TestIdentifierRefusalsShardUnion(t *testing.T) {
	dirs := filepath.SplitList(os.Getenv(idRefUnionDirsEnv))
	head := strings.TrimSpace(os.Getenv(idRefUnionHeadEnv))
	if len(dirs) == 0 {
		t.Fatalf("%s names no directory of shard records: run the union as IDENTIFIER_REFUSALS_UNION=<dir> bash scripts/e2e/dispatch-identifier-refusals.sh", idRefUnionDirsEnv)
	}
	if !idRefFullCommitRe.MatchString(head) {
		t.Fatalf("%s=%q must be the full commit the union runs at", idRefUnionHeadEnv, head)
	}
	records, problems := loadIdentifierShardRecords(dirs)
	report, unionProblems := identifierShardUnion(records, head)
	evidenceReport, evidenceProblems := identifierShardEvidenceLeaks(records)
	for _, line := range append(report, evidenceReport...) {
		t.Log(line)
	}
	problems = append(append(problems, unionProblems...), evidenceProblems...)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) == 0 {
		t.Logf("every one of %d shards passed at head %s, each unit inventory/every-entry-ran requires ran in exactly one of them, and no shard's public evidence holds a protected token", len(records), head)
	}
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
// with one fault each. It drives the union's evidence scan over shard directories it writes: one
// shard's public log holding a token only another shard protected, and a shard that keeps no
// token file. It runs no stack.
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
					"recovery.image": "registry.example.test/dispatch@sha256:" + strings.Repeat("a", 64), "recovery.index_digest": "sha256:" + strings.Repeat("b", 64),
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
		`same in every shard: manifest.recovery.index_digest = "sha256:` + strings.Repeat("b", 64) + `"`,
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
		{name: "another R image", mutate: manifestField("r02-head", "recovery.image", "registry.example.test/dispatch@sha256:"+strings.Repeat("c", 64)), want: "the shards disagree on manifest.recovery.image"},
		{name: "another R index digest", mutate: manifestField("r02-head", "recovery.index_digest", "sha256:"+strings.Repeat("c", 64)), want: "the shards disagree on manifest.recovery.index_digest"},
		{name: "no R", mutate: manifestField("r02-head", "recovery.index_digest", "null"), want: "shard r02-head (r02-head/" + identifierShardRecordName + ") names no recovery.index_digest"},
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
}
