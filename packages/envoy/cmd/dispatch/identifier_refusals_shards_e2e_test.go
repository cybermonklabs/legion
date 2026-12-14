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

	identifierUnitEntry  = "entry"
	identifierUnitFamily = "family"
	identifierUnitR4     = "r4"

	identifierPhaseWarning       = "warning-build"
	identifierPhaseNotApplicable = "warning-build/not-applicable"
	identifierPhaseRefusal       = "refusal-build"

	// identifierR4Family runs its cases one by one, so its cases are units of their own.
	identifierR4Family = "r4"
)

// identifierShardUnit is one unit of work a shard runs: one form of an inventory entry in one
// phase, one registered family other than r4, or one R4 case.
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
	switch u.Kind {
	case identifierUnitEntry:
		s := u.Phase + "/" + u.Name + "/" + u.Form
		if r, ok := routes[u.Name]; ok {
			s += fmt.Sprintf(" (%s %s field=%s branch=%s)", r.Method, r.Pattern, r.Field, r.Branch)
		}
		return s
	case identifierUnitFamily:
		return "family " + u.Name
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

// identifierShardRule gives a shard every entry whose ID entries matches, every family it names
// and every R4 case whose group (the first segment of its name) it names. The logs family scans
// the stderr of the keyed, structured-member and stored-identifier families for their protected
// values, so those four share a shard (TestIdentifierRefusalsShardAssignment holds it).
type identifierShardRule struct {
	shard    string
	entries  *regexp.Regexp
	families []string
	r4Groups []string
}

var identifierShardRules = []identifierShardRule{
	{shard: "r01-post", entries: regexp.MustCompile(`^r01-post-`), r4Groups: []string{"github"}},
	{shard: "r01-other", entries: regexp.MustCompile(`^r01-(delete|patch|put)-`), r4Groups: []string{"outputs", "client-target", "client-refusal-log"}},
	{shard: "r02-head", entries: regexp.MustCompile(`^r02-head-`), r4Groups: []string{"architecture-title", "architecture-failure", "broadcast-title", "delivery-title", "roster", "ci-refusal"}},
	{shard: "r02-get", entries: regexp.MustCompile(`^r02-get-`), families: []string{"reads", "client", "upload-clients", "reply-controls", "delivery-acceptance-controls", "own-session-subscriber-controls"}},
	{shard: "r02-post", entries: regexp.MustCompile(`^r02-post-`)},
	{shard: "r02-put", entries: regexp.MustCompile(`^r02-put-`), r4Groups: []string{"copies", "last-error", "cause"}},
	{shard: "r02-delete-patch", entries: regexp.MustCompile(`^r02-(delete|patch)-`)},
	{shard: "r03-on", entries: regexp.MustCompile(`^r(0[3-9]|[1-9][0-9])-`), families: []string{"mixed-build", "keyed", "keyed/legacy-refusal-replay", "legacy", "whole-set", "structured-member", "stored-identifier", "free-text", "logs"}},
	{shard: "r4-native", r4Groups: []string{"native", "target-read", "scalars", "listener-reason", "refusal", "claim-title"}},
	{shard: "main-control", families: []string{"main-control"}, r4Groups: []string{"historical"}},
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
	case identifierUnitR4:
		group, _, _ := strings.Cut(u.Name, "/")
		return slices.Contains(r.r4Groups, group)
	}
	return false
}

// identifierShardOf is the one shard that runs u: the first rule that matches it, or the catch-all,
// so a new entry, family or case always lands in a shard. An entry's phases are not looked at, so
// every phase of an entry shares a shard: refusal-build compares each form with the answer
// warning-build recorded in the same process.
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

func (in *identifierRefusalsInputs) holdsFamily(name string) bool {
	if name != identifierR4Family {
		return in.holds(identifierShardUnit{Kind: identifierUnitFamily, Name: name})
	}
	return slices.ContainsFunc(r4RegisteredCases(), func(c r4Case) bool {
		return in.holds(identifierShardUnit{Kind: identifierUnitR4, Name: c.Name})
	})
}

