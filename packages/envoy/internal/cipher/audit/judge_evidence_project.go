package audit

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// The projector of audit-evidence project (R13): ProjectEvidence reads the evidence of judged
// grants offline, from an archive copy (EvidenceArchive), the broker's log entries and a
// classification, and answers one report of schema judge-evidence/1 (EvidenceReport). It opens no
// network connection and no store: package audit and its imports hold no net/http, database/sql,
// github.com/jackc/pgx or cloud.google.com/go/storage package. cmd/cipherd's subcommand reads
// the files, fills EvidenceArchive from auditexport's copy reader, writes the report and exits
// with its Exit.

// EvidenceReportSchema is the schema of the report ProjectEvidence answers.
const EvidenceReportSchema = "judge-evidence/1"

// The exits of audit-evidence project.
const (
	// EvidenceComplete: the evidence is complete and holds no finding.
	EvidenceComplete = 0
	// EvidenceFindings: the evidence holds a finding.
	EvidenceFindings = 1
	// EvidenceMissing: the evidence is not complete.
	EvidenceMissing = 2
	// EvidenceForm: an input holds a record or an entry with a member the schema does not hold, a
	// field outside its form or one the shared redactor would change, or listing.txt a line that
	// is no object URL.
	EvidenceForm = 3
	// EvidenceUsage: the command was used wrong, and nothing was read.
	EvidenceUsage = 4
)

// evidenceExitRule is which exit wins where several apply, and why; the report states it. The
// spec does not order them.
const evidenceExitRule = "4 before anything is read; 3 at the first input outside its form, which ends the read, " +
	"since nothing after it can be trusted; else 1 for any finding, which wins over missing evidence because a finding " +
	"is a fault the evidence proves and no more evidence clears it; else 2 for any missing evidence; else 0. " +
	"The report lists every finding and every gap either way."

// DefaultEvidenceLookback and DefaultEvidencePadding are --lookback and --padding unless given.
// The lookback must be at least the longest lifetime a judge-tier scope may grant (its
// max_grant), so the copy holds the grant record of each call in the window.
const (
	DefaultEvidenceLookback = 24 * time.Hour
	DefaultEvidencePadding  = 5 * time.Minute
)

// EvidenceInput is what the projector reads.
type EvidenceInput struct {
	// Archive is the archive copy, as the archive reader verified it.
	Archive EvidenceArchive
	// Calls is the --calls file: the broker's log entries as `gcloud logging read --format=json`
	// writes them (ReadEvidenceEntries).
	Calls io.Reader
	// Classes is the --classes file's bytes: a classification (evidenceClasses).
	Classes []byte
	// From and To are the window, Lookback and Padding its --lookback and --padding.
	From, To          time.Time
	Lookback, Padding time.Duration
}

// EvidenceArchive is an archive copy as the projector reads it: each batch index listing.txt
// names, with what the copy's reader (auditexport.Copy.ReadIndex) answered for it.
type EvidenceArchive struct {
	// Indexes is each batch index listing.txt names, in cursor order (auditexport.Listing's
	// Indexes). A generation the listing names is a generation of the archive.
	Indexes []ArchiveIndex
	// Listing is listing.txt's first line outside its form, nil for a listing read whole.
	Listing *EvidenceFormError
}

// ArchiveIndex is one batch index the listing names: read whole, with its end and each row of an
// evidence kind, or the object of it that failed, or the first row of it outside its form.
type ArchiveIndex struct {
	// Start is the cursor the index starts after, which its key names, and End the cursor of its
	// last row (auditexport.IndexSummary's Start and End).
	Start, End Cursor
	// Rows is each row of the index of an evidence kind, in cursor order.
	Rows []ArchiveRow
	// Failed is the object of the index that failed its read, nil for an index read whole.
	Failed *ArchiveFailure
	// Refused is the first row of the index whose evidence is outside its form, nil for none.
	Refused *EvidenceFormError
}

// ArchiveRow is one verified row of an evidence kind: its cursor, its at (the clock time of its
// insert, which the window does not select by, since cursor order is not at order) and its
// evidence (InspectProjectionEvidence), which holds its kind, request and grant.
type ArchiveRow struct {
	Cursor   Cursor
	At       time.Time
	Evidence RowEvidence
}

// ArchiveFailureKind is why an object of the copy failed (auditexport.ArchiveError's Kind).
type ArchiveFailureKind string

const (
	// ArchiveIncomplete: the object is missing from the copy, or listing.txt does not name it.
	ArchiveIncomplete ArchiveFailureKind = "incomplete"
	// ArchiveCorrupt and ArchiveForeign: the object's bytes or its identity fail a check.
	ArchiveCorrupt ArchiveFailureKind = "corrupt"
	ArchiveForeign ArchiveFailureKind = "foreign"
	// ArchiveUnreadable: the object could not be read.
	ArchiveUnreadable ArchiveFailureKind = "unreadable"
)

// ArchiveFailure is an object of the copy that failed: its key and why.
type ArchiveFailure struct {
	Key  string
	Kind ArchiveFailureKind
}

