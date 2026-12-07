package raw

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// CancelAct names an act that cancels workflow runs by the job that makes it: the workflow file
// its run is of and the job's key, and the name a cancellation policy knows the act by. Its job's
// own log names each run it decided to cancel.
type CancelAct struct {
	Name     string `json:"name"`
	Workflow string `json:"workflow"`
	Job      string `json:"job"`
}

// The acts whose job log names the runs they cancel. StartedAct is ci.yaml's cancel-started job
// and RemovalAct merge-group-removed.yaml's cancel-removed-group job; both run
// .github/scripts/cancel-started-act.sh, which prints merge-group-cancels.sh's decision lines.
// RemovalAct's workflow arrived with commit 2f88cf67c0 (#6266) on 2026-11-29, which deleted the
// workflow DequeuedAct's job is of: dequeued.yaml's cancel-dequeued job, on pull_request_target
// `dequeued`, whose step "Cancel the removed group's ci.yaml run" decided and cancelled a removed
// group's run inline. A run's workflow path names its act, so each act is known at the revisions
// that hold its workflow. GitHub's own concurrency cancel has no actor job: what names it is the
// cancelled job's check-run annotation (CancelDiagnostics).
var (
	StartedAct  = CancelAct{Name: "started_act", Workflow: ".github/workflows/ci.yaml", Job: "cancel-started"}
	RemovalAct  = CancelAct{Name: "removal_act", Workflow: ".github/workflows/merge-group-removed.yaml", Job: "cancel-removed-group"}
	DequeuedAct = CancelAct{Name: "dequeued_act", Workflow: ".github/workflows/dequeued.yaml", Job: "cancel-dequeued"}
	CancelActs  = []CancelAct{StartedAct, RemovalAct, DequeuedAct}
)

// CancelActOf is the act job makes, by its run's workflow path and the job's own name, which
// GitHub gives a job with no `name:` and no matrix, as every act's job is, as its key. Nothing
// of the runs the job may have cancelled enters.
func CancelActOf(run Run, job Job) (CancelAct, bool) {
	for _, act := range CancelActs {
		if run.Path == act.Workflow && job.RunID == run.ID && job.Name == act.Job {
			return act, true
		}
	}
	return CancelAct{}, false
}

// The kinds of line a CancelLog keeps: an act's decision to cancel a run, its call to cancel it
// (`cancel <id>`, which the removal act writes before each call, or one a decision implies),
// GitHub's acceptance of the call (`cancelled <id>`, which the removal act writes after it), and
// a refusal of a call.
const (
	CancelDecision = "decision"
	CancelCall     = "call"
	CancelAccepted = "accepted"
	CancelRefused  = "refused"
)

// CancelLine is one line of an actor job's log a CancelLog keeps: its one-based number in the
// whole log, its kind, the run it names, the HTTP status it names, and its text as the log holds
// it, timestamp included. A refusal names a run, a status or both; every other kind names its
// run and no status.
//
// An Inferred line is no line of the log: it is the call a decision line implies, where the act
// writes no line of its own for the call. StartedAct and DequeuedAct each make one force-cancel
// call for each decision, silently, writing a refusal's warning only when the call fails (the
// started act makes its calls after all its decisions, the dequeued act right after each); so
// each of their decisions is followed by an inferred call with the decision's number, run and
// text. An inferred call says the act made the call and not when; it observes no HTTP answer,
// and an absent refusal is no observed acceptance. RemovalAct writes its own `cancel <id>` line
// before each call, which is kept as it is.
type CancelLine struct {
	Number   int    `json:"line_number"`
	Kind     string `json:"kind"`
	Run      int64  `json:"run_id,omitempty"`
	Status   int    `json:"http_status,omitempty"`
	Text     string `json:"text"`
	Inferred bool   `json:"inferred,omitempty"`
}

// CancelLog is the only persisted part of an actor job's log: the lines of the allowlisted shapes
// (cancelShapes), from its first decision on, with the act the job makes (CancelActOf), never one
// read from the runs the lines name. Digest hashes the whole log as GitHub served it. A log GitHub
// has not has no digest, no line and the reason. It records evidence and decides nothing: which
// call stopped which run is the policy's to judge from these lines and the runs' own records.
type CancelLog struct {
	JobID       int64        `json:"job_id"`
	RunID       int64        `json:"run_id"`
	Attempt     int          `json:"run_attempt"`
	Act         CancelAct    `json:"act"`
	ReadAt      time.Time    `json:"read_at"`
	Digest      string       `json:"digest"`
	Lines       []CancelLine `json:"lines"`
	Unavailable string       `json:"unavailable,omitempty"`
}

// logLine is a line of a job log GitHub serves: its timestamp, then the text the step wrote,
// after the byte-order mark GitHub opens a log with.
var logLine = regexp.MustCompile(`^\x{FEFF}?[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?Z (.*)$`)

