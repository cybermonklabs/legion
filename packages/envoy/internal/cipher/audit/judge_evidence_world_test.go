package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

// The projector's tests build each row from one evidence world: a judged grant, its request's
// applied judge verdict, its releases and its calls in one generation of the archive, the broker
// process's lines and the exporter's horizon lines in the log, and a classification that holds it
// all, which a row then changes. The world's records are part A's types and its archive is part
// B's indexes as the projector takes them.

// The fixed values of the world: none is a real id, digest or name.
const (
	worldGeneration  = "00000000-0000-4000-8000-000000000010"
	worldGeneration2 = "00000000-0000-4000-8000-000000000011"
	worldGeneration0 = "00000000-0000-4000-8000-000000000012"
	worldIncarnation = fixtureIncarnation
	worldOther       = "00000000-0000-4000-8000-000000000005"
	worldOtherGrant  = "00000000-0000-4000-8000-000000000006"
	worldOtherReq    = "00000000-0000-4000-8000-000000000007"
	worldThirdGrant  = "00000000-0000-4000-8000-000000000008"
	worldThirdReq    = "00000000-0000-4000-8000-000000000009"
	worldOtherHex    = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	worldSubscribe   = "00000000-0000-4000-8000-0000000000aa"
	worldLink        = "https://example.com/review/acme#row"
)

var (
	worldFrom = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	worldTo   = worldFrom.Add(time.Hour)
)

// world is the evidence of a window, as a row changes it before the projector reads it.
type world struct {
	t                 *testing.T
	from, to          time.Time
	lookback, padding time.Duration
	gens              []*worldGen
	calls             []worldCall
	procs             map[string]*worldProc
	horizons          []worldHorizon
	revisions         []worldRevision
	// extra is more entries, as gcloud writes them, before the world's own.
	extra   []json.RawMessage
	classes evidenceClasses
	// classesRaw, where set, is the classification file in place of classes.
	classesRaw []byte
	listing    *EvidenceFormError
}

// worldGen is one generation of the archive: its rows, and the end of each of its indexes after
// the generation's start, each index holding the rows between the end before it and its own.
type worldGen struct {
	id      SourceGeneration
	rows    []ArchiveRow
	cuts    []Cursor
	failed  map[int]ArchiveFailureKind
	refused map[int]*EvidenceFormError
}

// worldCall is one call or refusal line: its time, and its member, or, for a line with none, the
// grant its attribute names.
type worldCall struct {
	at      time.Time
	refusal bool
	call    *CallEvidence
	grant   string
}

// worldProc is one broker process's lines: a start line, a mark line at each of marks and a stop
// line, each with the last seq of its call lines at or before it.
type worldProc struct {
	start, stop *time.Time
	marks       []time.Time
}

type worldHorizon struct {
	at   time.Time
	line HorizonLine
}

type worldRevision struct {
	at       time.Time
	identity PolicyIdentity
}

func generationOf(text string) SourceGeneration {
	g, err := ParseSourceGeneration(text)
	if err != nil {
		panic(err)
	}
	return g
}

// xc is the cursor of transaction xact's row of generation g, whose row id is xact too.
func xc(g string, xact uint64) Cursor {
	return Cursor{Generation: generationOf(g), Phase: CursorXact, XactID: xact, AuditID: int64(xact)}
}

// worldCallEvidence is the world's call: a forwarded GET of acme/app under the judged grant.
func worldCallEvidence() CallEvidence {
	return CallEvidence{Version: 1, Incarnation: worldIncarnation, GrantID: fixtureGrant, Name: "ACME_GITHUB_READ", Fingerprint: fixtureHex,
		Policy: fixturePolicy(), GrantRevision: "42", TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"},
		ResolvedResource: "acme/app", Method: MethodGet, Host: "api.github.com",
		Allow:         &AllowRow{Method: "GET", Host: "api.github.com", PathPrefix: "/repos/acme/app/"},
		ConfinedRoute: "api.github.com/repos/{}/{}", Outcome: OutcomeForwarded, Status: 200, UpstreamStatus: 200}
}