// EvidenceReport is the report of schema judge-evidence/1. Every value in it is a value of a
// form of the evidence or the projector's own word: it holds no reason text, person data,
// request path or query, header, body or credential.
type EvidenceReport struct {
	Schema string `json:"schema"`
	Exit   int    `json:"exit"`
	// ExitRule is which exit wins where several apply, and why.
	ExitRule string    `json:"exit_rule"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Lookback string    `json:"lookback"`
	Padding  string    `json:"padding"`
	// ClassificationSHA256 is the SHA-256, in hex, of the classification file's bytes.
	ClassificationSHA256 string `json:"classification_sha256"`
	// Identities is each distinct policy identity the selected records carry, in revision order.
	Identities   []PolicyIdentity      `json:"identities"`
	Grants       []EvidenceGrant       `json:"grants"`
	Calls        []EvidenceCall        `json:"calls"`
	Incarnations []IncarnationCoverage `json:"incarnations"`
	Generations  []GenerationCoverage  `json:"generations"`
	Findings     []EvidenceFinding     `json:"findings"`
	// Gaps is the missing evidence.
	Gaps []EvidenceGap `json:"gaps"`
	// Refusal is the input outside its form, for exit 3.
	Refusal *EvidenceRefusal `json:"refusal,omitempty"`
	// Usage is what was used wrong, for exit 4.
	Usage string `json:"usage,omitempty"`
}

// EvidenceGrant is one judged grant the report selected, or an anchor: an older judged grant a
// selected call or release names, reported with its grant record alone.
type EvidenceGrant struct {
	GrantID    string    `json:"grant_id"`
	RequestID  string    `json:"request_id"`
	Generation string    `json:"generation"`
	Cursor     string    `json:"cursor"`
	At         time.Time `json:"at"`
	Anchor     bool      `json:"anchor"`
	// PolicyRevision is the policy_revision of the grant's request.granted detail.
	PolicyRevision string         `json:"policy_revision"`
	Record         *GrantEvidence `json:"record"`
}

// EvidenceCall is one call record in the window: its grant, its name and that name's decided_by,
// its policy revision, its allow row and that row's class ("" for no row, or one the
// classification does not hold), its resolved_resource, whether that is one of its grant's
// target_resources, its outcome and its code.
type EvidenceCall struct {
	Entry            int         `json:"entry"`
	Time             time.Time   `json:"time"`
	Line             string      `json:"line"`
	Incarnation      string      `json:"incarnation"`
	Seq              int64       `json:"seq"`
	GrantID          string      `json:"grant_id"`
	Name             string      `json:"name"`
	DecidedBy        DecidedBy   `json:"decided_by,omitempty"`
	PolicyRevision   string      `json:"policy_revision"`
	Allow            *AllowRow   `json:"allow,omitempty"`
	Class            string      `json:"class,omitempty"`
	TargetKind       string      `json:"target_kind,omitempty"`
	ResolvedResource string      `json:"resolved_resource,omitempty"`
	OnTarget         bool        `json:"on_target"`
	Outcome          CallOutcome `json:"outcome"`
	Code             string      `json:"code,omitempty"`
}

// IncarnationCoverage is what the log shows of one broker process: its start and stop lines, the
// seqs its lines account for from the first to the last, how many are missing, and whether a
// line covers each edge of the window.
type IncarnationCoverage struct {
	Incarnation string `json:"incarnation"`
	Start       bool   `json:"start"`
	Stop        bool   `json:"stop"`
	FirstSeq    int64  `json:"first_seq"`
	LastSeq     int64  `json:"last_seq"`
	Calls       int    `json:"calls"`
	Missing     int64  `json:"missing"`
	CoversFrom  bool   `json:"covers_from"`
	CoversTo    bool   `json:"covers_to"`
}

// GenerationCoverage is what the projector read of one generation listing.txt names: its fences
// (position texts, "" for none), whether it selects rows at all, its listed and copied indexes,
// and whether the chain of its indexes is whole from the lookback's fence to its horizon.
type GenerationCoverage struct {
	Generation string     `json:"generation"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
	Sealed     bool       `json:"sealed"`
	Selects    bool       `json:"selects"`
	Lower      string     `json:"lower_fence,omitempty"`
	Upper      string     `json:"upper_fence,omitempty"`
	Lookback   string     `json:"lookback_fence,omitempty"`
	Indexes    int        `json:"indexes"`
	Copied     int        `json:"copied"`
	Complete   bool       `json:"complete"`
}

// EvidenceRule is the rule a finding or a gap breaks.
type EvidenceRule string

// The findings (exit 1).
const (
	RuleOffTarget               EvidenceRule = "off its target"
	RuleNoAllowRow              EvidenceRule = "no allow row"
	RuleRowClass                EvidenceRule = "row of a class"
	RuleRowNotClassified        EvidenceRule = "row not classified"
	RuleIdentityNotClassified   EvidenceRule = "identity not classified"
	RuleIdentityNotRevisionLine EvidenceRule = "identity not its revision line's"
	RuleNameNotGrants           EvidenceRule = "name not its grant's"
	RuleFingerprintNotGrants    EvidenceRule = "fingerprint not its grant's"
	RuleTargetNotGrants         EvidenceRule = "target not its grant's"
	RuleNoGrantRecord           EvidenceRule = "no grant record"
	RuleGrantRevisionNotGrants  EvidenceRule = "grant revision not its grant's"
	RuleGrantRevisionAfterCall  EvidenceRule = "grant revision after the call's"
	RulePolicyRevisionNotDetail EvidenceRule = "policy revision not its detail's"
	RuleNoTargetKind            EvidenceRule = "no target kind"
	RulePermissionsUnclassified EvidenceRule = "permissions not classified"
	RulePermissionClass         EvidenceRule = "permission of a class"
)

// The gaps (exit 2).
const (
	RuleMissingSeq           EvidenceRule = "missing seq"
	RuleNoLineAtFrom         EvidenceRule = "no line at or before from"
	RuleNoLineAtTo           EvidenceRule = "no line at or after to"
	RuleIncarnationNoLine    EvidenceRule = "incarnation with no line"
	RuleReleaseNoIncarnation EvidenceRule = "no release names the incarnation"
	RuleLineNoMember         EvidenceRule = "line with no member"
	RuleGrantNoMember        EvidenceRule = "grant record with no member"
	RuleGrantNotInCopy       EvidenceRule = "grant record not in the copy"
	RuleObjectFailed         EvidenceRule = "object failed"
	RuleChainBreak           EvidenceRule = "break in the chain"
	RuleNoLowerFence         EvidenceRule = "no lower fence"
	RuleNoUpperFence         EvidenceRule = "no upper fence"
	RuleNoHorizonAtTo        EvidenceRule = "no horizon line at or after to"
)

// EvidenceFinding is one finding: the rule, and what it is about. A finding about a name names
// that name's decided_by.
type EvidenceFinding struct {
	Rule       EvidenceRule `json:"rule"`
	GrantID    string       `json:"grant_id,omitempty"`
	Name       string       `json:"name,omitempty"`
	DecidedBy  DecidedBy    `json:"decided_by,omitempty"`
	Entry      *int         `json:"entry,omitempty"`
	Resource   string       `json:"resource,omitempty"`
	Revision   string       `json:"revision,omitempty"`
	Generation string       `json:"generation,omitempty"`
	Cursor     string       `json:"cursor,omitempty"`
}

