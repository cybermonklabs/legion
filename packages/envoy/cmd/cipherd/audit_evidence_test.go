package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheProjectionLinksNoNetworkOrStore: the package of the projector audit-evidence project runs
// (audit.ProjectEvidence) and every package it imports hold no net/http, database/sql,
// github.com/jackc/pgx or cloud.google.com/go/storage package, so the projection opens no network
// connection and no store, whatever the command that links it links beside it. The two standard
// packages are matched by name, so database/sql/driver, the interfaces github.com/google/uuid's
// Value and Scan name, which open nothing, is no such package; pgx and the storage client by
// their whole trees.
//
// Control: import net/http in package audit, and this fails naming it.
func TestTheProjectionLinksNoNetworkOrStore(t *testing.T) {
	t.Parallel()
	projection := reflect.TypeFor[audit.EvidenceInput]().PkgPath()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}}", projection).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps %s: %v: %s", projection, err, exit.Stderr)
		}
		t.Fatalf("go list -deps %s: %v", projection, err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, projection) {
		t.Fatalf("go list -deps %s did not list the package itself, so it listed nothing this test can judge: %q", projection, deps)
	}
	forbidden := func(dep string) bool {
		if dep == "net/http" || dep == "database/sql" {
			return true
		}
		for _, tree := range []string{"github.com/jackc/pgx", "cloud.google.com/go/storage"} {
			if dep == tree || strings.HasPrefix(dep, tree+"/") {
				return true
			}
		}
		return false
	}
	for _, dep := range deps {
		if forbidden(dep) {
			t.Errorf("the projection's package %s links %s", projection, dep)
		}
	}
}

// The evidence fixture's fixed values, part C's world (internal/cipher/audit's
// judge_evidence_world_test.go): none is a real id, digest or name.
const (
	evidenceGeneration  = "00000000-0000-4000-8000-000000000010"
	evidenceGrant       = "00000000-0000-4000-8000-000000000002"
	evidenceRequest     = "00000000-0000-4000-8000-000000000003"
	evidenceIncarnation = "00000000-0000-4000-8000-000000000004"
	evidenceOtherReq    = "00000000-0000-4000-8000-000000000007"
	evidenceHex         = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	evidenceDigest      = "sha256:" + evidenceHex
	evidenceLink        = "https://example.com/review/acme#row"
)

var (
	evidenceFrom = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	evidenceTo   = evidenceFrom.Add(time.Hour)
)

// evidenceCursor is the cursor of transaction xact's row of the fixture's generation, whose row id
// is xact too.
func evidenceCursor(xact uint64) audit.Cursor {
	g, err := audit.ParseSourceGeneration(evidenceGeneration)
	if err != nil {
		panic(err)
	}
	return audit.Cursor{Generation: g, Phase: audit.CursorXact, XactID: xact, AuditID: int64(xact)}
}

// evidenceRow is the version 1 projection of the fixture generation's row at xact, written out
// from the schema (audit.Projection's field order, no whitespace): its kind, request and grant
// ("" for none) and its detail, beside which every row's detail holds the archive's sentinel as a
// caller's reason.
func evidenceRow(t *testing.T, xact uint64, at time.Time, kind audit.Kind, request, grant string, detail map[string]any) archiveRow {
	t.Helper()
	detail = maps.Clone(detail)
	detail["reason"] = archiveSentinel
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	column := func(value string) string {
		if value == "" {
			return "null"
		}
		return `"` + value + `"`
	}
	c := evidenceCursor(xact)
	row := fmt.Sprintf(`{"source_generation":"%s","audit_id":%d,"at":"%s","xact_id":"%d","kind":"%s","enrollment_id":null,"request_id":%s,"grant_id":%s,"actor":"broker:test","detail":%s,"facts":null}`,
		c.Generation, c.AuditID, at.UTC().Format(time.RFC3339Nano), c.XactID, kind, column(request), column(grant), raw)
	return archiveRow{cursor: c, at: at.UTC(), bytes: []byte(row)}
}

// evidencePolicy is the policy identity every record of the fixture carries.
func evidencePolicy() audit.PolicyIdentity {
	return audit.PolicyIdentity{Revision: "42", SnapshotDigest: evidenceDigest, ProfileGeneration: "3", ProfileFileDigest: evidenceHex,
		ConfigurationDigest: evidenceDigest, DescriptorVersion: 1}
}