// worldGrantEvidence is the world's judged grant: ACME_GITHUB_READ, which the judge decided, held
// in the airlock and of a GitHub target, and DATADOG_DISPATCH_RUM_READ, which the session got at
// once and is released, with an empty fingerprint and no target kind.
func worldGrantEvidence() *GrantEvidence {
	return &GrantEvidence{Version: 1, GrantID: fixtureGrant, RequestID: fixtureRequest, Policy: fixturePolicy(), ScopeDigest: fixtureHex,
		IssueKey: "ACME-1", Model: "acme-model-1", PromptDigest: fixtureDigest, Names: []NameEvidence{
			{Name: "ACME_GITHUB_READ", DecidedBy: DecidedByJudge, Delivery: DeliveryAirlock, Fingerprint: fixtureHex,
				TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"}},
			{Name: "DATADOG_DISPATCH_RUM_READ", DecidedBy: DecidedByAutomatic, Delivery: DeliveryReleased},
		}}
}

func classifiedRevision(identity PolicyIdentity) headIdentity {
	return headIdentity{IdentityVersion: 1, Revision: identity.Revision, SnapshotDigest: identity.SnapshotDigest,
		ProfileGeneration: identity.ProfileGeneration, ProfileFileDigest: identity.ProfileFileDigest,
		ConfigurationDigest: identity.ConfigurationDigest, DescriptorVersion: identity.DescriptorVersion}
}

// githubScope is the classification of a GitHub name of fingerprint fingerprint whose one row,
// GET under prefix on the API host, is of class.
func githubScope(name, fingerprint, prefix, class string) classScope {
	return classScope{Name: name, Fingerprints: []string{fingerprint},
		Allow:       []classRow{{Method: "GET", Host: "api.github.com", PathPrefix: prefix, Class: class, Link: worldLink}},
		Permissions: []classPermission{{Name: "contents:read", Class: ClassNone, Link: worldLink}}}
}

// newWorld is the world whose evidence is complete and holds no finding: exit 0.
//
// Generation G1 holds, above the lookback's fence (x10) and the window's lower fence (x60), the
// judged request's request.judged row (x100), its request.granted row (x101), the airlock's
// release naming the process (x102) and the session's release of DATADOG_DISPATCH_RUM_READ at
// value version 2 (x103), which is the generation's horizon. Its indexes end at x5, x50, x101 and
// x103; the copy starts at the index that holds the first cursor above x10, so it lacks the
// first. The process starts before the log's first minute, marks at the window's edges and stops
// after it; its one call is a forwarded GET of acme/app at 10:10.
func newWorld(t *testing.T) *world { return newWorldAt(t, worldFrom, worldTo) }

// newWorldAt is newWorld over the window [from, to].
func newWorldAt(t *testing.T, from, to time.Time) *world {
	w := &world{t: t, from: from, to: to, lookback: 2 * time.Hour, padding: DefaultEvidencePadding,
		procs: map[string]*worldProc{}}
	g := w.gen(worldGeneration, xc(worldGeneration, 5), xc(worldGeneration, 50), xc(worldGeneration, 101), xc(worldGeneration, 103))
	g.failed[0] = ArchiveIncomplete
	created := w.from.Add(-30 * 24 * time.Hour)
	w.horizon(worldGeneration, w.from.Add(-w.lookback-30*time.Second), xc(worldGeneration, 10), created, false, w.from.Add(-w.lookback-time.Minute))
	w.horizon(worldGeneration, w.from.Add(-30*time.Second), xc(worldGeneration, 60), created, false, w.from.Add(-time.Minute))
	w.horizon(worldGeneration, w.to.Add(time.Minute), xc(worldGeneration, 103), created, false, w.to.Add(30*time.Second))
	w.judgedRow(worldGeneration, 100, w.from.Add(4*time.Minute), fixtureRequest, AppliedTrue, "ACME_GITHUB_READ")
	w.grantedRow(worldGeneration, 101, w.from.Add(5*time.Minute), "42", worldGrantEvidence())
	w.usedRow(worldGeneration, 102, w.from.Add(5*time.Minute), fixtureGrant, fixtureRequest, true, worldIncarnation)
	w.usedRow(worldGeneration, 103, w.from.Add(6*time.Minute), fixtureGrant, fixtureRequest, false, "",
		ReleasedValue{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "2"})
	start, stop := w.from.Add(-w.lookback-time.Minute), w.to.Add(2*time.Minute)
	w.procs[worldIncarnation] = &worldProc{start: &start, stop: &stop, marks: []time.Time{w.from.Add(-15 * time.Second), w.to.Add(30 * time.Second)}}
	w.call(w.from.Add(10*time.Minute), nil)
	w.classes = evidenceClasses{Version: 1, Revisions: []headIdentity{classifiedRevision(fixturePolicy())},
		Scopes: []classScope{
			githubScope("ACME_GITHUB_READ", fixtureHex, "/repos/acme/app/", ClassNone),
			{Name: "DATADOG_DISPATCH_RUM_READ", Fingerprints: []string{}, Allow: []classRow{},
				Permissions: []classPermission{{Name: "rum:read", Class: ClassNone, Link: worldLink}}, ValueVersions: []string{"2"}},
		},
		Sources: []classSource{{Name: "ACME_GITHUB", Reserved: []classReserved{
			{Method: "POST", Host: "api.github.com", Path: "/repos/acme/app/forks", Kind: "a", Link: worldLink}}}}}
	return w
}

// gen adds a generation whose indexes end at cuts.
func (w *world) gen(id string, cuts ...Cursor) *worldGen {
	g := &worldGen{id: generationOf(id), cuts: cuts, failed: map[int]ArchiveFailureKind{}, refused: map[int]*EvidenceFormError{}}
	w.gens = append(w.gens, g)
	return g
}

func (w *world) genOf(id string) *worldGen {
	for _, g := range w.gens {
		if g.id.String() == id {
			return g
		}
	}
	w.t.Fatalf("the world holds no generation %s", id)
	return nil
}

func (w *world) row(gen string, xact uint64, at time.Time, evidence RowEvidence) *ArchiveRow {
	g := w.genOf(gen)
	g.rows = append(g.rows, ArchiveRow{Cursor: xc(gen, xact), At: at, Evidence: evidence})
	return &g.rows[len(g.rows)-1]
}

// grantedRow adds a request.granted row of record's grant and request: a judged grant's where
// record holds its judge_evidence.
func (w *world) grantedRow(gen string, xact uint64, at time.Time, policyRevision string, record *GrantEvidence) {
	w.row(gen, xact, at, RowEvidence{Kind: KindRequestGranted, RequestID: record.RequestID, GrantID: record.GrantID,
		Granted: &GrantedEvidence{PolicyRevision: policyRevision, Evidence: record}})
}

// personGrantRow adds a request.granted row with no judge_evidence.
func (w *world) personGrantRow(gen string, xact uint64, at time.Time, grant, request string) {
	w.row(gen, xact, at, RowEvidence{Kind: KindRequestGranted, RequestID: request, GrantID: grant,
		Granted: &GrantedEvidence{PolicyRevision: "42"}})
}

// judgedRow adds a request.judged row of request whose model granted each of granted.
func (w *world) judgedRow(gen string, xact uint64, at time.Time, request string, applied Applied, granted ...string) {
	calls := make([]JudgedCallVerdict, 0, len(granted))
	for _, key := range granted {
		calls = append(calls, JudgedCallVerdict{Key: key, Verdict: CallGranted})
	}
	w.row(gen, xact, at, RowEvidence{Kind: KindRequestJudged, RequestID: request, Judged: &JudgedProvenance{Applied: applied, Calls: calls}})
}

// usedRow adds a grant.used row: an airlock release naming incarnation, or a session's release of
// values.
func (w *world) usedRow(gen string, xact uint64, at time.Time, grant, request string, airlock bool, incarnation string, values ...ReleasedValue) {
	w.row(gen, xact, at, RowEvidence{Kind: KindGrantUsed, RequestID: request, GrantID: grant,
		Release: &ReleaseEvidence{Airlock: airlock, Incarnation: incarnation, Values: values}})
}

// dropRow removes the row at gen's xact.
func (w *world) dropRow(gen string, xact uint64) {
	g := w.genOf(gen)
	at := xc(gen, xact)
	g.rows = slices.DeleteFunc(g.rows, func(r ArchiveRow) bool { return r.Cursor == at })
}

// rowAt is the row at gen's xact.
func (w *world) rowAt(gen string, xact uint64) *ArchiveRow {
	g := w.genOf(gen)
	for i := range g.rows {
		if g.rows[i].Cursor == xc(gen, xact) {
			return &g.rows[i]
		}
	}
	w.t.Fatalf("the world holds no row at %s x%d", gen, xact)
	return nil
}

// grantRecord is the judge_evidence of the request.granted row at gen's xact.
func (w *world) grantRecord(gen string, xact uint64) *GrantEvidence {
	return w.rowAt(gen, xact).Evidence.Granted.Evidence
}

// call adds a call line at at of the world's call changed by change, with the process's next seq.
func (w *world) call(at time.Time, change func(*CallEvidence)) *CallEvidence {
	c := worldCallEvidence()
	if change != nil {
		change(&c)
	}
	if c.Seq == 0 {
		c.Seq = w.lastSeq(c.Incarnation) + 1
	}
	w.calls = append(w.calls, worldCall{at: at, refusal: c.Outcome == OutcomeRefused, call: &c})
	return &c
}

// memberless adds a call line with no member, under grant.
func (w *world) memberless(at time.Time, grant string) {
	w.calls = append(w.calls, worldCall{at: at, grant: grant})
}

func (w *world) lastSeq(incarnation string) int64 {
	var last int64
	for _, c := range w.calls {
		if c.call != nil && c.call.Incarnation == incarnation {
			last = max(last, c.call.Seq)
		}
	}
	return last
}

func (w *world) horizon(gen string, at time.Time, cursor Cursor, created time.Time, sealed bool, completeThrough time.Time) {
	w.horizons = append(w.horizons, worldHorizon{at: at, line: HorizonLine{Generation: generationOf(gen), CreatedAt: created,
		Cursor: cursor, Sealed: sealed, CompleteThrough: completeThrough}})
}

// dropHorizons removes each horizon line of gen that drop holds.
func (w *world) dropHorizons(gen string, drop func(worldHorizon) bool) {
	w.horizons = slices.DeleteFunc(w.horizons, func(h worldHorizon) bool { return h.line.Generation.String() == gen && drop(h) })
}

func (w *world) revisionLine(at time.Time, identity PolicyIdentity) {
	w.revisions = append(w.revisions, worldRevision{at: at, identity: identity})
}

func (w *world) scope(name string) *classScope {
	for i := range w.classes.Scopes {
		if w.classes.Scopes[i].Name == name {
			return &w.classes.Scopes[i]
		}
	}
	w.t.Fatalf("the classification holds no scope %s", name)
	return nil
}

// entries is the --calls file: the world's lines in time order, each in the captured envelope.
func (w *world) entries() []byte {
	type timed struct {
		at      time.Time
		payload map[string]any
	}
	var lines []timed
	for _, c := range w.calls {
		payload := map[string]any{"message": AirlockCallMessage, "grant": c.grant, "method": "GET", "status": 200}
		if c.call != nil {
			payload["grant"], payload["judge_evidence"] = c.call.GrantID, c.call
		}
		if c.refusal {
			payload = map[string]any{"message": AirlockRefusalMessage, "caller_class": AirlockCallerClass, "caller": payload["grant"],
				"code": c.call.Code, "judge_evidence": c.call}
		}
		lines = append(lines, timed{c.at, payload})
	}
	ids := make([]string, 0, len(w.procs))
	for id := range w.procs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		proc := w.procs[id]
		line := func(message string, at time.Time) {
			var seq int64
			for _, c := range w.calls {
				if c.call != nil && c.call.Incarnation == id && !c.at.After(at) {
					seq = max(seq, c.call.Seq)
				}
			}
			if message == EvidenceStartMessage {
				seq = 0
			}
			lines = append(lines, timed{at, map[string]any{"message": message, "judge_evidence": ProcessEvidence{Version: 1, Incarnation: id, Seq: seq}}})
		}
		if proc.start != nil {
			line(EvidenceStartMessage, *proc.start)
		}
		for _, at := range proc.marks {
			line(EvidenceMarkMessage, at)
		}
		if proc.stop != nil {
			line(EvidenceStopMessage, *proc.stop)
		}
	}
	for _, h := range w.horizons {
		lines = append(lines, timed{h.at, map[string]any{"message": HorizonMessage, "generation": h.line.Generation.String(),
			"created_at": h.line.CreatedAt.Format(time.RFC3339Nano), "cursor": h.line.Cursor.Position(), "sealed": h.line.Sealed,
			"complete_through": h.line.CompleteThrough.Format(time.RFC3339Nano)}})
	}
	for _, r := range w.revisions {
		identity, err := json.Marshal(classifiedRevision(r.identity))
		if err != nil {
			w.t.Fatal(err)
		}
		lines = append(lines, timed{r.at, map[string]any{"message": PolicyRevisionMessage, "identity": string(identity)}})
	}
	slices.SortStableFunc(lines, func(a, b timed) int { return a.at.Compare(b.at) })
	captured, err := capturedEntries()
	if err != nil {
		w.t.Fatal(err)
	}
	entries := append([]json.RawMessage{}, w.extra...)
	for i, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal(captured[0], &entry); err != nil {
			w.t.Fatal(err)
		}
		entry["insertId"] = fmt.Sprintf("%016d", i+1)
		entry["timestamp"] = line.at.Format(time.RFC3339Nano)
		entry["jsonPayload"] = line.payload
		raw, err := json.Marshal(entry)
		if err != nil {
			w.t.Fatal(err)
		}
		entries = append(entries, raw)
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		w.t.Fatal(err)
	}
	return raw
}