// EvidenceGap is one piece of missing evidence: the rule, and where it is.
type EvidenceGap struct {
	Rule        EvidenceRule       `json:"rule"`
	Incarnation string             `json:"incarnation,omitempty"`
	Seq         int64              `json:"seq,omitempty"`
	Generation  string             `json:"generation,omitempty"`
	Cursor      string             `json:"cursor,omitempty"`
	Key         string             `json:"key,omitempty"`
	Kind        ArchiveFailureKind `json:"kind,omitempty"`
	GrantID     string             `json:"grant_id,omitempty"`
	Entry       *int               `json:"entry,omitempty"`
}

// EvidenceRefusal is an input outside its form: the record, the member's path and what is wrong
// (EvidenceFormError), never a value.
type EvidenceRefusal struct {
	Record string `json:"record"`
	Path   string `json:"path,omitempty"`
	Code   string `json:"code"`
}

// targetExceptions are R12's two exceptions, by their own names: a judged name of either with no
// target kind is no finding. A profile of either source is no exception.
var targetExceptions = map[string]bool{"AIRLOCK_JUDGE_PROBE": true, "DATADOG_DISPATCH_RUM_READ": true}

// ProjectEvidence checks the evidence of the judged grants in the window and answers its report.
// It reads the classification, the archive copy and the log entries, and stops at the first of
// them outside its form (exit 3). It selects by the window (R13, "The window"): each call record
// whose log time is in [From, To]; each release and each judged grant whose cursor is above the
// lower fence of From and at or below the upper fence, per generation, from the horizon lines;
// and, as anchors, each older judged grant a selected call or release names, with its grant
// record alone. It classes every call under a judged grant, whoever decided its name, and judges
// only what it selects. The error is a read of the --calls file that failed, which is no exit of
// the report.
func ProjectEvidence(in EvidenceInput) (EvidenceReport, error) {
	report := EvidenceReport{Schema: EvidenceReportSchema, ExitRule: evidenceExitRule, From: in.From.UTC(), To: in.To.UTC(),
		Lookback: in.Lookback.String(), Padding: in.Padding.String(), Identities: []PolicyIdentity{}, Grants: []EvidenceGrant{},
		Calls: []EvidenceCall{}, Incarnations: []IncarnationCoverage{}, Generations: []GenerationCoverage{},
		Findings: []EvidenceFinding{}, Gaps: []EvidenceGap{}}
	if usage := in.usage(); usage != "" {
		report.Exit, report.Usage = EvidenceUsage, usage
		return report, nil
	}
	sum := sha256.Sum256(in.Classes)
	report.ClassificationSHA256 = hex.EncodeToString(sum[:])
	refuse := func(err *EvidenceFormError) (EvidenceReport, error) {
		report.Exit, report.Refusal = EvidenceForm, &EvidenceRefusal{Record: err.Record, Path: err.Path, Code: err.Code}
		return report, nil
	}
	classes, form := readEvidenceClasses(in.Classes)
	if form != nil {
		return refuse(form)
	}
	if in.Archive.Listing != nil {
		return refuse(in.Archive.Listing)
	}
	for _, index := range in.Archive.Indexes {
		if index.Refused != nil {
			return refuse(index.Refused)
		}
		for _, row := range index.Rows {
			if form := row.uncorrelated(); form != nil {
				return refuse(form)
			}
		}
	}
	p := newProjection(in, classes, &report)
	if err := ReadEvidenceEntries(in.Calls, p.readEntry); err != nil {
		if errors.As(err, &form) {
			return refuse(form)
		}
		return EvidenceReport{}, err
	}
	p.run()
	return report, nil
}

// usage is what in uses wrong, "" for nothing.
func (in EvidenceInput) usage() string {
	switch {
	case in.From.IsZero() || in.To.IsZero():
		return "the window needs --from and --to"
	case in.From.After(in.To):
		return "--from is after --to"
	case in.Lookback < 0:
		return "--lookback is negative"
	case in.Padding < 0:
		return "--padding is negative"
	case in.Calls == nil:
		return "no --calls file"
	}
	return ""
}

// projection is one run of the projector over its inputs.
type projection struct {
	in     EvidenceInput
	report *EvidenceReport
	// classified is each classified revision's identity, and scopes each classified name.
	classified map[string]PolicyIdentity
	scopes     map[string]*classScope

	// The log: each call and refusal line in the file's order, each process's lines, each
	// revision's policy revision lines and each generation's horizon lines.
	lines         []EvidenceEntry
	incarnations  map[string]*incarnationLog
	revisionLines map[string][]PolicyIdentity
	horizons      map[SourceGeneration][]horizonAt

	// The archive: each generation the listing names, each request.granted row by its grant,
	// what the request.judged rows of each request show, and each grant.used row by its grant.
	generations []*generationCopy
	byID        map[SourceGeneration]*generationCopy
	grantRows   map[string]*ArchiveRow
	provenance  map[string]provenance
	releaseRows map[string][]*ArchiveRow
	// covered is whether the copy covers the lookback: every generation has its lookback's fence
	// and the chain of its indexes is whole from there.
	covered bool

	reported   map[string]*reportedGrant
	grantGaps  map[string]bool
	identities map[PolicyIdentity]struct{}
}

// horizonAt is one horizon line and the time it was written.
type horizonAt struct {
	at   time.Time
	line HorizonLine
}

// incarnationLog is what the log holds of one broker process.
type incarnationLog struct {
	id          string
	start, stop bool
	// lines is the time and the seq of each of its lines: a call record's own seq, a process
	// line's last seq.
	lines []seqAt
	calls []int64
}

type seqAt struct {
	at  time.Time
	seq int64
}

// generationCopy is one generation of the archive: the indexes the listing names of it, its
// horizon lines, and its fences once the window is read.
type generationCopy struct {
	id       SourceGeneration
	indexes  []*ArchiveIndex
	horizons []horizonAt
	selects  bool
	lower    Cursor
	upper    Cursor
	coverage GenerationCoverage
}