// credentialShape is a token GitHub mints, or a header that carries one. A line holding one is
// never kept, whatever its shape.
var credentialShape = regexp.MustCompile(`gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|(?i:bearer\s+\S|authorization\s*:)`)

// cancelShapes is the allowlist of an actor job's lines, after the timestamp. The started and
// removal acts' lines are as .github/scripts/merge-group-cancels.sh and cancel-started-act.sh
// write them (unchanged from 2026-11-07 to the head of 2026-12-07; the removal act's from its
// start on 2026-11-29): the two `cancel it` decisions are merge-group-cancels.sh's, to stderr, one
// for each run it cancels; the started act writes no call line and nothing on an accepted call,
// making one call for each decision (impliesCall), and a call it could not make warns; the
// removal act writes `cancel <id>` before each call and `cancelled <id>` once GitHub accepted it,
// else a 409's warning or another refusal's error. The dequeued act's lines are its step's own,
// as dequeued.yaml held them from 2026-11-07 until its deletion on 2026-11-29: a `force-cancel it`
// decision, after which it makes the call with no line of its own (impliesCall) and writes the
// same warning as the started act when the call fails; its decisions to cancel nothing, its reads'
// notices and errors and the runner's echo of its script are no shape here. gh's own line of a
// refused call names the HTTP status and no run. A run id is `run`, a status `status`.
var cancelShapes = []struct {
	kind        string
	pattern     *regexp.Regexp
	impliesCall bool
}{
	{CancelDecision, regexp.MustCompile(`^run (?P<run>[1-9][0-9]*) \([^()\s]+\) is a group of pull request [0-9]+ created at \S+, before this run's \S+, and is [a-z_]+, so it tests a tree that will not land: cancel it$`), true},
	{CancelDecision, regexp.MustCompile(`^run (?P<run>[1-9][0-9]*) \([^()\s]+\) tested [0-9a-f]{40} and is [a-z_]+, and neither read names the branch at that head \(first read: (?:gone|at [0-9a-f]{40}), second: (?:gone|at [0-9a-f]{40})\): the queue removed that group, so its run tests a tree that will not land: cancel it$`), false},
	{CancelDecision, regexp.MustCompile(`^run (?P<run>[1-9][0-9]*) is the ci\.yaml merge-group run of the group whose head is [0-9a-f]{40}, and it has not completed: force-cancel it$`), true},
	{CancelCall, regexp.MustCompile(`^cancel (?P<run>[1-9][0-9]*)$`), false},
	{CancelAccepted, regexp.MustCompile(`^cancelled (?P<run>[1-9][0-9]*)$`), false},
	{CancelRefused, regexp.MustCompile(`^##\[warning\]force-cancel of run (?P<run>[1-9][0-9]*) failed; it may have completed already$`), false},
	{CancelRefused, regexp.MustCompile(`^##\[warning\]force-cancel of run (?P<run>[1-9][0-9]*) was answered (?P<status>[1-5][0-9]{2}): the run completed between the list and the call$`), false},
	{CancelRefused, regexp.MustCompile(`^##\[error\]force-cancel of run (?P<run>[1-9][0-9]*) failed: .+?(?: \(HTTP (?P<status>[1-5][0-9]{2})\))?$`), false},
	{CancelRefused, regexp.MustCompile(`^gh: .+ \(HTTP (?P<status>[1-5][0-9]{2})\)$`), false},
}

// cancelLinesOf is what a CancelLog keeps of the line numbered number of an actor job's log:
// nothing where the line is of no allowlisted shape or holds a credential, else the line, and
// after a decision whose shape implies the act's call, that call, Inferred.
func cancelLinesOf(number int, line string) []CancelLine {
	stamped := logLine.FindStringSubmatch(line)
	if stamped == nil || credentialShape.MatchString(line) {
		return nil
	}
	for _, shape := range cancelShapes {
		match := shape.pattern.FindStringSubmatch(stamped[1])
		if match == nil {
			continue
		}
		kept := CancelLine{Number: number, Kind: shape.kind, Text: line}
		if i := shape.pattern.SubexpIndex("run"); i > 0 && match[i] != "" {
			run, err := strconv.ParseInt(match[i], 10, 64)
			if err != nil {
				return nil
			}
			kept.Run = run
		}
		if i := shape.pattern.SubexpIndex("status"); i > 0 && match[i] != "" {
			kept.Status, _ = strconv.Atoi(match[i])
		}
		if !shape.impliesCall {
			return []CancelLine{kept}
		}
		return []CancelLine{kept, {Number: number, Kind: CancelCall, Run: kept.Run, Text: line, Inferred: true}}
	}
	return nil
}