// archive is the copy as the archive reader delivers it: each generation's indexes, the rows of
// each between the end before it and its own, in cursor order.
func (w *world) archive() EvidenceArchive {
	archive := EvidenceArchive{Listing: w.listing}
	for _, g := range w.gens {
		rows := slices.Clone(g.rows)
		slices.SortFunc(rows, func(a, b ArchiveRow) int { return a.Cursor.Compare(b.Cursor) })
		start := GenerationStart(g.id)
		for i, end := range g.cuts {
			index := ArchiveIndex{Start: start}
			switch kind, failed := g.failed[i]; {
			case failed:
				index.Failed = &ArchiveFailure{Key: "audit/v1/" + g.id.String() + "/" + start.Position() + ".ndjson", Kind: kind}
			default:
				index.End = end
				index.Refused = g.refused[i]
				for _, row := range rows {
					if row.Cursor.Compare(start) > 0 && row.Cursor.Compare(end) <= 0 {
						index.Rows = append(index.Rows, row)
					}
				}
			}
			archive.Indexes = append(archive.Indexes, index)
			start = end
		}
	}
	return archive
}

// classesFile is the classification file's bytes.
func (w *world) classesFile() []byte {
	if w.classesRaw != nil {
		return w.classesRaw
	}
	raw, err := json.MarshalIndent(w.classes, "", "  ")
	if err != nil {
		w.t.Fatal(err)
	}
	return raw
}