// provenance is what the request.judged rows of a request show: no applied judge grant, a judge
// grant whose application is unknown, or one the broker applied.
type provenance uint8

const (
	provenanceNone provenance = iota
	provenanceUnknown
	provenanceApplied
)

// reportedGrant is a judged grant of the report and its names.
type reportedGrant struct {
	row    *ArchiveRow
	record *GrantEvidence
	anchor bool
	names  map[string]*NameEvidence
}

func newProjection(in EvidenceInput, classes *evidenceClasses, report *EvidenceReport) *projection {
	p := &projection{in: in, report: report, classified: map[string]PolicyIdentity{}, scopes: map[string]*classScope{},
		incarnations: map[string]*incarnationLog{}, revisionLines: map[string][]PolicyIdentity{},
		horizons: map[SourceGeneration][]horizonAt{}, byID: map[SourceGeneration]*generationCopy{},
		grantRows: map[string]*ArchiveRow{}, provenance: map[string]provenance{}, releaseRows: map[string][]*ArchiveRow{},
		reported: map[string]*reportedGrant{}, grantGaps: map[string]bool{}, identities: map[PolicyIdentity]struct{}{}}
	for _, revision := range classes.Revisions {
		p.classified[revision.Revision] = revision.identity()
	}
	for i := range classes.Scopes {
		p.scopes[classes.Scopes[i].Name] = &classes.Scopes[i]
	}
	for i := range in.Archive.Indexes {
		index := &in.Archive.Indexes[i]
		g := p.byID[index.Start.Generation]
		if g == nil {
			g = &generationCopy{id: index.Start.Generation}
			p.byID[g.id] = g
			p.generations = append(p.generations, g)
		}
		g.indexes = append(g.indexes, index)
		if index.Failed != nil {
			continue
		}
		for j := range index.Rows {
			p.readRow(&index.Rows[j])
		}
	}
	slices.SortFunc(p.generations, func(a, b *generationCopy) int { return GenerationStart(a.id).Compare(GenerationStart(b.id)) })
	for _, g := range p.generations {
		slices.SortStableFunc(g.indexes, func(a, b *ArchiveIndex) int { return a.Start.Compare(b.Start) })
	}
	return p
}

// readRow indexes one verified row of the copy.
func (p *projection) readRow(row *ArchiveRow) {
	e := row.Evidence
	switch e.Kind {
	case KindRequestGranted:
		if _, held := p.grantRows[e.GrantID]; !held && e.GrantID != "" {
			p.grantRows[e.GrantID] = row
		}
	case KindRequestJudged:
		if e.Judged == nil || !slices.ContainsFunc(e.Judged.Calls, func(c JudgedCallVerdict) bool { return c.Verdict == CallGranted }) {
			return
		}
		switch e.Judged.Applied {
		case AppliedTrue:
			p.provenance[e.RequestID] = provenanceApplied
		case AppliedUnknown:
			p.provenance[e.RequestID] = max(p.provenance[e.RequestID], provenanceUnknown)
		}
	case KindGrantUsed:
		p.releaseRows[e.GrantID] = append(p.releaseRows[e.GrantID], row)
	}
}

// readEntry indexes one log entry.
func (p *projection) readEntry(e EvidenceEntry) error {
	switch e.Line {
	case LineCall, LineRefusal:
		p.lines = append(p.lines, e)
		if e.Call != nil {
			log := p.incarnation(e.Call.Incarnation)
			log.lines = append(log.lines, seqAt{e.Time, e.Call.Seq})
			log.calls = append(log.calls, e.Call.Seq)
		}
	case LineStart, LineMark, LineStop:
		log := p.incarnation(e.Process.Incarnation)
		log.lines = append(log.lines, seqAt{e.Time, e.Process.Seq})
		log.start = log.start || e.Line == LineStart
		log.stop = log.stop || e.Line == LineStop
	case LinePolicyRevision:
		p.revisionLines[e.Revision.Revision] = append(p.revisionLines[e.Revision.Revision], *e.Revision)
	case LineHorizon:
		p.horizons[e.Horizon.Generation] = append(p.horizons[e.Horizon.Generation], horizonAt{e.Time, *e.Horizon})
	}
	return nil
}

func (p *projection) incarnation(id string) *incarnationLog {
	log := p.incarnations[id]
	if log == nil {
		log = &incarnationLog{id: id}
		p.incarnations[id] = log
	}
	return log
}

// run checks the evidence read and fills the report.
func (p *projection) run() {
	p.readWindow()
	p.selectGrants()
	releases := p.selectReleases()
	p.checkCalls()
	for _, grant := range p.sortedGrants() {
		p.checkGrant(grant)
	}
	for _, release := range releases {
		p.checkRelease(release)
	}
	p.checkIncarnations(releases)
	for identity := range p.identities {
		p.report.Identities = append(p.report.Identities, identity)
	}
	slices.SortFunc(p.report.Identities, compareIdentities)
	switch {
	case len(p.report.Findings) > 0:
		p.report.Exit = EvidenceFindings
	case len(p.report.Gaps) > 0:
		p.report.Exit = EvidenceMissing
	default:
		p.report.Exit = EvidenceComplete
	}
}