// evidenceFixture is the inputs of one run of audit-evidence project: the files of the --archive
// directory by their slash path under it, listing.txt among them, the --calls file and the
// --classes file.
type evidenceFixture struct {
	archive        map[string][]byte
	calls, classes []byte
	// indexes is the key of each batch index the archive holds, in cursor order.
	indexes []string
}

func (f evidenceFixture) clone() evidenceFixture {
	f.archive = maps.Clone(f.archive)
	return f
}

// evidenceLine is one line of the broker's log: its time and its jsonPayload.
type evidenceLine struct {
	at      time.Time
	payload map[string]any
}

// newEvidenceFixture is part C's world whose evidence is complete and holds no finding, exit 0,
// as files: the archive's four indexes written through the archive's own writer, the generation's
// rows of a judged grant among them, and copied into a directory beside listing.txt as `gcloud
// storage cp` writes them, but the first, which ends before the lookback's fence; the broker's log
// entries; and a classification that holds it all.
//
// The generation holds, above the lookback's fence (x10) and the window's lower fence (x60), the
// request's applied judge verdict (x100), its request.granted row with judge_evidence (x101), the
// airlock's release naming the process (x102) and the session's release of
// DATADOG_DISPATCH_RUM_READ at value version 2 (x103), which is the generation's horizon. Its
// indexes end at x5, x50, x101 and x103. The process starts before the log's first minute, marks at
// the window's edges and stops after it; its one call is a forwarded GET of acme/app at 10:10, on a
// row of class none.
func newEvidenceFixture(t *testing.T) evidenceFixture {
	t.Helper()
	const lookback = 2 * time.Hour
	from, to := evidenceFrom, evidenceTo
	grant := audit.GrantEvidence{Version: 1, GrantID: evidenceGrant, RequestID: evidenceRequest, Policy: evidencePolicy(), ScopeDigest: evidenceHex,
		IssueKey: "ACME-1", Model: "acme-model-1", PromptDigest: evidenceDigest, Names: []audit.NameEvidence{
			{Name: "ACME_GITHUB_READ", DecidedBy: audit.DecidedByJudge, Delivery: audit.DeliveryAirlock, Fingerprint: evidenceHex,
				TargetKind: "github-repository", TargetResources: audit.TargetResources{"acme/app"}},
			{Name: "DATADOG_DISPATCH_RUM_READ", DecidedBy: audit.DecidedByAutomatic, Delivery: audit.DeliveryReleased},
		}}
	plain := func(xact uint64) archiveRow {
		return evidenceRow(t, xact, from.Add(-3*time.Hour), audit.KindRequestCreated, evidenceOtherReq, "", map[string]any{"state": "pending"})
	}
	stand := gcstest.ServeGCS(t, archiveTestBucket)
	indexes := []string{
		writeArchive(t, stand, audit.GenerationStart(evidenceCursor(0).Generation), plain(5)),
		writeArchive(t, stand, evidenceCursor(5), plain(50)),
		writeArchive(t, stand, evidenceCursor(50),
			evidenceRow(t, 100, from.Add(4*time.Minute), audit.KindRequestJudged, evidenceRequest, "", map[string]any{"applied": true,
				"model": "acme-model-1", "calls": []any{map[string]any{"key": "ACME_GITHUB_READ", "verdict": "granted"}}}),
			evidenceRow(t, 101, from.Add(5*time.Minute), audit.KindRequestGranted, evidenceRequest, evidenceGrant, map[string]any{
				"policy_revision": "42", "scope_digest": evidenceHex, "judge_evidence": grant})),
		writeArchive(t, stand, evidenceCursor(101),
			evidenceRow(t, 102, from.Add(5*time.Minute), audit.KindGrantUsed, evidenceRequest, evidenceGrant, map[string]any{
				"airlock": true, "incarnation": evidenceIncarnation, "names": []string{"ACME_GITHUB_READ"}}),
			evidenceRow(t, 103, from.Add(6*time.Minute), audit.KindGrantUsed, evidenceRequest, evidenceGrant, map[string]any{
				"names": []string{"DATADOG_DISPATCH_RUM_READ"}, "values": []any{map[string]any{"name": "DATADOG_DISPATCH_RUM_READ", "value_version": "2"}}})),
	}
	f := evidenceFixture{archive: map[string][]byte{}, indexes: indexes}
	var listing strings.Builder
	for i, key := range indexes {
		listing.WriteString("gs://" + archiveTestBucket + "/" + key + "\n")
		if i == 0 {
			continue
		}
		_, body, held := stand.Object(key)
		if !held {
			t.Fatalf("the archive's writer made no object %s", key)
		}
		f.archive[key] = body
	}
	f.archive["listing.txt"] = []byte(listing.String())

	call := audit.CallEvidence{Version: 1, Incarnation: evidenceIncarnation, Seq: 1, GrantID: evidenceGrant, Name: "ACME_GITHUB_READ",
		Fingerprint: evidenceHex, Policy: evidencePolicy(), GrantRevision: "42", TargetKind: "github-repository",
		TargetResources: audit.TargetResources{"acme/app"}, ResolvedResource: "acme/app", Method: audit.MethodGet, Host: "api.github.com",
		Allow:         &audit.AllowRow{Method: "GET", Host: "api.github.com", PathPrefix: "/repos/acme/app/"},
		ConfinedRoute: "api.github.com/repos/{}/{}", Outcome: audit.OutcomeForwarded, Status: 200, UpstreamStatus: 200}
	process := func(message string, at time.Time, seq int64) evidenceLine {
		return evidenceLine{at, map[string]any{"message": message, "judge_evidence": audit.ProcessEvidence{Version: 1, Incarnation: evidenceIncarnation, Seq: seq}}}
	}
	horizon := func(at time.Time, xact uint64, completeThrough time.Time) evidenceLine {
		return evidenceLine{at, map[string]any{"message": audit.HorizonMessage, "generation": evidenceGeneration,
			"created_at": from.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano), "cursor": evidenceCursor(xact).Position(), "sealed": false,
			"complete_through": completeThrough.Format(time.RFC3339Nano)}}
	}
	f.calls = evidenceEntries(t, []evidenceLine{
		process(audit.EvidenceStartMessage, from.Add(-lookback-time.Minute), 0),
		process(audit.EvidenceMarkMessage, from.Add(-15*time.Second), 0),
		{from.Add(10 * time.Minute), map[string]any{"message": audit.AirlockCallMessage, "grant": evidenceGrant, "method": "GET", "status": 200, "judge_evidence": call}},
		process(audit.EvidenceMarkMessage, to.Add(30*time.Second), 1),
		process(audit.EvidenceStopMessage, to.Add(2*time.Minute), 1),
		horizon(from.Add(-lookback-30*time.Second), 10, from.Add(-lookback-time.Minute)),
		horizon(from.Add(-30*time.Second), 60, from.Add(-time.Minute)),
		horizon(to.Add(time.Minute), 103, to.Add(30*time.Second)),
	})
	f.classes = evidenceClasses(t, "none")
	return f
}