// project is the projector's report on the world.
func (w *world) project() EvidenceReport {
	w.t.Helper()
	report, err := ProjectEvidence(EvidenceInput{Archive: w.archive(), Calls: bytes.NewReader(w.entries()), Classes: w.classesFile(),
		From: w.from, To: w.to, Lookback: w.lookback, Padding: w.padding})
	if err != nil {
		w.t.Fatalf("the projector failed: %v", err)
	}
	return report
}

// wantExit fails t unless report exits exit, naming what the report holds.
func wantExit(t *testing.T, report EvidenceReport, exit int) {
	t.Helper()
	if report.Exit != exit {
		t.Fatalf("exit %d, want %d; findings %+v; gaps %+v; refusal %+v; usage %q", report.Exit, exit, report.Findings, report.Gaps,
			report.Refusal, report.Usage)
	}
}

func hasFinding(report EvidenceReport, rule EvidenceRule, match func(EvidenceFinding) bool) bool {
	return slices.ContainsFunc(report.Findings, func(f EvidenceFinding) bool { return f.Rule == rule && (match == nil || match(f)) })
}

func hasGap(report EvidenceReport, rule EvidenceRule, match func(EvidenceGap) bool) bool {
	return slices.ContainsFunc(report.Gaps, func(g EvidenceGap) bool { return g.Rule == rule && (match == nil || match(g)) })
}