// readWindow finds each generation's fences and checks the chain of its indexes (R13, the window).
func (p *projection) readWindow() {
	from, to, pad := p.in.From, p.in.To, p.in.Padding
	lookFrom := from.Add(-p.in.Lookback)
	// covered holds only where some generation's chain is whole from its lookback's fence: a copy
	// of no such generation, an empty one among them, covers no lookback.
	p.covered = true
	covering := false
	for _, g := range p.generations {
		g.horizons = p.horizons[g.id]
		g.coverage = GenerationCoverage{Generation: g.id.String(), Indexes: len(g.indexes)}
		if len(g.horizons) > 0 {
			at := g.horizons[0].line.CreatedAt
			g.coverage.CreatedAt = &at
		}
		g.coverage.Sealed = slices.ContainsFunc(g.horizons, func(h horizonAt) bool { return h.line.Sealed })
		sealed, isSealed := g.sealedLine()
		switch {
		case isSealed && sealed.at.Before(lookFrom.Add(-pad)):
			// Sealed before the lookback: it holds no row the window or its anchors need.
			g.coverage.Complete = true
			p.report.Generations = append(p.report.Generations, g.coverage)
			continue
		case isSealed && sealed.at.Before(from.Add(-pad)):
			// Sealed before the window: it holds no selected row, and its rows above the
			// lookback's fence are the anchors it may hold, to its end.
		default:
			lower, hasLower := g.lowerFence(from, pad)
			upper, hasUpper := g.upperFence(to, pad)
			if !hasLower {
				p.gap(EvidenceGap{Rule: RuleNoLowerFence, Generation: g.id.String()})
			}
			if !hasUpper {
				p.gap(EvidenceGap{Rule: RuleNoUpperFence, Generation: g.id.String()})
			}
			if !slices.ContainsFunc(g.horizons, func(h horizonAt) bool { return !h.at.Before(to) }) {
				p.gap(EvidenceGap{Rule: RuleNoHorizonAtTo, Generation: g.id.String()})
			}
			if hasLower && hasUpper {
				g.selects, g.lower, g.upper = true, lower, upper
				g.coverage.Selects, g.coverage.Lower, g.coverage.Upper = true, lower.Position(), upper.Position()
			}
		}
		if p.checkChain(g, lookFrom) {
			covering = true
		} else {
			p.covered = false
		}
		p.report.Generations = append(p.report.Generations, g.coverage)
	}
	p.covered = p.covered && covering
}

// sealedLine is the generation's earliest sealed horizon line, regardless of the log's order.
func (g *generationCopy) sealedLine() (horizonAt, bool) {
	var first horizonAt
	found := false
	for _, h := range g.horizons {
		if h.line.Sealed && (!found || h.at.Before(first.at)) {
			first, found = h, true
		}
	}
	return first, found
}

// start is the generation's start as a fence: the first position of its rows with a transaction
// cursor, after the initial generation's legacy rows, which no other generation holds.
func (g *generationCopy) start() Cursor {
	return Cursor{Generation: g.id, Phase: CursorXact}
}

// lowerFence is the lower fence of x: the generation's start where a horizon line of it names a
// created_at at or after x minus pad; else the cursor of the newest horizon line written at or
// before x whose complete_through is at or after x minus pad; else none.
func (g *generationCopy) lowerFence(x time.Time, pad time.Duration) (Cursor, bool) {
	floor := x.Add(-pad)
	if slices.ContainsFunc(g.horizons, func(h horizonAt) bool { return !h.line.CreatedAt.Before(floor) }) {
		return g.start(), true
	}
	var best *horizonAt
	for i := range g.horizons {
		h := &g.horizons[i]
		if h.at.After(x) || h.line.CompleteThrough.Before(floor) {
			continue
		}
		if best == nil || h.at.After(best.at) || h.at.Equal(best.at) && h.line.Cursor.Compare(best.line.Cursor) > 0 {
			best = h
		}
	}
	if best == nil {
		return Cursor{}, false
	}
	return best.line.Cursor, true
}

// upperFence is the upper fence of to: the cursor of the oldest horizon line written at or
// before to plus pad whose complete_through is at or after to, or that is sealed, whose cursor
// ends the generation; else none. A sealed line is a bound because the exporter writes it only
// after the rotation committed; the rotation's sealed_at is none.
func (g *generationCopy) upperFence(to time.Time, pad time.Duration) (Cursor, bool) {
	by := to.Add(pad)
	var best *horizonAt
	for i := range g.horizons {
		h := &g.horizons[i]
		if h.at.After(by) || !h.line.Sealed && h.line.CompleteThrough.Before(to) {
			continue
		}
		if best == nil || h.at.Before(best.at) || h.at.Equal(best.at) && h.line.Cursor.Compare(best.line.Cursor) < 0 {
			best = h
		}
	}
	if best == nil {
		return Cursor{}, false
	}
	return best.line.Cursor, true
}

// checkChain checks that the copy holds the chain of the generation's indexes: from the index
// that holds the first cursor above the lookback's fence (the lower fence of from minus the
// lookback; with none, the window's lower fence; with neither, the first index the copy holds) to
// the cursor of its horizon (its upper fence, its end for a generation sealed before the window,
// else its newest horizon line's cursor), each index listed, read whole and starting where the
// one before it ends. It reports each object that failed and each break, and answers whether the
// copy covers the generation's lookback.
func (p *projection) checkChain(g *generationCopy, lookFrom time.Time) bool {
	fence, covered := g.lowerFence(lookFrom, p.in.Padding)
	if covered {
		g.coverage.Lookback = fence.Position()
	}
	hasFence := covered
	if !hasFence && g.selects {
		fence, hasFence = g.lower, true
	}
	var target Cursor
	hasTarget := true
	switch sealed, isSealed := g.sealedLine(); {
	case g.selects:
		target = g.upper
	case isSealed:
		target = sealed.line.Cursor
	case len(g.horizons) > 0:
		target = slices.MaxFunc(g.horizons, func(a, b horizonAt) int { return a.line.Cursor.Compare(b.line.Cursor) }).line.Cursor
	default:
		hasTarget = false
	}
	if hasFence && hasTarget && target.Compare(fence) <= 0 {
		g.coverage.Complete = true
		return covered
	}
	first := -1
	if hasFence {
		for i, index := range g.indexes {
			if index.Start.Compare(fence) <= 0 {
				first = i
			}
		}
		if first < 0 {
			p.gap(EvidenceGap{Rule: RuleChainBreak, Generation: g.id.String(), Cursor: fence.Position()})
			return false
		}
	} else {
		first = slices.IndexFunc(g.indexes, func(index *ArchiveIndex) bool { return index.Failed == nil })
		if first < 0 {
			first = 0
		}
	}
	whole, reached := true, false
	var end *Cursor
	for _, index := range g.indexes[first:] {
		if index.Failed != nil {
			p.gap(EvidenceGap{Rule: RuleObjectFailed, Generation: g.id.String(), Cursor: index.Start.Position(),
				Key: index.Failed.Key, Kind: index.Failed.Kind})
			whole, end = false, nil
			continue
		}
		g.coverage.Copied++
		if end != nil && index.Start != *end {
			p.gap(EvidenceGap{Rule: RuleChainBreak, Generation: g.id.String(), Cursor: end.Position()})
			whole = false
		}
		end = &index.End
		if hasTarget && index.End.Compare(target) >= 0 {
			reached = true
			break
		}
	}
	if hasTarget && !reached && whole {
		at := fence
		if end != nil {
			at = *end
		}
		p.gap(EvidenceGap{Rule: RuleChainBreak, Generation: g.id.String(), Cursor: at.Position()})
		whole = false
	}
	g.coverage.Complete = whole && (reached || !hasTarget)
	return covered && g.coverage.Complete
}