// identifierShardRecord is what one run of TestIdentifierRefusalsLive ran, and with what. Inputs
// holds the manifest's values that the run's inputs fix, which every shard of one proof shares.
// Builds holds the digests of what the Job built itself, which differ between Jobs: each builds in
// a work directory of its own, and stamps H with the merge commit its own checkout made.
type identifierShardRecord struct {
	Schema         string                          `json:"schema"`
	Shard          string                          `json:"shard"`
	Mode           string                          `json:"mode"`
	HeadCommit     string                          `json:"head_commit"`
	TestedMain     string                          `json:"tested_main"`
	WarningCommit  string                          `json:"warning_commit"`
	Inputs         map[string]string               `json:"inputs"`
	Builds         map[string]string               `json:"builds"`
	ManifestSHA256 string                          `json:"manifest_sha256"`
	StaticFailures []string                        `json:"static_failures"`
	Routes         map[string]identifierShardRoute `json:"routes"`
	Required       []identifierShardUnit           `json:"required"`
	Ran            []identifierShardUnit           `json:"ran"`
	TestPassed     bool                            `json:"test_passed"`
	// WrapperVerdict is "pass" only where the wrapper's own checks of the run passed: the wrapper
	// writes it after the test, and a record without it is a failed shard.
	WrapperVerdict string `json:"wrapper_verdict,omitempty"`
}

var identifierShardComparedInputs = []string{
	"checkout_tree",
	"w_to_b_compatibility_list",
	"apihost_harness_bytes_sha256",
	"roles.W.commit",
	"roles.W.archive_source",
	"roles.W.cli_sha256",
	"roles.W.apihost_harness.source_sha256",
	"roles.B.commit",
	"roles.B.archive_source",
	"roles.B.cli_sha256",
	"roles.B.apihost_harness.source_sha256",
	"roles.H_or_P.cli_sha256",
	"roles.H_or_P.apihost_harness.source_sha256",
	"seeding_builds.pre_first_stage_dispatch.commit",
	"seeding_builds.pre_first_stage_dispatch.archive_source",
	"seeding_builds.pre_first_stage_dispatch.source_sha256",
	"seeding_builds.warning_apihost_seeder.commit",
	"seeding_builds.warning_apihost_seeder.archive_source",
	"seeding_builds.warning_apihost_seeder.source_sha256",
	"seeding_builds.historical_base_dispatch.commit",
	"seeding_builds.historical_base_dispatch.archive_source",
	"seeding_builds.historical_base_dispatch.source_sha256",
	"seeding_builds.historical_base_dispatch.native_listener.source_sha256",
	"seeding_builds.historical_base_dispatch.cli.sha256",
	"seeding_builds.historical_warning_dispatch.commit",
	"seeding_builds.historical_warning_dispatch.archive_source",
	"seeding_builds.historical_warning_dispatch.source_sha256",
	"seeding_builds.historical_warning_dispatch.native_listener.source_sha256",
	"seeding_builds.historical_warning_dispatch.cli.sha256",
}

var identifierShardRecordedBuilds = []string{
	"checkout_head",
	"issuer_sha256",
	"roles.W.dispatch_sha256",
	"roles.W.listener_sha256",
	"roles.W.apihost_harness.executable_sha256",
	"roles.B.dispatch_sha256",
	"roles.B.listener_sha256",
	"roles.B.apihost_harness.executable_sha256",
	"roles.H_or_P.commit",
	"roles.H_or_P.archive_source",
	"roles.H_or_P.dispatch_sha256",
	"roles.H_or_P.listener_sha256",
	"roles.H_or_P.apihost_harness.executable_sha256",
	"seeding_builds.pre_first_stage_dispatch.executable_sha256",
	"seeding_builds.warning_apihost_seeder.executable_sha256",
	"seeding_builds.historical_base_dispatch.executable_sha256",
	"seeding_builds.historical_base_dispatch.native_listener.executable_sha256",
	"seeding_builds.historical_warning_dispatch.executable_sha256",
	"seeding_builds.historical_warning_dispatch.native_listener.executable_sha256",
}