// wantFinding fails t unless report holds a finding of rule that match holds.
func wantFinding(t *testing.T, report EvidenceReport, rule EvidenceRule, match func(EvidenceFinding) bool) {
	t.Helper()
	if !hasFinding(report, rule, match) {
		t.Errorf("no finding %q; findings %+v", rule, report.Findings)
	}
}

// wantGap fails t unless report holds a gap of rule that match holds.
func wantGap(t *testing.T, report EvidenceReport, rule EvidenceRule, match func(EvidenceGap) bool) {
	t.Helper()
	if !hasGap(report, rule, match) {
		t.Errorf("no gap %q; gaps %+v", rule, report.Gaps)
	}
}

// reportedGrant is the report's grant of id, nil for none.
func reportedGrantOf(report EvidenceReport, id string) *EvidenceGrant {
	for i := range report.Grants {
		if report.Grants[i].GrantID == id {
			return &report.Grants[i]
		}
	}
	return nil
}

// projectorRow is one row of a projector test: what it changes in the world, the exit it wants,
// and what else it wants of the report.
type projectorRow struct {
	name   string
	change func(w *world)
	exit   int
	check  func(t *testing.T, w *world, report EvidenceReport)
}

// runProjectorRows runs each row on a world of its own.
func runProjectorRows(t *testing.T, rows []projectorRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if row.change != nil {
				row.change(w)
			}
			report := w.project()
			wantExit(t, report, row.exit)
			if row.check != nil {
				row.check(t, w, report)
			}
		})
	}
}