// selected reports whether a row at c is in the window: above its generation's lower fence of
// --from and at or below its upper fence.
func (p *projection) selected(c Cursor) bool {
	g := p.byID[c.Generation]
	return g != nil && g.selects && c.Compare(g.lower) > 0 && c.Compare(g.upper) <= 0
}

// judged reports what the archive shows of the grant of row, its request.granted row: judged
// (its detail holds judge_evidence, or a request.judged row of its request records a judge's grant
// the broker applied), a judge grant whose application is unknown, or not judged.
func (p *projection) judged(row *ArchiveRow) provenance {
	if record := row.record(); record != nil {
		return provenanceApplied
	}
	return p.provenance[row.Evidence.RequestID]
}

// record is the grant record of a request.granted row, nil for one with none.
func (row *ArchiveRow) record() *GrantEvidence {
	if row.Evidence.Granted == nil {
		return nil
	}
	return row.Evidence.Granted.Evidence
}

// uncorrelated is the member of a request.granted row's grant record that names another grant or
// request than the verified row's own, an input outside its form (exit 3), and nil for a row whose
// record names its own or that holds none: no call joins a record by an id the row does not hold.
func (row *ArchiveRow) uncorrelated() *EvidenceFormError {
	record := row.record()
	if row.Evidence.Kind != KindRequestGranted || record == nil {
		return nil
	}
	refuse := func(member string) *EvidenceFormError {
		return &EvidenceFormError{Record: string(KindRequestGranted), Path: "detail.judge_evidence." + member, Code: "not its row's"}
	}
	switch {
	case record.GrantID != row.Evidence.GrantID:
		return refuse("grant_id")
	case record.RequestID != row.Evidence.RequestID:
		return refuse("request_id")
	}
	return nil
}

// selectGrants reports each judged grant in the window; a judged one whose request.granted event
// holds no judge_evidence is missing evidence.
func (p *projection) selectGrants() {
	for _, g := range p.generations {
		for _, index := range g.indexes {
			if index.Failed != nil {
				continue
			}
			for i := range index.Rows {
				row := &index.Rows[i]
				if row.Evidence.Kind != KindRequestGranted || !p.selected(row.Cursor) || p.judged(row) != provenanceApplied {
					continue
				}
				p.reportGrant(row, false)
			}
		}
	}
}

// reportGrant reports the judged grant of row, an anchor where it is not selected itself; a
// judged grant with no record is missing evidence, reported once.
func (p *projection) reportGrant(row *ArchiveRow, anchor bool) *reportedGrant {
	if grant, held := p.reported[row.Evidence.GrantID]; held {
		return grant
	}
	record := row.record()
	if record == nil {
		if !p.grantGaps[row.Evidence.GrantID] {
			p.grantGaps[row.Evidence.GrantID] = true
			p.gap(EvidenceGap{Rule: RuleGrantNoMember, GrantID: row.Evidence.GrantID, Generation: row.Cursor.Generation.String(),
				Cursor: row.Cursor.Position()})
		}
		return nil
	}
	grant := &reportedGrant{row: row, record: record, anchor: anchor, names: make(map[string]*NameEvidence, len(record.Names))}
	for i := range record.Names {
		grant.names[record.Names[i].Name] = &record.Names[i]
	}
	p.reported[row.Evidence.GrantID] = grant
	return grant
}

// sortedGrants is each reported grant in cursor order.
func (p *projection) sortedGrants() []*reportedGrant {
	grants := make([]*reportedGrant, 0, len(p.reported))
	for _, grant := range p.reported {
		grants = append(grants, grant)
	}
	slices.SortFunc(grants, func(a, b *reportedGrant) int { return a.row.Cursor.Compare(b.row.Cursor) })
	return grants
}

// selectReleases is each grant.used row in the window, in cursor order, but for a grant the
// archive shows as not judged: a release whose grant record the copy lacks is kept, since its
// incarnation must still have its lines. The judged grant each names is reported, an anchor
// where it is older.
func (p *projection) selectReleases() []*ArchiveRow {
	var releases []*ArchiveRow
	for _, rows := range p.releaseRows {
		for _, row := range rows {
			grant := p.grantRows[row.Evidence.GrantID]
			if p.selected(row.Cursor) && (grant == nil || p.judged(grant) != provenanceNone) {
				releases = append(releases, row)
			}
		}
	}
	slices.SortFunc(releases, func(a, b *ArchiveRow) int { return a.Cursor.Compare(b.Cursor) })
	for _, release := range releases {
		if row := p.grantRows[release.Evidence.GrantID]; row != nil && p.judged(row) == provenanceApplied {
			p.reportGrant(row, !p.selected(row.Cursor))
		}
	}
	return releases
}

// checkCalls reports and classes each call record whose log time is in the window, and holds
// each line with no member to its grant: skipped only where the archive shows the grant as not
// judged.
func (p *projection) checkCalls() {
	for i := range p.lines {
		e := &p.lines[i]
		if e.Time.Before(p.in.From) || e.Time.After(p.in.To) {
			continue
		}
		entry := e.Index
		if e.Call == nil {
			if row := p.grantRows[e.Grant]; row != nil && p.judged(row) == provenanceNone {
				continue
			}
			p.gap(EvidenceGap{Rule: RuleLineNoMember, GrantID: e.Grant, Entry: &entry})
			continue
		}
		p.checkCall(e)
	}
}