// identifierManifestValue reads one dotted path of the wrapper's manifest.json, "" where the path
// is absent or null.
func identifierManifestValue(doc map[string]any, path string) string {
	var v any = doc
	for key := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[key]
	}
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// writeIdentifierShardRecord writes the run's record into its evidence directory. It is a cleanup
// of TestIdentifierRefusalsLive registered before every cleanup that can fail, so it runs after
// them and the record holds the test's whole verdict.
func writeIdentifierShardRecord(t *testing.T, in identifierRefusalsInputs, rule *identifierEntryRule, coverage *identifierCoverageTracker) {
	warningCommit := in.Warning.DispatchCommit
	if warningCommit == "" {
		warningCommit = in.WarningSeedAPIHost.Commit
	}
	rec := identifierShardRecord{
		Schema:        identifierShardRecordSchema,
		Shard:         in.Shard,
		Mode:          in.Mode,
		TestedMain:    in.Base.DispatchCommit,
		WarningCommit: warningCommit,
		Inputs:        map[string]string{},
		Builds:        map[string]string{},
		Routes:        map[string]identifierShardRoute{},
		Ran:           coverage.units(),
		TestPassed:    !t.Failed(),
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
		rec.HeadCommit = identifierManifestValue(doc, "head_commit")
		for _, p := range identifierShardComparedInputs {
			rec.Inputs[p] = identifierManifestValue(doc, p)
		}
		for _, p := range identifierShardRecordedBuilds {
			rec.Builds[p] = identifierManifestValue(doc, p)
		}
	}
	if rule != nil {
		rec.StaticFailures = rule.staticFailures()
		rec.Required = rule.required
		rec.Routes = rule.routes
	}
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

// identifierShardUnion is the union check: exactly one passed record per shard and no other, all
// at one head, tested main, warning commit and input set, no static finding of
// inventory/every-entry-ran, and every unit that rule requires run in exactly one shard. Each
// problem names its unit by route and field, family or case.
func identifierShardUnion(records []identifierShardRecordFile, head string) []string {
	if len(records) == 0 {
		return []string{"no shard record found"}
	}
	var problems []string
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
		return problems
	}

	identity := func(r identifierShardRecord) map[string]string {
		m := map[string]string{"mode": r.Mode, "head_commit": r.HeadCommit, "tested_main": r.TestedMain, "warning_commit": r.WarningCommit}
		for k, v := range r.Inputs {
			m["inputs."+k] = v
		}
		return m
	}
	fields := map[string]bool{}
	for _, f := range kept {
		for k := range identity(f.record) {
			fields[k] = true
		}
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		shardsByValue := map[string][]string{}
		for _, f := range kept {
			v := identity(f.record)[field]
			shardsByValue[v] = append(shardsByValue[v], f.record.Shard)
		}
		if len(shardsByValue) > 1 {
			var groups []string
			for _, v := range slices.Sorted(maps.Keys(shardsByValue)) {
				groups = append(groups, fmt.Sprintf("%q (%s)", v, strings.Join(shardsByValue[v], ", ")))
			}
			problems = append(problems, fmt.Sprintf("the shards disagree on %s: %s", field, strings.Join(groups, "; ")))
		}
	}
	if got := kept[0].record.HeadCommit; got != head {
		problems = append(problems, fmt.Sprintf("shard %s ran at head %q, and the union runs at %q", kept[0].record.Shard, got, head))
	}

	ref := kept[0].record
	refKeys := identifierShardUnitKeys(ref.Required)
	for _, f := range kept[1:] {
		if !slices.Equal(identifierShardUnitKeys(f.record.Required), refKeys) {
			problems = append(problems, fmt.Sprintf("shard %s requires a different unit set (%d units) from shard %s (%d units)", f.record.Shard, len(f.record.Required), ref.Shard, len(ref.Required)))
		}
	}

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
	return problems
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
// gives it the directories that hold every shard's record and the commit it runs at.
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
	problems = append(problems, identifierShardUnion(records, head)...)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) == 0 {
		t.Logf("every one of %d shards passed at head %s, and each unit inventory/every-entry-ran requires ran in exactly one of them", len(records), head)
	}
}