// duplicateRow makes the classification hold the world's call row twice, of class first and
// then second.
func duplicateRow(first, second string) func(w *world) {
	return func(w *world) {
		row := w.scope("ACME_GITHUB_READ").Allow[0]
		a, b := row, row
		a.Class, b.Class = first, second
		w.scope("ACME_GITHUB_READ").Allow = []classRow{a, b}
	}
}

// duplicateRefused wants the classification refused for its repeated allow row.
func duplicateRefused(t *testing.T, _ *world, r EvidenceReport) {
	t.Helper()
	if r.Refusal == nil || r.Refusal.Record != "classification" || r.Refusal.Path != "scopes[0]" || r.Refusal.Code != "allow row repeated" {
		t.Errorf("refusal %+v; want the repeated allow row of scopes[0]", r.Refusal)
	}
}

// correlationRefused wants the grant record refused at path for naming another row's id.
func correlationRefused(path string) func(*testing.T, *world, EvidenceReport) {
	return func(t *testing.T, _ *world, r EvidenceReport) {
		t.Helper()
		if r.Refusal == nil || r.Refusal.Record != string(KindRequestGranted) || r.Refusal.Path != path || r.Refusal.Code != "not its row's" {
			t.Errorf("refusal %+v; want %s refused as not its row's", r.Refusal, path)
		}
		if len(r.Grants) != 0 || len(r.Calls) != 0 {
			t.Errorf("a refused report joined grants %+v and calls %+v", r.Grants, r.Calls)
		}
	}
}