// checkCall reports and classes one call record.
func (p *projection) checkCall(e *EvidenceEntry) {
	c := e.Call
	entry := e.Index
	call := EvidenceCall{Entry: entry, Time: e.Time.UTC(), Line: "call", Incarnation: c.Incarnation, Seq: c.Seq, GrantID: c.GrantID,
		Name: c.Name, PolicyRevision: c.Policy.Revision, Allow: c.Allow, TargetKind: c.TargetKind, ResolvedResource: c.ResolvedResource,
		Outcome: c.Outcome, Code: c.Code}
	if e.Line == LineRefusal {
		call.Line = "refusal"
	}
	finding := func(rule EvidenceRule) EvidenceFinding {
		return EvidenceFinding{Rule: rule, GrantID: c.GrantID, Name: c.Name, DecidedBy: call.DecidedBy, Entry: &entry, Revision: c.Policy.Revision}
	}
	p.identities[c.Policy] = struct{}{}

	var grant *reportedGrant
	var name *NameEvidence
	switch row := p.grantRows[c.GrantID]; {
	case row == nil && p.covered:
		p.find(finding(RuleNoGrantRecord))
	case row == nil:
		p.gap(EvidenceGap{Rule: RuleGrantNotInCopy, GrantID: c.GrantID, Entry: &entry})
	default:
		grant = p.reportGrant(row, !p.selected(row.Cursor))
	}
	if grant != nil {
		name = grant.names[c.Name]
		if name == nil {
			p.find(finding(RuleNameNotGrants))
		} else {
			call.DecidedBy = name.DecidedBy
		}
	}
	if name != nil {
		if c.Fingerprint != name.Fingerprint {
			p.find(finding(RuleFingerprintNotGrants))
		}
		if c.TargetKind != name.TargetKind || !slices.Equal(c.TargetResources, name.TargetResources) {
			p.find(finding(RuleTargetNotGrants))
		}
		call.OnTarget = name.TargetKind != "" && name.TargetResources.Holds(c.ResolvedResource)
	}
	if grant != nil {
		if c.GrantRevision != grant.record.Policy.Revision {
			p.find(finding(RuleGrantRevisionNotGrants))
		}
	}
	if decimalAfter(c.GrantRevision, c.Policy.Revision) {
		p.find(finding(RuleGrantRevisionAfterCall))
	}
	if !p.identityClassified(c.Policy) {
		p.find(finding(RuleIdentityNotClassified))
	}
	if !p.identityAsLogged(c.Policy) {
		p.find(finding(RuleIdentityNotRevisionLine))
	}
	if c.Allow != nil {
		if row := p.classifiedRow(c.Name, c.Fingerprint, *c.Allow); row == nil {
			p.find(finding(RuleRowNotClassified))
		} else if call.Class = row.Class; row.Class != ClassNone {
			p.find(finding(RuleRowClass))
		}
	}
	if mayHaveEffect(c.Outcome) {
		if c.Allow == nil {
			p.find(finding(RuleNoAllowRow))
		}
		if name != nil && name.TargetKind != "" && !confinedToTarget(name, c) {
			off := finding(RuleOffTarget)
			off.Resource = c.ResolvedResource
			p.find(off)
		}
		if !slices.ContainsFunc(p.releaseRows[c.GrantID], func(row *ArchiveRow) bool {
			return row.Evidence.Release != nil && row.Evidence.Release.Incarnation == c.Incarnation
		}) {
			p.gap(EvidenceGap{Rule: RuleReleaseNoIncarnation, Incarnation: c.Incarnation, GrantID: c.GrantID, Entry: &entry})
		}
	}
	p.report.Calls = append(p.report.Calls, call)
}

// confinedToTarget reports whether R12 admits the call under its name's target: a route its
// target kind confines, naming a resource among the target_resources, or one of the kind's
// routes that reaches no resource, naming none. RuleOffTarget is its negation; the report's
// on_target stays R13's membership of resolved_resource in target_resources alone.
func confinedToTarget(name *NameEvidence, call *CallEvidence) bool {
	reachesNone, known := proxyrules.ConfinedRouteReachesNone(name.TargetKind, call.ConfinedRoute)
	switch {
	case !known:
		return false
	case reachesNone:
		return call.ResolvedResource == ""
	default:
		return call.ResolvedResource != "" && name.TargetResources.Holds(call.ResolvedResource)
	}
}

// mayHaveEffect reports whether a call of outcome may have had an effect: forwarded, unknown or
// answered.
func mayHaveEffect(outcome CallOutcome) bool {
	return outcome == OutcomeForwarded || outcome == OutcomeUnknown || outcome == OutcomeAnswered
}

// checkGrant holds one reported grant's record to its detail, the classification and the
// revision lines, and each of its names with no target kind to R12's two exceptions.
func (p *projection) checkGrant(grant *reportedGrant) {
	record, row := grant.record, grant.row
	detailRevision := ""
	if row.Evidence.Granted != nil {
		detailRevision = row.Evidence.Granted.PolicyRevision
	}
	p.report.Grants = append(p.report.Grants, EvidenceGrant{GrantID: row.Evidence.GrantID, RequestID: row.Evidence.RequestID,
		Generation: row.Cursor.Generation.String(), Cursor: row.Cursor.Position(), At: row.At.UTC(), Anchor: grant.anchor,
		PolicyRevision: detailRevision, Record: record})
	p.identities[record.Policy] = struct{}{}
	finding := func(rule EvidenceRule) EvidenceFinding {
		return EvidenceFinding{Rule: rule, GrantID: record.GrantID, Revision: record.Policy.Revision,
			Generation: row.Cursor.Generation.String(), Cursor: row.Cursor.Position()}
	}
	if record.Policy.Revision != detailRevision {
		p.find(finding(RulePolicyRevisionNotDetail))
	}
	if !p.identityClassified(record.Policy) {
		p.find(finding(RuleIdentityNotClassified))
	}
	if !p.identityAsLogged(record.Policy) {
		p.find(finding(RuleIdentityNotRevisionLine))
	}
	for _, name := range record.Names {
		if name.TargetKind == "" && !targetExceptions[name.Name] {
			f := finding(RuleNoTargetKind)
			f.Name, f.DecidedBy = name.Name, name.DecidedBy
			p.find(f)
		}
	}
}