// evidenceEntries is a --calls file of lines, as `gcloud logging read --format=json` writes them:
// one JSON array of entries in Cloud Logging's envelope, the newest first, each line the entry's
// jsonPayload and its time the entry's timestamp.
func evidenceEntries(t *testing.T, lines []evidenceLine) []byte {
	t.Helper()
	lines = slices.Clone(lines)
	slices.SortStableFunc(lines, func(a, b evidenceLine) int { return b.at.Compare(a.at) })
	entries := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		entries = append(entries, map[string]any{
			"insertId":         fmt.Sprintf("%016d", i+1),
			"jsonPayload":      line.payload,
			"logName":          "projects/example-project/logs/stderr",
			"receiveTimestamp": line.at.Add(time.Second).Format(time.RFC3339Nano),
			"resource": map[string]any{"type": "k8s_container", "labels": map[string]any{
				"cluster_name": "example-cluster", "container_name": "envoy-broker", "namespace_name": "example-namespace", "project_id": "example-project"}},
			"severity":  "INFO",
			"timestamp": line.at.Format(time.RFC3339Nano),
		})
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// evidenceClasses is the classification of the fixture, in the form INFRA-7130 writes: its one
// revision as `envoy-broker policy-head` prints it, ACME_GITHUB_READ's fingerprint and its one
// allow row, of class rowClass, and permissions; DATADOG_DISPATCH_RUM_READ's empty fingerprint
// with its value version; and the source's reserved operation.
func evidenceClasses(t *testing.T, rowClass string) []byte {
	t.Helper()
	policy := evidencePolicy()
	classes := map[string]any{
		"version": 1,
		"revisions": []any{map[string]any{"identity_version": 1, "revision": policy.Revision, "snapshot_digest": policy.SnapshotDigest,
			"profile_generation": policy.ProfileGeneration, "profile_file_digest": policy.ProfileFileDigest,
			"configuration_digest": policy.ConfigurationDigest, "descriptor_version": policy.DescriptorVersion,
			"validated_revision": nil, "validated_at": nil}},
		"scopes": []any{
			map[string]any{"name": "ACME_GITHUB_READ", "fingerprints": []string{evidenceHex},
				"allow":       []any{map[string]any{"method": "GET", "host": "api.github.com", "pathPrefix": "/repos/acme/app/", "class": rowClass, "link": evidenceLink}},
				"permissions": []any{map[string]any{"name": "contents:read", "class": "none", "link": evidenceLink}}},
			map[string]any{"name": "DATADOG_DISPATCH_RUM_READ", "fingerprints": []string{}, "allow": []any{},
				"permissions":    []any{map[string]any{"name": "rum:read", "class": "none", "link": evidenceLink}},
				"value_versions": []string{"2"}},
		},
		"sources": []any{map[string]any{"name": "ACME_GITHUB", "reserved": []any{
			map[string]any{"method": "POST", "host": "api.github.com", "path": "/repos/acme/app/forks", "kind": "a", "link": evidenceLink}}}},
	}
	raw, err := json.MarshalIndent(classes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// evidenceInputs are the paths of one run's inputs, as the run's arguments name them.
type evidenceInputs struct {
	archive, calls, classes string
}

// write writes f into a directory of its own: the archive's files under archive/, and calls.json
// and classes.json beside it.
func (f evidenceFixture) write(t *testing.T) evidenceInputs {
	t.Helper()
	root := t.TempDir()
	in := evidenceInputs{archive: filepath.Join(root, "archive"), calls: filepath.Join(root, "calls.json"), classes: filepath.Join(root, "classes.json")}
	for name, body := range f.archive {
		path := filepath.Join(in.archive, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(in.archive, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string][]byte{in.calls: f.calls, in.classes: f.classes} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return in
}

// evidenceRun is one run of the binary's audit-evidence project: its exit, what it wrote, and the
// report standard output holds, nil for none.
type evidenceRun struct {
	exit           int
	stdout, stderr string
	report         *audit.EvidenceReport
}

// runEvidenceProject runs binary with args, audit-evidence project's among them, in PATH alone: no
// broker setting, no database and no storage endpoint. Its standard output is a buffer the run
// reads the report from, or out where out is set.
func runEvidenceProject(t *testing.T, binary string, out *os.File, args ...string) evidenceRun {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if out != nil {
		cmd.Stdout = out
	}
	run := evidenceRun{exit: exitCodeOf(t, cmd.Run()), stdout: stdout.String(), stderr: stderr.String()}
	t.Logf("broker %s exited %d; stdout %q; stderr %q", strings.Join(args, " "), run.exit, truncate(run.stdout), truncate(run.stderr))
	if strings.Contains(run.stdout+run.stderr, archiveSentinel) {
		t.Fatalf("broker %s printed a row's caller text", strings.Join(args, " "))
	}
	if run.stdout != "" {
		var report audit.EvidenceReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("broker %s wrote no report on standard output: %v", strings.Join(args, " "), err)
		}
		run.report = &report
	}
	return run
}

// unwritableOutput is an empty file open for reading alone, as a run's standard output: each write
// the run makes to it fails with the system's own error.
func unwritableOutput(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdout")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close() })
	return out
}

// TestAuditEvidenceProjectExitsByItsReport drives the built binary's audit-evidence project on part
// C's world, written as files: an archive copy the archive's own writer made, beside its
// listing.txt, the broker's log entries as gcloud writes them, and a classification. The command
// opens no network connection and no database, and its exit is its report's: 0 for the complete
// evidence; 1 for a call on a row of class b; 2 for a copied object that is corrupt, foreign,
// missing or unreadable, the report naming its key and kind; 3 for a listing.txt line that is no
// object URL, a classification with another member and a log entry with a member outside its
// form, each named on standard error; and 4, before anything is read, for a usage error alone, a
// --from or --to of the zero time among them. A missing or unreadable input file is missing
// evidence, exit 2, never 4. Exits 0 to 3 write the report on standard output; a report that
// standard output refuses exits 2 for a report of exit 0 and keeps its exit 1, 2 or 3, with one
// line more on standard error. No output holds a row's caller text.
func TestAuditEvidenceProjectExitsByItsReport(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	base := newEvidenceFixture(t)
	index := base.indexes[1]
	argsOf := func(in evidenceInputs, extra ...string) []string {
		return append([]string{auditEvidenceCommand, auditEvidenceProjectCommand, "--archive", in.archive, "--calls", in.calls, "--classes", in.classes,
			"--from", evidenceFrom.Format(time.RFC3339), "--to", evidenceTo.Format(time.RFC3339), "--lookback", "2h"}, extra...)
	}
	objectFailed := func(kind audit.ArchiveFailureKind) func(*testing.T, evidenceRun) {
		return func(t *testing.T, run evidenceRun) {
			if !slices.ContainsFunc(run.report.Gaps, func(g audit.EvidenceGap) bool {
				return g.Rule == audit.RuleObjectFailed && g.Key == index && g.Kind == kind && g.Generation == evidenceGeneration
			}) {
				t.Fatalf("the report does not name the %s object %s: %+v", kind, index, run.report.Gaps)
			}
		}
	}
	refused := func(record string) func(*testing.T, evidenceRun) {
		return func(t *testing.T, run evidenceRun) {
			if run.report.Refusal == nil || !strings.HasPrefix(run.report.Refusal.Record, record) {
				t.Fatalf("the report refuses %+v; want a refusal of %s", run.report.Refusal, record)
			}
			if !strings.Contains(run.stderr, run.report.Refusal.Record) || strings.Count(strings.TrimSuffix(run.stderr, "\n"), "\n") != 0 {
				t.Fatalf("standard error does not name the refused %s on one line: %q", record, run.stderr)
			}
		}
	}
	for _, row := range []struct {
		name string
		// change changes the fixture, and args, where set, are the arguments of its written inputs.
		change func(t *testing.T, f *evidenceFixture)
		args   func(in evidenceInputs) []string
		exit   int
		// unread is the flag of an input file no report can be made of, "" for none: one line on
		// standard error names the command and that flag, and standard output is empty.
		unread string
		check  func(t *testing.T, run evidenceRun)
	}{
		{name: "complete evidence", exit: audit.EvidenceComplete, check: func(t *testing.T, run evidenceRun) {
			sum := sha256.Sum256(base.classes)
			r := run.report
			if r.Schema != audit.EvidenceReportSchema || r.ClassificationSHA256 != hex.EncodeToString(sum[:]) || r.Lookback != "2h0m0s" || r.Padding != "5m0s" {
				t.Fatalf("the report is no judge-evidence/1 report of the classification over the window: %+v", r)
			}
			if len(r.Findings) != 0 || len(r.Gaps) != 0 || len(r.Grants) != 1 || r.Grants[0].GrantID != evidenceGrant ||
				len(r.Calls) != 1 || r.Calls[0].DecidedBy != audit.DecidedByJudge || r.Calls[0].Class != "none" || !r.Calls[0].OnTarget ||
				!slices.Equal(r.Identities, []audit.PolicyIdentity{evidencePolicy()}) {
				t.Fatalf("the complete evidence reads as %+v", r)
			}
		}},
		{name: "a call on a row of class b", exit: audit.EvidenceFindings,
			change: func(t *testing.T, f *evidenceFixture) { f.classes = evidenceClasses(t, "b") },
			check: func(t *testing.T, run evidenceRun) {
				if !slices.ContainsFunc(run.report.Findings, func(f audit.EvidenceFinding) bool {
					return f.Rule == audit.RuleRowClass && f.GrantID == evidenceGrant && f.Name == "ACME_GITHUB_READ" && f.DecidedBy == audit.DecidedByJudge
				}) {
					t.Fatalf("the report holds no finding of the call's class: %+v", run.report.Findings)
				}
			}},
		{name: "a corrupt copied object", exit: audit.EvidenceMissing, check: objectFailed(audit.ArchiveCorrupt),
			change: func(t *testing.T, f *evidenceFixture) {
				f.archive[index] = replaceOnce(t, f.archive[index], `"state":"pending"`, `"state":"pendinh"`)
			}},
		{name: "a foreign copied object", exit: audit.EvidenceMissing, check: objectFailed(audit.ArchiveForeign),
			change: func(t *testing.T, f *evidenceFixture) {
				f.archive[index] = replaceOnce(t, f.archive[index], `"cursor":"`+archivePosition(evidenceCursor(50))+`"`, `"cursor":"`+archivePosition(evidenceCursor(49))+`"`)
			}},
		{name: "a missing copied object", exit: audit.EvidenceMissing, check: objectFailed(audit.ArchiveIncomplete),
			change: func(t *testing.T, f *evidenceFixture) { delete(f.archive, index) }},
		{name: "an unreadable copied object", exit: audit.EvidenceMissing, check: objectFailed(audit.ArchiveUnreadable),
			change: func(t *testing.T, f *evidenceFixture) {
				// A directory at the object's key: the copy holds no file there it can read.
				delete(f.archive, index)
				f.archive[index+"/part"] = []byte("not an index")
			}},
		{name: "a missing --calls file", exit: audit.EvidenceMissing, unread: "-calls",
			args: func(in evidenceInputs) []string {
				return argsOf(evidenceInputs{in.archive, in.calls + ".absent", in.classes})
			}},
		{name: "an unreadable --calls file", exit: audit.EvidenceMissing, unread: "-calls",
			args: func(in evidenceInputs) []string { return argsOf(evidenceInputs{in.archive, in.archive, in.classes}) }},
		{name: "a missing --classes file", exit: audit.EvidenceMissing, unread: "-classes",
			args: func(in evidenceInputs) []string {
				return argsOf(evidenceInputs{in.archive, in.calls, in.classes + ".absent"})
			}},
		{name: "a missing listing.txt", exit: audit.EvidenceMissing, unread: "-archive",
			change: func(t *testing.T, f *evidenceFixture) { delete(f.archive, "listing.txt") }},
		{name: "a listing line that is no object URL", exit: audit.EvidenceForm, check: refused("listing.txt"),
			change: func(t *testing.T, f *evidenceFixture) {
				// A --recursive listing's header names a prefix, not an object.
				f.archive["listing.txt"] = append([]byte("gs://"+archiveTestBucket+"/audit/v1/"+evidenceGeneration+"/:\n"), f.archive["listing.txt"]...)
			}},
		{name: "a classification with another member", exit: audit.EvidenceForm, check: refused("classification"),
			change: func(t *testing.T, f *evidenceFixture) {
				f.classes = replaceOnce(t, f.classes, `"version": 1`, `"version": 1, "rules": []`)
			}},
		{name: "a call record with a member outside its form", exit: audit.EvidenceForm, check: refused("log entry"),
			change: func(t *testing.T, f *evidenceFixture) {
				f.calls = replaceOnce(t, f.calls, `"grant_revision": "42",`, `"grant_revision": "42", "path": "/repos/acme/app/contents",`)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := base.clone()
			if row.change != nil {
				row.change(t, &f)
			}
			in := f.write(t)
			args := argsOf(in)
			if row.args != nil {
				args = row.args(in)
			}
			run := runEvidenceProject(t, binary, nil, args...)
			if run.exit != row.exit {
				t.Fatalf("exit %d; want %d", run.exit, row.exit)
			}
			switch {
			case row.unread != "":
				// The line is read without the inputs' directory, whose name holds the test's.
				line := strings.ReplaceAll(run.stderr, filepath.Dir(in.archive), "")
				if run.report != nil || !strings.Contains(line, auditEvidenceProjectName) || !strings.Contains(line, row.unread) ||
					strings.Count(strings.TrimSuffix(run.stderr, "\n"), "\n") != 0 {
					t.Fatalf("a missing or unreadable input file wrote %q and %q; want one line on standard error naming %s and %s, and no report",
						run.stdout, run.stderr, auditEvidenceProjectName, row.unread)
				}
				return
			case run.report == nil || run.report.Exit != row.exit:
				t.Fatalf("the exit is not the report's: %+v", run.report)
			}
			if row.check != nil {
				row.check(t, run)
			}

			// The same run with a standard output that refuses each write: a report of exit 0 exits
			// 2, since no complete evidence reached its reader, and one of exit 1, 2 or 3 keeps its
			// exit. Standard error holds the run's own lines and one line more, naming the command.
			want := row.exit
			if want == audit.EvidenceComplete {
				want = audit.EvidenceMissing
			}
			unwritten := runEvidenceProject(t, binary, unwritableOutput(t), args...)
			more := strings.Replace(unwritten.stderr, run.stderr, "", 1)
			if unwritten.exit != want || !strings.Contains(unwritten.stderr, run.stderr) || strings.Count(more, "\n") != 1 ||
				!strings.HasSuffix(more, "\n") || !strings.Contains(more, auditEvidenceProjectName) {
				t.Fatalf("with standard output refusing the report: exit %d, stderr %q; want exit %d and one line more than %q naming %s",
					unwritten.exit, unwritten.stderr, want, run.stderr, auditEvidenceProjectName)
			}
		})
	}

	// A usage error exits 4 before anything is read, here an --archive that does not exist: one
	// line on standard error, the command's form and after it the flag in error, where one is, and
	// nothing on standard output.
	absent := evidenceInputs{archive: filepath.Join(t.TempDir(), "absent"), calls: "calls.json", classes: "classes.json"}
	window := func(from, to string, extra ...string) []string {
		return append([]string{auditEvidenceCommand, auditEvidenceProjectCommand, "--archive", absent.archive, "--calls", absent.calls,
			"--classes", absent.classes, "--from", from, "--to", to}, extra...)
	}
	from, to, zero := evidenceFrom.Format(time.RFC3339), evidenceTo.Format(time.RFC3339), time.Time{}.Format(time.RFC3339)
	for _, row := range []struct {
		name string
		args []string
		// flag is the flag the line names after the command's form, as -name, "" for none.
		flag string
	}{
		{"no word after audit-evidence", []string{auditEvidenceCommand}, ""},
		{"another word after audit-evidence", []string{auditEvidenceCommand, "verify"}, ""},
		{"no flag", []string{auditEvidenceCommand, auditEvidenceProjectCommand}, "-archive"},
		{"no --from", []string{auditEvidenceCommand, auditEvidenceProjectCommand, "--archive", absent.archive, "--calls", absent.calls,
			"--classes", absent.classes, "--to", to}, "-from"},
		{"an unknown flag", window(from, to, "--bucket", "example-audit-bucket"), "-bucket"},
		{"an argument after the flags", window(from, to, "extra"), ""},
		{"a --from outside its form", window("2026-12-07 10:00", to), "-from"},
		{"a --to outside its form", window(from, "1765101600"), "-to"},
		{"a --from of the zero time", window(zero, to), "-from"},
		{"a --to of the zero time", window(from, zero), "-to"},
		{"--to before --from", window(to, from), "-to"},
		{"a --lookback outside its form", window(from, to, "--lookback", "a day"), "-lookback"},
		{"a negative --lookback", window(from, to, "--lookback", "-1h"), "-lookback"},
		{"a --padding outside its form", window(from, to, "--padding", "5"), "-padding"},
		{"a negative --padding", window(from, to, "--padding", "-1m"), "-padding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := runEvidenceProject(t, binary, nil, row.args...)
			_, reason, formed := strings.Cut(run.stderr, "usage: broker "+auditEvidenceProjectForm)
			if run.exit != audit.EvidenceUsage || run.stdout != "" || !formed || !strings.Contains(reason, row.flag) ||
				strings.Count(strings.TrimSuffix(run.stderr, "\n"), "\n") != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 4, no report and one usage line naming %q after the form", run.exit, run.stdout, run.stderr, row.flag)
			}
		})
	}
}

// replaceOnce is data with its one occurrence of old replaced by new; any other count fails t.
func replaceOnce(t *testing.T, data []byte, old, new string) []byte {
	t.Helper()
	if n := bytes.Count(data, []byte(old)); n != 1 {
		t.Fatalf("the fixture holds %q %d times; want once", old, n)
	}
	return bytes.Replace(data, []byte(old), []byte(new), 1)
}