// FilterCancelLog keeps the lines of job's log, read from source, that cancelShapes allows, from
// the first decision on: before it the act has decided nothing, so a line of that shape there is
// another program's, such as gh's answer to the act's own run list. Every GitHub call the act
// makes after its decisions is a force-cancel.
func FilterCancelLog(job Job, act CancelAct, readAt time.Time, source io.Reader) (CancelLog, error) {
	out := CancelLog{JobID: job.ID, RunID: job.RunID, Attempt: job.Attempt, Act: act, ReadAt: readAt.UTC(), Lines: []CancelLine{}}
	digest, err := scanLog(source, func(number int, line string) {
		kept := cancelLinesOf(number, line)
		if len(kept) == 0 || len(out.Lines) == 0 && kept[0].Kind != CancelDecision {
			return
		}
		out.Lines = append(out.Lines, kept...)
	})
	if err != nil {
		return CancelLog{}, err
	}
	out.Digest = digest
	return out, nil
}

// ParseCancelLog decodes one persisted cancellation log strictly and validates it.
func ParseCancelLog(body []byte) (CancelLog, error) {
	var log CancelLog
	if err := decodeStrict(body, &log); err != nil {
		return CancelLog{}, err
	}
	if err := log.Validate(); err != nil {
		return CancelLog{}, err
	}
	return log, nil
}

// Validate holds a cancellation log, decoded or built in memory, to its job, its act and its
// lines: they are what FilterCancelLog keeps of the log lines they name. Each line of the log
// reads, by cancelShapes, as the kind, run and status it is kept with, the first is a decision,
// their numbers rise, and an inferred call stands after each decision that implies one and
// nowhere else.
func (l CancelLog) Validate() error {
	if l.JobID < 1 || l.RunID < 1 || l.Attempt < 1 || l.ReadAt.IsZero() || l.Lines == nil || !slices.Contains(CancelActs, l.Act) {
		return errors.New("a cancellation log lacks its job, run, attempt, act, read time or lines")
	}
	if l.Unavailable != "" {
		if l.Digest != "" || len(l.Lines) != 0 {
			return errors.New("an unavailable log invents evidence")
		}
		return nil
	}
	if len(l.Digest) != sha256.Size*2 {
		return errors.New("a cancellation log lacks its original log digest")
	}
	want := []CancelLine{}
	for _, line := range l.Lines {
		if line.Inferred {
			continue
		}
		kept := cancelLinesOf(line.Number, line.Text)
		if len(kept) == 0 || line.Number < 1 || len(want) == 0 && kept[0].Kind != CancelDecision || len(want) > 0 && line.Number <= want[len(want)-1].Number {
			return fmt.Errorf("job %d's cancellation log keeps line %d, which is no line of its allowlisted shapes in its place", l.JobID, line.Number)
		}
		want = append(want, kept...)
	}
	if !slices.Equal(want, l.Lines) {
		return fmt.Errorf("job %d's cancellation log keeps its lines as other kinds, runs or statuses than they read as, or an inferred call no decision implies", l.JobID)
	}
	return nil
}

// The kinds of annotation a CancelDiagnostics keeps: GitHub's cancel of a run in a concurrency
// group a newer run waits in, and a forced cancel by an actor, which names the actor's login and
// not which workflow or act made it.
const (
	CancelConcurrency = "concurrency"
	CancelForced      = "forced"
)

// CancelAnnotation is one annotation GitHub attached to a cancelled job's check run that names
// what cancelled it: its kind, the concurrency group or the actor's login, and its message.
type CancelAnnotation struct {
	Kind    string `json:"kind"`
	Group   string `json:"group,omitempty"`
	Actor   string `json:"actor,omitempty"`
	Message string `json:"message"`
}

// CancelDiagnostics is the only persisted part of the annotations of one job's check run of a
// cancelled run (CancelDiagnosticJob): those naming a concurrency group or a forced cancel's
// actor. Digest hashes every page GitHub answered, end to end in their order, as
// `gh api --paginate` writes them. Annotations GitHub has not, or a job that links no check run,
// have no digest, no annotation and the reason.
type CancelDiagnostics struct {
	RunID       int64              `json:"run_id"`
	Attempt     int                `json:"run_attempt"`
	JobID       int64              `json:"job_id"`
	CheckRunID  int64              `json:"check_run_id"`
	ReadAt      time.Time          `json:"read_at"`
	Digest      string             `json:"digest"`
	Annotations []CancelAnnotation `json:"annotations"`
	Unavailable string             `json:"unavailable,omitempty"`
}

var (
	concurrencyCancel = regexp.MustCompile(`^Canceling since a higher priority waiting request for (.+) exists$`)
	forcedCancel      = regexp.MustCompile(`^The run was canceled forcefully by @([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\[bot\])?)\.$`)
)