// TestIdentifierRefusalsShardAssignment holds the shard rules to the registry and inventory this
// build compiles: every rule names registered units and no unit two rules name, every shard holds
// a unit, and the wrapper refuses no shard this file lists. It runs no stack.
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
			t.Errorf("shard %s holds no registered entry, family or R4 case", s)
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
}

// TestIdentifierRefusalsShardUnionNamesEachFault drives identifierShardUnion over records it
// writes itself: a whole passing set, then the set with one fault each. It runs no stack.
func TestIdentifierRefusalsShardUnionNamesEachFault(t *testing.T) {
	const head = "1111111111111111111111111111111111111111"
	inv := identifierInventoryFile{Entries: []identifierInventoryEntry{
		{ID: "r01-post-api-v1-things-title", Method: "POST", Pattern: "/api/v1/things", Field: "title", Ordinary: identifierInventoryOrdinary{Status: 201}},
		{ID: "r02-get-api-v1-things-q-session", Method: "GET", Pattern: "/api/v1/things", Field: "?session", WarningBuild: "absent", Ordinary: identifierInventoryOrdinary{Status: 200}},
		{ID: "r02-put-api-v1-things-key-owner", Method: "PUT", Pattern: "/api/v1/things/{key}", Field: "owner", Ordinary: identifierInventoryOrdinary{Status: 200}},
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
		"keyed":            {Name: "keyed", Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		"main-control":     {Name: "main-control", Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
		identifierR4Family: {Name: identifierR4Family, Modes: []string{idRefModeComplete}, Implemented: true, Run: func(*testing.T, *identifierRefusalsHarness) {}},
	}
	order := []string{"keyed", "main-control", identifierR4Family}
	cases := []r4Case{{Name: "github/workflow/all-failures", PRow: "P07"}, {Name: "native/decoded-interest", PRow: "P02"}}
	rule := identifierEveryEntryRanRule(idRefModeComplete, inv, builders, formSpecs, order, families, cases)
	if failures := rule.staticFailures(); len(failures) != 0 {
		t.Fatalf("the whole registry has static findings: %v", failures)
	}

	records := func(mutate func(map[string]*identifierShardRecord)) []identifierShardRecordFile {
		recs := map[string]*identifierShardRecord{}
		for _, s := range identifierShards {
			recs[s] = &identifierShardRecord{
				Schema: identifierShardRecordSchema, Shard: s, Mode: idRefModeComplete, HeadCommit: head,
				TestedMain: "2222222222222222222222222222222222222222", WarningCommit: "3333333333333333333333333333333333333333",
				Inputs:         map[string]string{"checkout_tree": "4444", "roles.B.cli_sha256": "5555"},
				ManifestSHA256: "6666", StaticFailures: rule.staticFailures(), Routes: rule.routes, Required: rule.required,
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
	if problems := identifierShardUnion(records(nil), head); len(problems) != 0 {
		t.Fatalf("a whole passing set fails the union: %v", problems)
	}

	refusal := identifierShardUnit{Kind: identifierUnitEntry, Phase: identifierPhaseRefusal, Name: "r01-post-api-v1-things-title", Form: "lf"}
	missingBuilder := inv
	missingBuilder.Entries = append(slices.Clone(inv.Entries), identifierInventoryEntry{ID: "r02-patch-api-v1-things-key-label", Method: "PATCH", Pattern: "/api/v1/things/{key}", Field: "labels[]"})
	brokenRule := identifierEveryEntryRanRule(idRefModeComplete, missingBuilder, builders, formSpecs, order, families, cases)
	for _, c := range []struct {
		name   string
		mutate func(map[string]*identifierShardRecord)
		head   string
		want   string
	}{
		{name: "missing shard", mutate: func(r map[string]*identifierShardRecord) { delete(r, "r02-get") }, want: "no record for shard r02-get"},
		{name: "unknown shard", mutate: func(r map[string]*identifierShardRecord) { x := *r["r02-get"]; x.Shard = "r99"; r["r99"] = &x }, want: `shard "r99" is not one of`},
		{name: "not a shard", mutate: func(r map[string]*identifierShardRecord) { x := *r["r02-get"]; x.Shard = ""; r["whole"] = &x }, want: "not a shard"},
		{name: "failed shard", mutate: func(r map[string]*identifierShardRecord) { r["r02-put"].TestPassed = false }, want: "shard r02-put did not pass"},
		{name: "no wrapper verdict", mutate: func(r map[string]*identifierShardRecord) { r["r02-put"].WrapperVerdict = "" }, want: "shard r02-put did not pass"},
		{name: "another head", mutate: func(r map[string]*identifierShardRecord) {
			r["r03-on"].HeadCommit = "7777777777777777777777777777777777777777"
		}, want: "the shards disagree on head_commit"},
		{name: "another tested main", mutate: func(r map[string]*identifierShardRecord) {
			r["r03-on"].TestedMain = "8888888888888888888888888888888888888888"
		}, want: "the shards disagree on tested_main"},
		{name: "another input", mutate: func(r map[string]*identifierShardRecord) {
			r["r03-on"].Inputs = map[string]string{"checkout_tree": "4444", "roles.B.cli_sha256": "9999"}
		}, want: "the shards disagree on inputs.roles.B.cli_sha256"},
		{name: "union at another head", head: "7777777777777777777777777777777777777777", want: "and the union runs at"},
		{name: "missing unit", mutate: func(r map[string]*identifierShardRecord) {
			s := r[identifierShardOf(refusal)]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.key() == refusal.key() })
		}, want: "refusal-build/r01-post-api-v1-things-title/lf (POST /api/v1/things field=title branch=) ran in no shard"},
		{name: "duplicated unit", mutate: func(r map[string]*identifierShardRecord) { r["r4-native"].Ran = append(r["r4-native"].Ran, refusal) }, want: "refusal-build/r01-post-api-v1-things-title/lf (POST /api/v1/things field=title branch=) ran in 2 shards"},
		{name: "duplicated family", mutate: func(r map[string]*identifierShardRecord) {
			r["r01-post"].Ran = append(r["r01-post"].Ran, identifierShardUnit{Kind: identifierUnitFamily, Name: "keyed"})
		}, want: "family keyed ran in 2 shards"},
		{name: "missing case", mutate: func(r map[string]*identifierShardRecord) {
			s := r["r01-post"]
			s.Ran = slices.DeleteFunc(slices.Clone(s.Ran), func(u identifierShardUnit) bool { return u.Kind == identifierUnitR4 })
		}, want: "r4/github/workflow/all-failures (P07) ran in no shard"},
		{name: "removed builder", mutate: func(r map[string]*identifierShardRecord) {
			for _, s := range r {
				s.StaticFailures = brokenRule.staticFailures()
			}
		}, want: "lack a registered builder (first 20): r02-patch-api-v1-things-key-label (PATCH /api/v1/things/{key} field=labels[] branch=)"},
		{name: "another required set", mutate: func(r map[string]*identifierShardRecord) { r["r02-post"].Required = r["r02-post"].Required[1:] }, want: "shard r02-post requires a different unit set"},
	} {
		t.Run(c.name, func(t *testing.T) {
			at := head
			if c.head != "" {
				at = c.head
			}
			problems := identifierShardUnion(records(c.mutate), at)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, c.want) }) {
				t.Errorf("no problem names %q; problems: %v", c.want, problems)
			}
		})
	}
}