// checkRelease holds a session's release of a judged grant, selected, to the classification: each
// released name's permissions for its fingerprint, or for an empty one the value_version the
// release read, all of class none.
func (p *projection) checkRelease(row *ArchiveRow) {
	grant := p.reported[row.Evidence.GrantID]
	release := row.Evidence.Release
	if grant == nil || release == nil || release.Airlock {
		return
	}
	for _, name := range grant.record.Names {
		if name.Delivery != DeliveryReleased {
			continue
		}
		f := EvidenceFinding{Rule: RulePermissionsUnclassified, GrantID: grant.record.GrantID, Name: name.Name, DecidedBy: name.DecidedBy,
			Generation: row.Cursor.Generation.String(), Cursor: row.Cursor.Position()}
		scope := p.scopes[name.Name]
		held := scope != nil && len(scope.Permissions) > 0
		if held && name.Fingerprint != "" {
			held = slices.Contains(scope.Fingerprints, name.Fingerprint)
		} else if held {
			i := slices.IndexFunc(release.Values, func(v ReleasedValue) bool { return v.Name == name.Name })
			held = i >= 0 && slices.Contains(scope.ValueVersions, release.Values[i].ValueVersion)
		}
		switch {
		case !held:
			p.find(f)
		case slices.ContainsFunc(scope.Permissions, func(perm classPermission) bool { return perm.Class != ClassNone }):
			f.Rule = RulePermissionClass
			p.find(f)
		}
	}
}

// checkIncarnations reports each process's coverage: a seq its lines do not account for, and an
// edge of the window no line of it covers where it has no start or stop line; and each
// incarnation a selected release names that has no line.
func (p *projection) checkIncarnations(releases []*ArchiveRow) {
	ids := make([]string, 0, len(p.incarnations))
	for id := range p.incarnations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		log := p.incarnations[id]
		coverage := IncarnationCoverage{Incarnation: id, Start: log.start, Stop: log.stop, Calls: len(log.calls)}
		first := int64(0)
		if !log.start {
			first = slices.MinFunc(log.lines, func(a, b seqAt) int { return cmp.Compare(a.seq, b.seq) }).seq
		}
		last := slices.MaxFunc(log.lines, func(a, b seqAt) int { return cmp.Compare(a.seq, b.seq) }).seq
		coverage.FirstSeq, coverage.LastSeq = first, last
		slices.Sort(log.calls)
		calls := slices.Compact(log.calls)
		previous, held := first, int64(0)
		missing := int64(0)
		for _, seq := range calls {
			if seq <= first || seq > last {
				continue
			}
			if seq-previous > 1 && missing == 0 {
				missing = previous + 1
			}
			previous = seq
			held++
		}
		if previous < last && missing == 0 {
			missing = previous + 1
		}
		coverage.Missing = last - first - held
		if missing > 0 {
			p.gap(EvidenceGap{Rule: RuleMissingSeq, Incarnation: id, Seq: missing})
		}
		coverage.CoversFrom = log.start || slices.ContainsFunc(log.lines, func(l seqAt) bool { return !l.at.After(p.in.From) })
		coverage.CoversTo = log.stop || slices.ContainsFunc(log.lines, func(l seqAt) bool { return !l.at.Before(p.in.To) })
		if !coverage.CoversFrom {
			p.gap(EvidenceGap{Rule: RuleNoLineAtFrom, Incarnation: id})
		}
		if !coverage.CoversTo {
			p.gap(EvidenceGap{Rule: RuleNoLineAtTo, Incarnation: id})
		}
		p.report.Incarnations = append(p.report.Incarnations, coverage)
	}
	named := map[string]bool{}
	for _, release := range releases {
		if r := release.Evidence.Release; r != nil && r.Incarnation != "" && p.incarnations[r.Incarnation] == nil && !named[r.Incarnation] {
			named[r.Incarnation] = true
			p.gap(EvidenceGap{Rule: RuleIncarnationNoLine, Incarnation: r.Incarnation, GrantID: release.Evidence.GrantID})
		}
	}
}

// identityClassified reports whether the classification's entry for identity's revision equals
// it in each member: the broker's own strings, compared as they are.
func (p *projection) identityClassified(identity PolicyIdentity) bool {
	classified, held := p.classified[identity.Revision]
	return held && classified == identity
}

// identityAsLogged reports whether identity equals each broker: policy revision line of its
// revision the log holds; a revision with no line is no finding, and its records' identity stands.
func (p *projection) identityAsLogged(identity PolicyIdentity) bool {
	for _, logged := range p.revisionLines[identity.Revision] {
		if logged != identity {
			return false
		}
	}
	return true
}

// classifiedRow is the classification's row of name, for its fingerprint, that is the allow row
// as the profile states it; nil where the classification holds none.
func (p *projection) classifiedRow(name, fingerprint string, allow AllowRow) *classRow {
	scope := p.scopes[name]
	if scope == nil || !slices.Contains(scope.Fingerprints, fingerprint) {
		return nil
	}
	for i := range scope.Allow {
		row := &scope.Allow[i]
		if row.Method == allow.Method && row.Host == allow.Host && row.PathPrefix == allow.PathPrefix {
			return row
		}
	}
	return nil
}

func (p *projection) find(f EvidenceFinding) { p.report.Findings = append(p.report.Findings, f) }
func (p *projection) gap(g EvidenceGap)      { p.report.Gaps = append(p.report.Gaps, g) }

// decimalAfter reports whether a, a decimal in its form (no sign and no leading zero), is greater
// than b.
func decimalAfter(a, b string) bool {
	return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) > 0
}

// compareIdentities orders identities by revision, then by each other member.
func compareIdentities(a, b PolicyIdentity) int {
	return cmp.Or(cmp.Compare(len(a.Revision), len(b.Revision)), cmp.Compare(a.Revision, b.Revision),
		cmp.Compare(a.SnapshotDigest, b.SnapshotDigest), cmp.Compare(len(a.ProfileGeneration), len(b.ProfileGeneration)),
		cmp.Compare(a.ProfileGeneration, b.ProfileGeneration), cmp.Compare(a.ProfileFileDigest, b.ProfileFileDigest),
		cmp.Compare(a.ConfigurationDigest, b.ConfigurationDigest), cmp.Compare(a.DescriptorVersion, b.DescriptorVersion))
}