// cancelAnnotationOf is the reading of an annotation's message, where it names a concurrency group
// or a forced cancel's actor and holds no credential.
func cancelAnnotationOf(message string) (CancelAnnotation, bool) {
	if credentialShape.MatchString(message) {
		return CancelAnnotation{}, false
	}
	if match := concurrencyCancel.FindStringSubmatch(message); match != nil {
		return CancelAnnotation{Kind: CancelConcurrency, Group: match[1], Message: message}, true
	}
	if match := forcedCancel.FindStringSubmatch(message); match != nil {
		return CancelAnnotation{Kind: CancelForced, Actor: match[1], Message: message}, true
	}
	return CancelAnnotation{}, false
}

// CancelDiagnosticJob is the job of run's attempt whose check run's annotations are read for what
// cancelled the run: of its jobs that ran (Ran) and concluded cancelled, the lowest id, so a
// cancelled run costs one read. A job cancelled while queued holds no runner and has no
// annotation of its own run's cancel to give; a run none of whose jobs ran and was cancelled has
// no such job.
func CancelDiagnosticJob(run Run, jobs []Job) (Job, bool) {
	var chosen Job
	found := false
	for _, job := range jobs {
		if job.Attempt == run.Attempt && job.Ran() && deref(job.Conclusion) == "cancelled" && (!found || job.ID < chosen.ID) {
			chosen, found = job, true
		}
	}
	return chosen, found
}

// checkRunLink is the one shape of a job's check_run_url, GitHub's API link from a job to its
// check run: https://api.github.com/repos/<owner>/<repo>/check-runs/<id>.
var checkRunLink = regexp.MustCompile(`^https://api\.github\.com/repos/[^/\s]+/[^/\s]+/check-runs/([1-9][0-9]*)$`)

// CheckRunID is the id of the check run the job's check_run_url names. A link of any other shape
// names none.
func (j Job) CheckRunID() (int64, bool) {
	match := checkRunLink.FindStringSubmatch(j.CheckRunURL)
	if match == nil {
		return 0, false
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	return id, err == nil
}

// FilterCancelAnnotations keeps the annotations of job's check run, read from pages, the pages
// GitHub answered in their order, that cancelAnnotationOf reads.
func FilterCancelAnnotations(job Job, checkRun int64, readAt time.Time, pages []json.RawMessage) (CancelDiagnostics, error) {
	out := CancelDiagnostics{RunID: job.RunID, Attempt: job.Attempt, JobID: job.ID, CheckRunID: checkRun, ReadAt: readAt.UTC(),
		Annotations: []CancelAnnotation{}}
	digest := sha256.New()
	for i, page := range pages {
		digest.Write(page)
		var annotations []struct {
			Message *string `json:"message"`
		}
		if err := json.Unmarshal(page, &annotations); err != nil {
			return CancelDiagnostics{}, fmt.Errorf("annotations page %d: %w", i+1, err)
		}
		if annotations == nil {
			return CancelDiagnostics{}, fmt.Errorf("annotations page %d is no array", i+1)
		}
		for _, annotation := range annotations {
			if annotation.Message == nil {
				continue
			}
			if kept, ok := cancelAnnotationOf(*annotation.Message); ok {
				out.Annotations = append(out.Annotations, kept)
			}
		}
	}
	out.Digest = hex.EncodeToString(digest.Sum(nil))
	return out, nil
}

// ParseCancelDiagnostics decodes one persisted record of a check run's annotations strictly and
// validates it.
func ParseCancelDiagnostics(body []byte) (CancelDiagnostics, error) {
	var d CancelDiagnostics
	if err := decodeStrict(body, &d); err != nil {
		return CancelDiagnostics{}, err
	}
	if err := d.Validate(); err != nil {
		return CancelDiagnostics{}, err
	}
	return d, nil
}

// Validate holds a record of a check run's annotations, decoded or built in memory, to its run,
// job and check run, and each annotation to the reading of its message.
func (d CancelDiagnostics) Validate() error {
	if d.RunID < 1 || d.Attempt < 1 || d.JobID < 1 || d.CheckRunID < 0 || d.ReadAt.IsZero() || d.Annotations == nil {
		return errors.New("a cancellation diagnostic lacks its run, attempt, job, read time or annotations")
	}
	if d.Unavailable != "" {
		if d.Digest != "" || len(d.Annotations) != 0 {
			return errors.New("an unavailable diagnostic invents evidence")
		}
		return nil
	}
	if d.CheckRunID < 1 || len(d.Digest) != sha256.Size*2 {
		return errors.New("a cancellation diagnostic lacks its check run or its original response digest")
	}
	for _, annotation := range d.Annotations {
		if read, ok := cancelAnnotationOf(annotation.Message); !ok || read != annotation {
			return fmt.Errorf("run %d's cancellation diagnostic keeps an annotation of no allowlisted shape as it is kept", d.RunID)
		}
	}
	return nil
}
