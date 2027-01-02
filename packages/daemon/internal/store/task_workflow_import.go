package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var ErrRetainedTaskInput = errors.New("the retained task input cannot be identified")
var ErrLegacyTaskReportChanged = errors.New("the original launch already has different report facts")
var ErrLegacyTaskReportRecorded = errors.New("this completion was already received")
var ErrLegacyTaskReportUnproven = errors.New("the archived receipt of this launch does not keep every fact this report names")
var ErrLegacyTaskReportNotCurrent = errors.New("the claim no longer serves the imported launch")
var ErrTaskWorkflowImportSourceChanged = errors.New("the retained task workflow changed before the import was sealed")

type InvalidLegacyTaskReport struct {
	Refusal *report.Refusal
}

func (e *InvalidLegacyTaskReport) Error() string { return e.Refusal.Message }

var legacyStepNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

type TaskWorkflowImportStage struct {
	PendingRun               string
	PendingRequest           json.RawMessage
	ID                       string
	Generation               int64
	Tasks                    json.RawMessage
	Legacy                   json.RawMessage
	PreparedBasis            json.RawMessage
	Payload                  json.RawMessage
	Imported                 bool
	legacyBeforeClaimCapture json.RawMessage
}

func (s TaskWorkflowImportStage) retainedLegacy() json.RawMessage {
	if s.legacyBeforeClaimCapture != nil {
		return s.legacyBeforeClaimCapture
	}
	return s.Legacy
}

type LegacyTaskRun struct {
	Generation      int64      `json:"generation"`
	Task            string     `json:"task"`
	BlockID         string     `json:"block_id"`
	Kind            string     `json:"kind"`
	Place           int        `json:"place"`
	Starts          int64      `json:"starts"`
	Entry           int64      `json:"entry"`
	PlanVersion     *int       `json:"plan_version"`
	Claim           string     `json:"claim"`
	Role            string     `json:"role"`
	Branch          string     `json:"branch"`
	State           string     `json:"run"`
	StartedAt       *time.Time `json:"started_at"`
	StartCommit     string     `json:"start_commit"`
	EndCommit       string     `json:"end_commit"`
	PRRepo          string     `json:"pr_repo"`
	PRNumber        int        `json:"pr_number"`
	GivenPullKnown  bool       `json:"given_pull_known"`
	GivenPullRepo   string     `json:"given_pull_repo"`
	GivenPullNumber int        `json:"given_pull_number"`
	Record          struct {
		ID        string     `json:"id"`
		Type      string     `json:"type"`
		Session   string     `json:"session"`
		Model     string     `json:"model"`
		EndedAt   *time.Time `json:"ended_at"`
		EndCommit string     `json:"endCommit"`
		Result    string     `json:"result"`
		Report    string     `json:"report"`
		ReturnTo  *int       `json:"returned_to"`
	} `json:"record"`
	Wait *struct {
		ID        string     `json:"id"`
		WaitingOn string     `json:"waitingOn"`
		WakeAt    time.Time  `json:"wakeAt"`
		Session   string     `json:"session"`
		EndedAt   *time.Time `json:"endedAt"`
	} `json:"declared_wait"`
	// Uncounted marks a run that WithUncountedRuns opened: a step the earlier release left running
	// with no counted start.
	Uncounted bool `json:"uncounted,omitempty"`
	// EnteredAt is when the release before raised the entry of a step it walked past before it
	// counted starts, as that step's completed phase row kept it; such a run kept no start.
	EnteredAt           *time.Time `json:"-"`
	FailedWork          bool       `json:"-"`
	AmbiguousCompletion bool       `json:"-"`
}

func (r LegacyTaskRun) ID(issue string) string {
	if r.Record.ID != "" {
		return r.Record.ID
	}
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, r.Generation, r.Task, r.Kind, r.Place, r.Starts)
	return uuid.NewSHA1(legacyStepNamespace, []byte(name)).String()
}

// Counted reports whether the row stands for a run with an identity: a start the earlier release
// counted, or a run at the count 0 whose record a boot wrote (workflow's OpenUncountedRuns). A row at
// 0 with no record is only the end of an uncounted run.
func (r LegacyTaskRun) Counted() bool { return r.Starts >= 1 || r.Record.ID != "" }

type LegacyTaskClaim struct {
	Token             string           `json:"token"`
	Session           string           `json:"session"`
	Generation        uint64           `json:"generation"`
	Role              string           `json:"role"`
	State             string           `json:"state"`
	Locator           *json.RawMessage `json:"locator"`
	EndedAt           *time.Time       `json:"ended_at"`
	EndedGeneration   uint64           `json:"ended_generation"`
	ServingGeneration int64            `json:"serving_generation"`
	ServedEntry       int64            `json:"served_entry"`
	RoleEntries       map[string]struct {
		Served int64 `json:"served"`
	} `json:"role_entries"`
	// FailureCause is captured from the matching failed claim before the import is sealed.
	FailureCause string `json:"failure_cause"`
}

func (c LegacyTaskClaim) live() bool {
	return c.Token != "" && c.Session != "" && c.Generation > 0 && c.EndedGeneration != c.Generation &&
		c.State != "failed" && c.State != "retired"
}

// failedAtItsLaunch reports whether c is a claim whose launch failed at each try with its session
// kept: the release before recorded launch_refused or never_registered as its cause. The release
// before held its issue then, and sent such a claim its run's entry again once the hold was released
// (admit's entryCovered; 20261223231252_obsolete_holds): the claim goes on in its session. A claim
// that failed for any other cause, such as a provider error after a turn, failed its work, not its
// launch. LiveTaskLaunches gives it only the run the import opened for the step its phase row
// names, one no start of the release before counted.
func (c LegacyTaskClaim) failedAtItsLaunch() bool {
	return c.State == "failed" && slices.Contains(supervise.ImportedFailedLaunchCauses(), c.FailureCause) &&
		c.Token != "" && c.Session != "" && c.Generation > 0 && c.EndedGeneration != c.Generation
}

type LegacyTaskDelivery struct {
	Claim                string     `json:"claim_token"`
	ID                   string     `json:"delivery_id"`
	Generation           int64      `json:"generation"`
	Entry                int64      `json:"entry"`
	PhaseAssignmentEntry int64      `json:"phase_assignment_entry"`
	Role                 string     `json:"role"`
	PlanTask             string     `json:"plan_task"`
	NewsOnly             bool       `json:"news_only"`
	CheckLook            int        `json:"check_look"`
	RetroRun             int64      `json:"retro_run"`
	QueuedAt             *time.Time `json:"queued_at"`
	DeliveredAt          *time.Time `json:"delivered_at"`
	ConfirmedAt          *time.Time `json:"confirmed_at"`
}

func (d LegacyTaskDelivery) namesRun(run LegacyTaskRun, role string) bool {
	return !d.NewsOnly && d.CheckLook == 0 && d.RetroRun == 0 && d.ID != "" && run.Entry > 0 &&
		d.Claim == run.Claim && d.Generation == run.Generation && cmp.Or(d.Entry, d.PhaseAssignmentEntry) == run.Entry &&
		(cmp.Or(d.Role, role) == "" || cmp.Or(d.Role, role) == run.Role) && (d.PlanTask == "" || d.PlanTask == run.Task)
}

type LegacyTaskState struct {
	Task          string `json:"task"`
	BlockID       string `json:"block_id"`
	Generation    int64  `json:"generation"`
	State         string `json:"state"`
	PassedHead    string `json:"passed_head"`
	EndedUnmerged bool   `json:"ended_unmerged"`
	JoinReported  []int  `json:"join_reported"`
	JoinReturnTo  int    `json:"join_return_to"`
	Position      int    `json:"position"`
	RunningKind   string `json:"running_kind"`
	StepWait      string `json:"step_wait"`
	Branch        string `json:"branch"`
	PlanVersion   *int   `json:"plan_version"`
}

func (t LegacyTaskState) MatchesWorkBlock(task, block string) bool {
	return t.Task == task && t.BlockID == block &&
		(block != "" || task == plan.DefaultTask && (t.PlanVersion == nil || *t.PlanVersion == 0))
}

type LegacyTaskPhaseReport struct {
	Task          string     `json:"step_task"`
	Place         int        `json:"step_place"`
	Entry         int64      `json:"entry"`
	Role          string     `json:"role"`
	Claim         string     `json:"claim"`
	Session       string     `json:"handoff_session"`
	Commit        string     `json:"handoff_commit"`
	Body          string     `json:"handoff_report"`
	Summary       string     `json:"summary"`
	Verdict       string     `json:"verdict"`
	Handoff       string     `json:"handoff_record"`
	Version       int        `json:"handoff_version"`
	CompletedAt   *time.Time `json:"completed_at"`
	EntryRaisedAt *time.Time `json:"entry_raised_at"`
	Decision      *struct {
		State       string                `json:"state"`
		Head        string                `json:"head,omitempty"`
		Refused     string                `json:"refused,omitempty"`
		ReviewID    int64                 `json:"reviewId,omitempty"`
		PullRequest *LegacyCompletionPull `json:"pullRequest,omitempty"`
	} `json:"decision,omitempty"`
}

// ReportFacts are the settled receipt of an imported run: the report its phase
// row kept, and the place its run record says the task returned to.
func (p LegacyTaskPhaseReport) ReportFacts(run LegacyTaskRun) report.Facts {
	facts := p.keptFacts()
	facts.ReturnTo = run.Record.ReturnTo
	return facts
}

func (p LegacyTaskPhaseReport) keptFacts() report.Facts {
	return report.Facts{Summary: lineending.ToLF(p.Summary), Body: lineending.ToLF(p.Body), Commit: p.Commit, Verdict: p.Verdict}
}

// Replay judges a report that the launch of this receipt sends again. The
// phase row keeps only the summary, body, commit and verdict. It never kept
// failed_tasks or return_to, and a run's returned_to names where the task
// went, not what the report asked. So a report that names a fact the row
// does not keep is unproven here, and another record must decide it.
func (p LegacyTaskPhaseReport) Replay(facts report.Facts) error {
	kept := p.keptFacts()
	switch {
	case !kept.SameAs(report.Facts{Summary: facts.Summary, Body: facts.Body, Commit: facts.Commit, Verdict: facts.Verdict}):
		return ErrLegacyTaskReportChanged
	case !kept.SameAs(facts):
		return ErrLegacyTaskReportUnproven
	default:
		return ErrLegacyTaskReportRecorded
	}
}

type LegacyTaskSource struct {
	Runs       []LegacyTaskRun         `json:"runs"`
	Claims     []LegacyTaskClaim       `json:"claims"`
	Tasks      []LegacyTaskState       `json:"tasks"`
	Deliveries []LegacyTaskDelivery    `json:"deliveries"`
	Phases     []LegacyTaskPhaseReport `json:"phases,omitempty"`
	Outbox     json.RawMessage         `json:"outbox"`

	endedReportsNormalized bool
}

// ArchivedPhaseReport matches a receipt to a run and its already-resolved launch.
// An ended tester must also have the same terminal report in its step record.
func (s LegacyTaskSource) ArchivedPhaseReport(issue string, run LegacyTaskRun, launch LegacyTaskBinding) *LegacyTaskPhaseReport {
	if run.Kind != "step" || run.Entry <= 0 || run.StartedAt == nil || run.StartedAt.IsZero() ||
		launch.Run != run.ID(issue) || launch.Number == 0 || launch.Claim != run.Claim || launch.Session == "" || launch.Retired ||
		run.Record.Session != "" && run.Record.Session != launch.Session {
		return nil
	}
	ended := run.State == "ended"
	if ended && (run.Role != "tester" || run.Record.Session != launch.Session || run.Record.Report == "" ||
		run.Record.EndedAt == nil || run.Record.EndedAt.Before(*run.StartedAt) || run.EndCommit == "" ||
		run.Record.EndCommit != "" && run.Record.EndCommit != run.EndCommit) {
		return nil
	}
	var found *LegacyTaskPhaseReport
	for i := range s.Phases {
		kept := &s.Phases[i]
		if kept.Task != run.Task || kept.Place != run.Place || kept.Role != run.Role ||
			kept.Claim != run.Claim || kept.Session != launch.Session || kept.Entry != 0 && kept.Entry != run.Entry ||
			kept.CompletedAt == nil || kept.CompletedAt.Before(*run.StartedAt) || kept.Handoff == "" || kept.Version <= 0 ||
			run.Record.Report != "" && kept.Handoff != run.Record.Report {
			continue
		}
		if ended && (kept.Commit != run.EndCommit ||
			!(kept.Verdict == "pass" && run.Record.Result == "passed" || kept.Verdict == "fail" && run.Record.Result == "failed")) {
			continue
		}
		// The phase row has no generation and can leave its entry unset.
		// A later run that could have written it makes the attribution ambiguous.
		if slices.ContainsFunc(s.Runs, func(next LegacyTaskRun) bool {
			return next.Kind == run.Kind && next.Task == run.Task && next.Place == run.Place &&
				next.Role == run.Role && next.Claim == run.Claim && (kept.Entry == 0 || next.Entry == kept.Entry) &&
				(next.Generation > run.Generation || next.Generation == run.Generation && next.Starts > run.Starts) &&
				next.StartedAt != nil && !next.StartedAt.After(*kept.CompletedAt)
		}) {
			continue
		}
		if found != nil {
			return nil
		}
		found = kept
	}
	return found
}

// endedReportReplay judges a report against the archived receipts of its given
// launch. A recorded receipt wins over an unproven one, and both over a changed one.
func (s LegacyTaskSource) endedReportReplay(issue, token, session string, generation uint64, facts report.Facts, bindings []LegacyTaskBinding) error {
	var judged error
	for _, binding := range bindings {
		if !binding.Given || binding.Retired || binding.Claim != token || binding.Session != session || binding.Number != generation {
			continue
		}
		for _, run := range s.Runs {
			if run.State != "ended" || run.Claim != token || run.ID(issue) != binding.Run {
				continue
			}
			kept := s.ArchivedPhaseReport(issue, run, binding)
			if kept == nil {
				continue
			}
			switch replay := kept.Replay(facts); {
			case errors.Is(replay, ErrLegacyTaskReportRecorded):
				return replay
			case judged == nil || errors.Is(replay, ErrLegacyTaskReportUnproven):
				judged = replay
			}
		}
	}
	return judged
}

// Keep the archived field types so malformed positional records cannot authorize imports.
type legacyStepCompletion struct {
	ID         string  `json:"id"`
	Task       string  `json:"task"`
	Step       int     `json:"step"`
	Kind       string  `json:"kind"`
	Role       string  `json:"role"`
	Type       string  `json:"type"`
	Agent      string  `json:"agent"`
	Generation uint64  `json:"generation"`
	Reportable bool    `json:"reportable"`
	Session    *string `json:"session"`
	Model      *string `json:"model"`
	SetModel   *string `json:"set_model"`
	Answers    *[]struct {
		Model string `json:"model"`
		Calls uint64 `json:"calls"`
	} `json:"answers"`
	Profile      *string    `json:"profile"`
	StartedAt    *time.Time `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at"`
	Result       *string    `json:"result"`
	ReturnedTo   *int       `json:"returned_to"`
	Report       *string    `json:"report"`
	StartCommit  *string    `json:"startCommit"`
	EndCommit    *string    `json:"endCommit"`
	Rating       int        `json:"rating"`
	RatingReason string     `json:"rating_reason"`
	Experiment   string     `json:"experiment"`
	Variant      string     `json:"variant"`
	*LegacyCompletionPull
}

// LegacyCompletionPull is the optional pull identity flattened into a stored step record.
type LegacyCompletionPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"pull_request"`
}

type legacyEndedStep struct {
	legacyStepCompletion
	conflicts []legacyStepCompletion
}

func (s legacyEndedStep) hasMatch(match func(legacyStepCompletion) bool) bool {
	return match(s.legacyStepCompletion) || slices.ContainsFunc(s.conflicts, match)
}

func (s LegacyTaskSource) endedSteps(issue string) (map[string]legacyEndedStep, error) {
	if len(s.Outbox) == 0 {
		return map[string]legacyEndedStep{}, nil
	}
	var rows []struct {
		Kind    string
		Issue   string
		Payload json.RawMessage
	}
	if err := json.Unmarshal(s.Outbox, &rows); err != nil {
		return nil, fmt.Errorf("decode retained completion outbox of %s: %w", issue, err)
	}
	ended := make(map[string]legacyEndedStep)
	for _, row := range rows {
		if row.Kind != "step_record" || row.Issue != issue {
			continue
		}
		var write legacyStepCompletion
		if json.Unmarshal(row.Payload, &write) != nil || write.ID == "" || write.EndedAt == nil || write.Result == nil {
			continue
		}
		prior, found := ended[write.ID]
		next := legacyEndedStep{legacyStepCompletion: write, conflicts: prior.conflicts}
		if found && (!prior.sameCompletionFacts(write) || legacyText(prior.EndCommit) != legacyText(write.EndCommit) ||
			prior.Task != write.Task || prior.Step != write.Step || prior.Kind != write.Kind ||
			prior.Role != write.Role || prior.Agent != write.Agent || prior.Generation != write.Generation ||
			!sameLegacyTime(prior.StartedAt, write.StartedAt)) {
			next.conflicts = append(next.conflicts, prior.legacyStepCompletion)
		}
		ended[write.ID] = next
	}
	return ended, nil
}

// WithEndedReports recovers exact pending positional completions in the decoded import source.
func (s LegacyTaskSource) WithEndedReports(issue string) (LegacyTaskSource, error) {
	return s.WithEndedReportsForImport(issue, 0)
}

// WithEndedReportsForImport also recovers failed implementation and join work before the selected generation.
func (s LegacyTaskSource) WithEndedReportsForImport(issue string, generation int64) (LegacyTaskSource, error) {
	if s.endedReportsNormalized || len(s.Outbox) == 0 {
		return s, nil
	}
	ended, err := s.endedSteps(issue)
	if err != nil {
		return LegacyTaskSource{}, err
	}
	return s.withEndedReports(generation, ended, nil, nil), nil
}

func (s LegacyTaskSource) withEndedReports(generation int64, ended map[string]legacyEndedStep,
	selected func(task, block string) string, confirmedRename func(from, to string) bool,
) LegacyTaskSource {
	if s.endedReportsNormalized || len(ended) == 0 {
		return s
	}
	runs := slices.Clone(s.Runs)
	for i := range runs {
		run := &runs[i]
		write, found := ended[run.Record.ID]
		if !found {
			continue
		}
		earlierWork := generation > 0 && run.Generation < generation && run.CountedWorkStep()
		var workRename func(from, to string) bool
		if earlierWork && confirmedRename != nil && selected(run.Task, run.BlockID) != "" && s.HasOriginalWorkBlock(*run) {
			workRename = confirmedRename
		}
		if len(write.conflicts) != 0 {
			if earlierWork {
				matchesWork := func(candidate legacyStepCompletion) bool {
					return (*candidate.Result == "passed" || *candidate.Result == "failed") &&
						candidate.matchesRun(*run) && candidate.matchesRetainedPull(*run, workRename)
				}
				run.AmbiguousCompletion = write.hasMatch(matchesWork)
			}
			continue
		}
		if result := *write.Result; result != "passed" && (result != "failed" || run.Role != "tester" && !earlierWork) {
			continue
		}
		if !write.matchesRun(*run) || !write.matchesRetainedPull(*run, workRename) {
			continue
		}
		if target := write.LegacyCompletionPull; target != nil {
			run.PRNumber, run.PRRepo = target.Number, target.Repo
		}
		write.keepResult(run)
	}
	s.Runs = runs
	s.endedReportsNormalized = true
	return s
}

func (w legacyStepCompletion) matchesRun(run LegacyTaskRun) bool {
	return w.EndCommit != nil && commitid.Valid(run.EndCommit) && *w.EndCommit == run.EndCommit && w.matchesRunIdentity(run)
}

func (w legacyStepCompletion) matchesFailedWork(run LegacyTaskRun) bool {
	return *w.Result == "failed" && (w.matchesRun(run) ||
		run.EndCommit == "" && w.EndCommit == nil && w.matchesRunIdentity(run))
}

func (w legacyStepCompletion) matchesRunIdentity(run LegacyTaskRun) bool {
	return run.State == "ended" && run.Kind == "step" && run.Record.Result == "" &&
		sameLegacyTime(run.StartedAt, w.StartedAt) && run.StartedAt != nil &&
		w.EndedAt != nil && !w.EndedAt.Before(*run.StartedAt) && w.Generation == uint64(run.Generation) &&
		w.Task == run.Task && w.Kind == run.Kind && w.Step == run.Place && w.Role == run.Role &&
		w.Agent == run.Claim
}

func (w legacyStepCompletion) matchesRetainedPull(run LegacyTaskRun, confirmedRename func(from, to string) bool) bool {
	pull := w.LegacyCompletionPull
	if pull == nil {
		return true
	}
	if pull.Number <= 0 || pull.Repo == "" {
		return false
	}
	if run.PRRepo == "" && run.PRNumber == 0 {
		return true
	}
	// A legacy repository rename updated the run, not its pending Step write.
	return pull.Number == run.PRNumber &&
		(strings.EqualFold(pull.Repo, run.PRRepo) ||
			confirmedRename != nil && run.PRRepo != "" && confirmedRename(pull.Repo, run.PRRepo))
}

func (w legacyStepCompletion) sameCompletionFacts(other legacyStepCompletion) bool {
	return legacyText(w.Result) == legacyText(other.Result) && sameLegacyTime(w.EndedAt, other.EndedAt) &&
		legacyText(w.Report) == legacyText(other.Report) && legacyText(w.Session) == legacyText(other.Session) &&
		sameLegacyReturn(w.ReturnedTo, other.ReturnedTo) && sameLegacyPull(w.LegacyCompletionPull, other.LegacyCompletionPull)
}

func (w legacyStepCompletion) keepResult(run *LegacyTaskRun) {
	run.Record.EndedAt, run.Record.Result, run.Record.EndCommit = w.EndedAt, *w.Result, *w.EndCommit
	run.Record.ReturnTo = w.ReturnedTo
	run.Record.Session, run.Record.Model, run.Record.Report = legacyText(w.Session), legacyText(w.Model), legacyText(w.Report)
}

func (r LegacyTaskRun) CountedWorkStep() bool {
	return r.Kind == "step" && r.Counted() && (r.Role == string(claim.RoleImplementer) || r.Role == "joiner")
}

func (r LegacyTaskRun) awaitsWorkOutcome() bool {
	return r.CountedWorkStep() && r.State == "ended" && r.Record.Result == "" && r.StartedAt != nil &&
		(r.EndCommit == "" || commitid.Valid(r.EndCommit))
}

func (s LegacyTaskSource) HasOriginalWorkBlock(run LegacyTaskRun) bool {
	return run.BlockID != "" || run.Task == plan.DefaultTask && slices.ContainsFunc(s.Tasks, func(task LegacyTaskState) bool {
		return task.Generation == run.Generation && task.MatchesWorkBlock(run.Task, run.BlockID)
	})
}

func (s LegacyTaskSource) deliveredWorkCandidates(generation int64, selected func(task, block string) string) []int {
	earlier := make(map[string]bool)
	var candidates []int
	for i, run := range s.Runs {
		id := selected(run.Task, run.BlockID)
		if run.Generation >= generation || id == "" || !s.HasOriginalWorkBlock(run) {
			continue
		}
		awaitsStep := run.awaitsWorkOutcome()
		if awaitsStep {
			candidates = append(candidates, i)
		}
		keptPass := run.CountedWorkStep() && (run.State == "ended" || run.State == "closed") && run.Record.Result == "passed"
		if awaitsStep && run.EndCommit != "" || keptPass {
			earlier[id] = true
		}
	}
	for i, run := range s.Runs {
		if run.Generation == generation && earlier[selected(run.Task, run.BlockID)] &&
			run.awaitsWorkOutcome() && s.HasOriginalWorkBlock(run) {
			candidates = append(candidates, i)
		}
	}
	return candidates
}

// WithDeliveredWork recovers earlier results and finds counted failures that can only remove credit.
func (s LegacyTaskSource) WithDeliveredWork(issue string, generation int64, selected func(task, block string) string,
	readSteps func() ([]report.StepRecord, error), bindings []LegacyTaskBinding, confirmedRename func(from, to string) bool,
) (LegacyTaskSource, error) {
	candidates := s.deliveredWorkCandidates(generation, selected)
	pending, err := s.endedSteps(issue)
	if err != nil {
		return LegacyTaskSource{}, err
	}
	kept := s.withEndedReports(generation, pending, selected, confirmedRename)
	if len(candidates) == 0 {
		return kept, nil
	}
	var steps []report.StepRecord
	if readSteps != nil {
		steps, err = readSteps()
		if err != nil {
			return LegacyTaskSource{}, err
		}
	}
	if len(steps) == 0 && len(pending) == 0 {
		return kept, nil
	}
	byID := make(map[string]report.StepRecord)
	for _, step := range steps {
		if step.Issue == issue && step.EndedAt != nil &&
			(step.Result == "failed" || step.Result == "passed" && step.EndCommit != nil) {
			byID[step.ID] = step
		}
	}
	if len(pending) == 0 || s.endedReportsNormalized {
		kept.Runs = slices.Clone(kept.Runs)
	}
	for _, i := range candidates {
		original := s.Runs[i]
		id := original.ID(issue)
		step, found := byID[id]
		retry, pendingWrite := pending[id]
		run := &kept.Runs[i]
		current := original.Generation == generation
		write := legacyStepCompletion{Task: step.Task, Step: step.Step, Kind: step.Kind, Role: step.Role,
			Agent: step.Agent, Generation: uint64(step.Generation), StartedAt: step.StartedAt, EndedAt: step.EndedAt,
			Result: &step.Result, EndCommit: step.EndCommit, ReturnedTo: step.ReturnedTo,
			Session: &step.Session, Model: &step.Model, Report: step.Report}
		hasNamedPull := step.Repo != nil && step.PullRequest != nil
		if hasNamedPull {
			write.LegacyCompletionPull = &LegacyCompletionPull{Repo: *step.Repo, Number: *step.PullRequest}
		}
		if found && (original.EndCommit == "" && write.EndCommit != nil ||
			write.EndCommit == nil && ((step.Repo == nil) != (step.PullRequest == nil) || !write.matchesRunIdentity(original))) {
			found = false
		}
		if !found || current && step.Result != "failed" {
			if pendingWrite && (current || original.EndCommit == "") {
				run.FailedWork = retry.hasMatch(func(candidate legacyStepCompletion) bool {
					return candidate.matchesFailedWork(original) && candidate.matchesRetainedPull(original, confirmedRename)
				})
			}
			continue
		}
		if write.EndCommit == nil {
			if pendingWrite && !retry.hasMatch(func(candidate legacyStepCompletion) bool {
				return candidate.matchesFailedWork(original) && candidate.sameCompletionFacts(write)
			}) {
				if !current && run.Record.Result == "failed" {
					*run = original
				} else if !current && run.Record.Result == "passed" &&
					sameLegacyTime(run.Record.EndedAt, write.EndedAt) && write.matchesRetainedPull(original, confirmedRename) {
					*run = original
					run.AmbiguousCompletion = true
				}
				continue
			}
		} else if !write.matchesRun(original) {
			return LegacyTaskSource{}, fmt.Errorf("%w: delivered Step %s does not match the retained run of %s",
				ErrRetainedTaskInput, step.ID, issue)
		}
		repo, number := run.PRRepo, run.PRNumber
		if repo == "" && number == 0 && run.GivenPullKnown {
			repo, number = run.GivenPullRepo, run.GivenPullNumber
		}
		keptNamedPull := repo != "" && number > 0
		renamed := hasNamedPull && keptNamedPull && !strings.EqualFold(*step.Repo, repo)
		if hasNamedPull && keptNamedPull &&
			(*step.PullRequest != number || renamed && (confirmedRename == nil || !confirmedRename(*step.Repo, repo))) {
			return LegacyTaskSource{}, fmt.Errorf("%w: delivered Step %s does not match the retained run of %s",
				ErrRetainedTaskInput, step.ID, issue)
		}
		if run.Record.Result != "" {
			if run.Record.Result != step.Result || run.Record.Report != legacyText(step.Report) ||
				run.Record.Session != step.Session || !sameLegacyReturn(run.Record.ReturnTo, step.ReturnedTo) {
				return LegacyTaskSource{}, fmt.Errorf("%w: delivered Step %s disagrees with the retained completion of %s",
					ErrRetainedTaskInput, step.ID, issue)
			}
			if original.Generation < generation && renamed {
				run.PRRepo = *step.Repo
			}
			continue
		}
		if current || write.EndCommit == nil {
			// A counted failure can remove earlier credit without proving a report launch.
			run.FailedWork = true
			continue
		}
		matches := 0
		for _, b := range bindings {
			if b.Run == step.ID && b.Claim == step.Agent && b.Session == step.Session && b.Given && b.ID != "" && b.Number != 0 {
				matches++
			}
		}
		if matches != 1 || !hasNamedPull || !keptNamedPull {
			write.Session, write.Report = nil, nil
		} else {
			run.PRRepo, run.PRNumber = *step.Repo, number
		}
		write.keepResult(run)
	}
	return kept, nil
}

func sameLegacyTime(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.UnixMicro() == b.UnixMicro()
}

func sameLegacyReturn(a, b *int) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func legacyText(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func sameLegacyPull(a, b *LegacyCompletionPull) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Number == b.Number && strings.EqualFold(a.Repo, b.Repo)
}

type LegacyTaskBinding struct {
	Run     string
	Number  uint64
	Claim   string
	Session string
	ID      string
	Given   bool
	Retired bool
}

func (s LegacyTaskSource) open(run LegacyTaskRun) bool {
	if run.State != "open" || !run.Counted() {
		return false
	}
	for _, task := range s.Tasks {
		if run.Kind == "step" && task.Generation == run.Generation && task.Task == run.Task &&
			(run.BlockID == "" || task.BlockID == "" || run.BlockID == task.BlockID) &&
			(task.State == "stopped" || task.State == "done") {
			return false
		}
	}
	return true
}

func (s LegacyTaskSource) DeliveryForRun(run LegacyTaskRun) *LegacyTaskDelivery {
	var role string
	for _, c := range s.Claims {
		if c.Token == run.Claim {
			role = c.Role
			break
		}
	}
	for i := range s.Deliveries {
		if s.Deliveries[i].namesRun(run, role) {
			return &s.Deliveries[i]
		}
	}
	return nil
}

func (s LegacyTaskSource) QueuedTaskRuns(issue string) (map[string]LegacyTaskDelivery, error) {
	queued := make(map[string]LegacyTaskDelivery)
	seen := make(map[string]string)
	for _, run := range s.Runs {
		if !s.open(run) {
			continue
		}
		d := s.DeliveryForRun(run)
		if d == nil || d.QueuedAt == nil || d.ConfirmedAt != nil || d.DeliveredAt != nil {
			continue
		}
		id := run.ID(issue)
		if previous, ok := seen[d.ID]; ok && previous != id {
			return nil, fmt.Errorf("%w: delivery %s of %s names runs %s and %s", ErrRetainedTaskInput, d.ID, issue, previous, id)
		}
		seen[d.ID] = id
		queued[id] = *d
	}
	return queued, nil
}

func (s LegacyTaskSource) servedRun(c LegacyTaskClaim, run LegacyTaskRun) (known, matches bool) {
	for _, d := range s.Deliveries {
		if d.Claim == c.Token && !d.NewsOnly && d.ConfirmedAt != nil {
			return true, d.namesRun(run, c.Role)
		}
	}
	entry := c.ServedEntry
	if c.Role != "" && c.Role != run.Role {
		entry = c.RoleEntries[run.Role].Served
	}
	if c.ServingGeneration > 0 && entry > 0 {
		return true, c.ServingGeneration == run.Generation && entry == run.Entry
	}
	return false, false
}

func (s LegacyTaskSource) LiveTaskLaunches(issue string, generation int64, bindings []LegacyTaskBinding) (map[string]LegacyTaskBinding, error) {
	queued, err := s.QueuedTaskRuns(issue)
	if err != nil {
		return nil, err
	}
	live := make(map[string]LegacyTaskBinding)
	for _, c := range s.Claims {
		failedLaunch := c.failedAtItsLaunch()
		if !c.live() && !failedLaunch {
			continue
		}
		var held LegacyTaskBinding
		var unknown []LegacyTaskRun
		for _, run := range s.Runs {
			if run.Claim != c.Token || !s.open(run) || failedLaunch && !run.Uncounted {
				continue
			}
			if run.Kind == "merge" && c.State == "queued" && c.Locator == nil {
				continue
			}
			id := run.ID(issue)
			known, served := s.servedRun(c, run)
			if !known && run.Uncounted {
				// The earlier release counted no start of this run, so no delivery and no served entry
				// names it. Its phase row names this claim, which serves the run's generation or not.
				known, served = true, c.ServingGeneration == run.Generation
			}
			var bound LegacyTaskBinding
			var recorded bool
			for _, binding := range bindings {
				if binding.Run != id || !binding.Given {
					continue
				}
				recorded = true
				if binding.Claim == c.Token && binding.Session == c.Session && binding.Number == c.Generation && !binding.Retired {
					bound = binding
				}
			}
			_, waiting := queued[id]
			if known && !served || recorded && bound.Run == "" || waiting && !served {
				continue
			}
			if !served && bound.Run == "" {
				unknown = append(unknown, run)
				continue
			}
			if held.Run != "" {
				return nil, fmt.Errorf("%w: session %s of %s still names runs %s and %s", ErrRetainedTaskInput, c.Session, issue, held.Run, id)
			}
			held = bound
			if held.Run == "" {
				held = LegacyTaskBinding{Run: id, Claim: c.Token, Number: c.Generation, Session: c.Session}
			}
		}
		if held.Run == "" && len(unknown) > 0 {
			if len(unknown) != 1 || unknown[0].Generation != generation || c.Role != "" {
				return nil, fmt.Errorf("%w: session %s of %s has no exact binding or served entry for run %s (%d candidates)", ErrRetainedTaskInput, c.Session, issue, unknown[0].ID(issue), len(unknown))
			}
			held = LegacyTaskBinding{Run: unknown[0].ID(issue), Claim: c.Token, Number: c.Generation, Session: c.Session}
		}
		if held.Run != "" {
			if _, duplicate := live[held.Run]; duplicate {
				return nil, fmt.Errorf("%w: run %s of %s has two serving claims", ErrRetainedTaskInput, held.Run, issue)
			}
			live[held.Run] = held
		}
	}
	return live, nil
}

const owedTaskContinuations = `(select c.issue, c.run, c.legacy, c.request,
	row_number() over (partition by c.issue order by c.captured_at, c.run) as place
	from task_workflow_continuations c where c.receipt is null)`

const taskWorkflowImportStageColumns = `r.import_id::text, r.generation, r.tasks, coalesce(c.legacy, r.legacy),
	r.payload, r.imported_at is not null, coalesce(c.run::text, ''), c.request`

func scanTaskWorkflowImportStage(row pgx.Row) (TaskWorkflowImportStage, error) {
	var stage TaskWorkflowImportStage
	err := row.Scan(&stage.ID, &stage.Generation, &stage.Tasks, &stage.Legacy, &stage.Payload, &stage.Imported,
		&stage.PendingRun, &stage.PendingRequest)
	return stage, err
}

func ReadTaskWorkflowImport(ctx context.Context, pool TxPool, issue string) (TaskWorkflowImportStage, error) {
	return ReadOnly(ctx, pool, "read the staged task workflow", func(ctx context.Context, tx pgx.Tx) (TaskWorkflowImportStage, error) {
		stage, err := scanTaskWorkflowImportStage(tx.QueryRow(ctx, `select `+taskWorkflowImportStageColumns+`
			from task_workflow_recovery r left join `+owedTaskContinuations+` c on c.issue = r.issue and c.place = 1
			where r.issue = $1`, issue))
		if errors.Is(err, pgx.ErrNoRows) {
			return stage, nil
		}
		if err != nil {
			return stage, err
		}
		if !stage.Imported && stage.Payload == nil || stage.PendingRun != "" && stage.PendingRequest == nil {
			stage.legacyBeforeClaimCapture = stage.Legacy
			err = tx.QueryRow(ctx, `select case when jsonb_typeof($2::jsonb->'claims') = 'array' then
				jsonb_set($2::jsonb, '{claims}', (
					select coalesce(jsonb_agg(case when c.token is null then x.e
						else x.e || jsonb_build_object('failure_cause', c.failure_cause) end order by x.o), '[]'::jsonb)
					from jsonb_array_elements($2::jsonb->'claims') with ordinality x(e, o)
					left join claims c on c.issue = $1 and c.token = x.e->>'token'
						and c.session = x.e->>'session' and c.generation::text = x.e->>'generation'
						and c.state = 'failed' and x.e->>'state' = 'failed' and c.failure_cause <> ''
						and not (x.e ? 'failure_cause')
				)) else $2::jsonb end`, issue, stage.Legacy).Scan(&stage.Legacy)
		}
		return stage, err
	})
}

// PendingTaskImportsForClaim reads unsettled stages that captured a process of the claim on session.
func PendingTaskImportsForClaim(ctx context.Context, pool TxPool, issue string, token claim.Token, session string) ([]TaskWorkflowImportStage, error) {
	return ReadOnly(ctx, pool, "read unsettled task import for the retained process", func(ctx context.Context, tx pgx.Tx) ([]TaskWorkflowImportStage, error) {
		rows, err := tx.Query(ctx, `select `+taskWorkflowImportStageColumns+`
			from task_workflow_recovery r
			left join `+owedTaskContinuations+` c on c.issue = r.issue
			where r.issue = $1 and (r.imported_at is null or c.run is not null)
			and coalesce(c.legacy, r.legacy)->'claims' @> jsonb_build_array(
				jsonb_build_object('token', $2::text, 'session', $3::text))
			order by c.place`, issue, token, session)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskWorkflowImportStage, error) {
			return scanTaskWorkflowImportStage(row)
		})
	})
}

func (s *Store) PendingTaskWorkflowImports(ctx context.Context, project string) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read issues still owing task import or a report receipt", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select issue from task_workflow_imports i where project = $1 and
			(imported_at is null or exists (select 1 from task_workflow_import_reports r where r.issue = i.issue and r.receipt is null)
				or exists (select from `+owedTaskContinuations+` c where c.issue = i.issue))
			order by issue`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func ReadLegacyTaskBindings(ctx context.Context, pool TxPool, issue string) ([]LegacyTaskBinding, error) {
	return ReadOnly(ctx, pool, "read earlier launch bindings", func(ctx context.Context, tx pgx.Tx) ([]LegacyTaskBinding, error) {
		return readLegacyTaskBindings(ctx, tx, issue)
	})
}

func readLegacyTaskBindings(ctx context.Context, tx pgx.Tx, issue string) ([]LegacyTaskBinding, error) {
	rows, err := tx.Query(ctx, `select run::text, launch, claim, session, binding_id::text, coalesce(given, false), retired
		from workflow_report_launches where issue = $1 order by run, launch`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LegacyTaskBinding, error) {
		var b LegacyTaskBinding
		err := row.Scan(&b.Run, &b.Number, &b.Claim, &b.Session, &b.ID, &b.Given, &b.Retired)
		return b, err
	})
}

func ReserveImportedTaskTeam(ctx context.Context, pool TxPool, issue string) (string, error) {
	var team string
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&team)
	})
	return team, err
}

func KeepTaskWorkflowImport(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, payload json.RawMessage) (json.RawMessage, error) {
	var kept json.RawMessage
	seal := func(ctx context.Context, tx pgx.Tx) error {
		kept = nil
		if len(stage.PreparedBasis) != 0 {
			if err := tx.QueryRow(ctx, `select payload from task_workflow_imports
				where issue = $1 and import_id = $2::uuid for update`, issue, stage.ID).Scan(&kept); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrTaskWorkflowImportSourceChanged
				}
				return err
			}
			if kept != nil {
				return nil
			}
			current, err := readTaskImportPreparedBasis(ctx, tx, issue, stage.Generation, true)
			if err != nil {
				return err
			}
			if !bytes.Equal(current, stage.PreparedBasis) {
				return fmt.Errorf("%w: stale_inputs for %s", ErrTaskWorkflowImportSourceChanged, issue)
			}
		}
		err := tx.QueryRow(ctx, `update task_workflow_imports set payload = coalesce(payload, $3::jsonb),
			legacy = case when payload is null then $4::jsonb else legacy end
			where issue = $1 and import_id = $2::uuid and
				(payload is not null or (legacy = $7::jsonb and tasks = $5::jsonb and generation = $6))
			returning payload`, issue, stage.ID, payload, stage.Legacy, stage.Tasks, stage.Generation, stage.retainedLegacy()).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskWorkflowImportSourceChanged
		}
		return err
	}
	if len(stage.PreparedBasis) == 0 {
		err := Transact(ctx, pool, seal)
		return kept, err
	}
	var basis struct {
		Issue struct {
			Tree string `json:"tree"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(stage.PreparedBasis, &basis); err != nil || basis.Issue.Tree == "" {
		return nil, ErrTaskWorkflowImportSourceChanged
	}
	err := TransactScoped(ctx, pool, "seal the prepared task import under its legacy tree", treelock.ForTrees(basis.Issue.Tree), seal)
	return kept, err
}

type ImportedTaskProcess struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim      string
	Session    string
	Generation uint64
	DeliveryID string
	ReleaseEnd ReleaseEnd
}

// CompleteTaskWorkflowImportCustody completes the staged import, and returns the custody it wrote for each captured
// process, in the order of processes.
func CompleteTaskWorkflowImportCustody(ctx context.Context, pool TxPool, issue, id string, receipt json.RawMessage, processes []ImportedTaskProcess,
	opened ...LegacyTaskRun) ([]CapturedProcessCustody, error) {
	var written []CapturedProcessCustody
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		written = make([]CapturedProcessCustody, 0, len(processes))
		for _, run := range opened {
			if err := openImportedUncountedRun(ctx, tx, issue, run); err != nil {
				return err
			}
		}
		for _, p := range processes {
			custody, _, err := capturedProcessCustody(ctx, tx, p)
			if err != nil {
				return err
			}
			written = append(written, custody)
			switch custody {
			case CapturedProcessClosed:
				continue
			case CapturedProcessHeld:
				_, err = tx.Exec(ctx, `insert into task_agent_launches
					(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, process_locator)
					values ($1, $2, $3::uuid, $4, $5::uuid, $6, $7,
						coalesce((select generation from claims where token = $6 and issue = $1 and session = $7 and generation = $8
							and locator is not null), 0), $9::uuid,
						(select locator from claims where token = $6 and issue = $1 and session = $7 and generation = $8))
					on conflict (issue, attempt, launch) do nothing`, issue, p.Task, p.Attempt, int64(p.Launch), p.BindingID,
					p.Claim, p.Session, int64(p.Generation), p.TeamRun)
			default:
				err = endCapturedProcess(ctx, tx, p, custody)
			}
			if err != nil {
				return err
			}
			if err := bindImportedTaskDelivery(ctx, tx, p, custody); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update task_workflow_imports set imported_at = clock_timestamp(), receipt = $3::jsonb
			where issue = $1 and import_id = $2::uuid and imported_at is null`, issue, id, receipt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return written, nil
}

type legacyImportStep struct {
	ID         string `json:"id"`
	BlockID    string `json:"block_id"`
	Role       string `json:"role"`
	Agent      string `json:"agent"`
	Generation int64  `json:"generation"`
	LegacyTask string `json:"legacy_task"`
	Place      int    `json:"legacy_place"`
	Stopped    bool   `json:"stopped"`
	Type       string `json:"type"`
}

// WithUncountedRuns adds the run of each step that the earlier release left running with no counted
// start. Before the task workflow, the boot opened that run (workflow's OpenUncountedRuns): at the
// count after the place's latest row when that row is uncounted, or at 0 where the place has no row,
// with the claim and the entry of the step's phase row. The import keeps that identity for the run's
// attempt. UncountedRunGaps names each such step it cannot open.
func (s LegacyTaskSource) WithUncountedRuns(issue string, generation int64, tasks json.RawMessage) (LegacyTaskSource, error) {
	opened, _, err := s.uncountedRuns(issue, generation, tasks)
	if err != nil || len(opened) == 0 {
		return s, err
	}
	s.Runs = append(slices.Clone(s.Runs), opened...)
	return s, nil
}

// UncountedRunGap is a step the earlier release left running with no counted start whose run the
// import cannot open, and why: the import gives that step no attempt.
type UncountedRunGap struct {
	Task   string
	Place  int
	Reason string
}

const (
	UncountedRunNoStep  = "the staged steps hold no step at the task's position"
	UncountedRunNoClaim = "no phase row of the step's role names a claim still working it"
)

// UncountedRunGaps are the steps WithUncountedRuns leaves without a run.
func (s LegacyTaskSource) UncountedRunGaps(issue string, generation int64, tasks json.RawMessage) ([]UncountedRunGap, error) {
	_, gaps, err := s.uncountedRuns(issue, generation, tasks)
	return gaps, err
}

func (s LegacyTaskSource) uncountedRuns(issue string, generation int64, tasks json.RawMessage) ([]LegacyTaskRun, []UncountedRunGap, error) {
	var steps []legacyImportStep
	if err := json.Unmarshal(tasks, &steps); err != nil {
		return nil, nil, fmt.Errorf("decode the staged steps of %s: %w", issue, err)
	}
	var opened []LegacyTaskRun
	var gaps []UncountedRunGap
	for _, task := range s.Tasks {
		if task.Generation != generation || task.State != "running" || task.RunningKind != "step" || task.Position < 1 || task.StepWait != "" {
			continue
		}
		i := slices.IndexFunc(steps, func(step legacyImportStep) bool {
			return step.Generation == generation && step.LegacyTask == task.Task && step.Place == task.Position
		})
		if i >= 0 && steps[i].Stopped {
			continue
		}
		role := ""
		if i >= 0 {
			role = steps[i].Role
		}
		if i >= 0 && steps[i].Agent == "owner" {
			role = "architect"
		}
		// As record.Store.OpenUncountedStep: the place's latest row decides. A counted latest row keeps
		// its run; an uncounted one ends, and the run opens at the next count.
		var latest *LegacyTaskRun
		for j := range s.Runs {
			run := &s.Runs[j]
			if run.Kind != "step" || run.Task != task.Task || run.Place != task.Position {
				continue
			}
			if latest == nil || run.Starts > latest.Starts {
				latest = run
			}
		}
		starts := int64(0)
		if latest != nil {
			if latest.State != "uncounted" {
				continue
			}
			starts = latest.Starts + 1
		}
		if i < 0 {
			gaps = append(gaps, UncountedRunGap{Task: task.Task, Place: task.Position, Reason: UncountedRunNoStep})
			continue
		}
		row, found := s.uncountedPhase(task.Task, task.Position, role)
		if !found {
			gaps = append(gaps, UncountedRunGap{Task: task.Task, Place: task.Position, Reason: UncountedRunNoClaim})
			continue
		}
		run := LegacyTaskRun{Generation: generation, Task: task.Task, BlockID: task.BlockID, Kind: "step", Place: task.Position,
			Starts: starts, Entry: row.Entry, PlanVersion: task.PlanVersion, Claim: row.Claim, Role: role, Branch: task.Branch,
			State: "open", StartedAt: row.EntryRaisedAt, Uncounted: true}
		run.Record.Type = steps[i].Type
		run.Record.ID = run.ID(issue)
		opened = append(opened, run)
	}
	return opened, gaps, nil
}

// uncountedPhase is the phase row of the role's step that names the claim working it: the row of the
// task and place, or else the role's row of no task, whose work no completion after its entry ended.
func (s LegacyTaskSource) uncountedPhase(task string, place int, role string) (LegacyTaskPhaseReport, bool) {
	fallback := -1
	for i, row := range s.Phases {
		if row.Role != role || row.Claim == "" || row.Entry < 1 ||
			row.CompletedAt != nil && (row.EntryRaisedAt == nil || !row.CompletedAt.Before(*row.EntryRaisedAt)) {
			continue
		}
		if row.Task == task && row.Place == place {
			return row, true
		}
		if row.Task == "" && row.Place == 0 && fallback < 0 {
			fallback = i
		}
	}
	if fallback < 0 {
		return LegacyTaskPhaseReport{}, false
	}
	return s.Phases[fallback], true
}

// WithFinishedUncountedSteps adds a passed run for each step before a running task's position that
// the earlier release finished with no counted start: the place has no row of its own, and the phase
// row of the step's role at that task and place records the step's completion. The import gives that
// run a finished attempt, so the task workflow does not run the step again. The run is not open, so
// no step_starts row is written for it.
func (s LegacyTaskSource) WithFinishedUncountedSteps(issue string, generation int64, tasks json.RawMessage) (LegacyTaskSource, error) {
	var steps []legacyImportStep
	if err := json.Unmarshal(tasks, &steps); err != nil {
		return s, fmt.Errorf("decode the staged steps of %s: %w", issue, err)
	}
	var finished []LegacyTaskRun
	for _, task := range s.Tasks {
		if task.Generation != generation || task.State != "running" || task.RunningKind != "step" {
			continue
		}
		for place := 1; place < task.Position; place++ {
			if slices.ContainsFunc(s.Runs, func(run LegacyTaskRun) bool {
				return run.Kind == "step" && run.Generation == generation && run.Task == task.Task && run.Place == place
			}) {
				continue
			}
			i := slices.IndexFunc(steps, func(step legacyImportStep) bool {
				return step.Generation == generation && step.LegacyTask == task.Task && step.Place == place
			})
			if i < 0 || steps[i].Stopped {
				continue
			}
			role := steps[i].Role
			if steps[i].Agent == "owner" {
				role = "architect"
			}
			row, found := s.FinishedPhase(task.Task, place, role)
			if !found {
				continue
			}
			run := LegacyTaskRun{Generation: generation, Task: task.Task, BlockID: task.BlockID, Kind: "step", Place: place,
				Entry: row.Entry, PlanVersion: task.PlanVersion, Claim: row.Claim, Role: role, Branch: task.Branch,
				State: "closed", EnteredAt: row.EntryRaisedAt, EndCommit: row.Commit}
			run.Record.Type = steps[i].Type
			run.Record.Session = row.Session
			run.Record.EndedAt = row.CompletedAt
			run.Record.EndCommit = row.Commit
			run.Record.Result = "passed"
			run.Record.Report = row.Handoff
			run.Record.ID = run.ID(issue)
			finished = append(finished, run)
		}
	}
	if len(finished) > 0 {
		s.Runs = append(slices.Clone(s.Runs), finished...)
	}
	return s, nil
}

// FinishedPhase returns the unique completed phase that still belongs to this entry of the step.
func (s LegacyTaskSource) FinishedPhase(task string, place int, role string) (LegacyTaskPhaseReport, bool) {
	var finished LegacyTaskPhaseReport
	found := false
	for _, row := range s.Phases {
		if row.Role != role || row.Task != task || row.Place != place || row.Claim == "" || row.Verdict == "fail" ||
			row.Decision != nil && row.Decision.State == "changes_requested" ||
			row.CompletedAt == nil || row.CompletedAt.IsZero() ||
			row.EntryRaisedAt != nil && row.CompletedAt.Before(*row.EntryRaisedAt) {
			continue
		}
		if found {
			return LegacyTaskPhaseReport{}, false
		}
		finished, found = row, true
	}
	return finished, found
}

// WithUncountedRunStarts gives a running uncounted step the previous step's handoff commit when
// the earlier release kept no start commit. Reviews need evidence of the head they entered on.
func (s LegacyTaskSource) WithUncountedRunStarts() LegacyTaskSource {
	var runs []LegacyTaskRun
	for i, run := range s.Runs {
		if !run.Uncounted || run.Kind != "step" || run.StartCommit != "" {
			continue
		}
		if run.Role == string(claim.RoleReviewer) || run.Record.Type == string(plan.TypeReview) {
			continue
		}
		var before *LegacyTaskRun
		var beforeAt *time.Time
		for j := range s.Runs {
			earlier := &s.Runs[j]
			at := cmp.Or(earlier.StartedAt, earlier.EnteredAt, earlier.Record.EndedAt)
			if earlier.Kind != "step" || earlier.Generation != run.Generation || earlier.Task != run.Task || earlier.Place >= run.Place ||
				cmp.Or(earlier.EndCommit, earlier.Record.EndCommit) == "" || at == nil {
				continue
			}
			if beforeAt == nil || at.After(*beforeAt) {
				before, beforeAt = earlier, at
			}
		}
		if before == nil {
			continue
		}
		if runs == nil {
			runs = slices.Clone(s.Runs)
		}
		runs[i].StartCommit = cmp.Or(before.EndCommit, before.Record.EndCommit)
	}
	if runs != nil {
		s.Runs = runs
	}
	return s
}

// openImportedUncountedRun writes the step_starts row of a run that WithUncountedRuns opened, as the
// boot of an earlier release wrote it (record.Store.OpenUncountedStep): open at its count, with its
// record's identity, after it ends the place's latest row when that row is uncounted. A place whose
// latest row is counted keeps it.
func openImportedUncountedRun(ctx context.Context, tx pgx.Tx, issue string, run LegacyTaskRun) error {
	if !run.Uncounted || run.Kind != "step" || run.Record.ID == "" {
		return fmt.Errorf("open the uncounted run of %s %s/%d: the import did not open this run", issue, run.Task, run.Place)
	}
	kept, err := json.Marshal(struct {
		ID         string     `json:"id"`
		Task       string     `json:"task"`
		Step       int        `json:"step"`
		Kind       string     `json:"kind"`
		Role       string     `json:"role"`
		Type       string     `json:"type"`
		Agent      string     `json:"agent"`
		Generation int64      `json:"generation"`
		StartedAt  *time.Time `json:"started_at,omitempty"`
	}{run.Record.ID, run.Task, run.Place, run.Kind, run.Role, run.Record.Type, run.Claim, run.Generation, run.StartedAt})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with latest as (
		select r.generation, r.attempt, r.run from step_starts r where r.issue = $1 and r.task = $3 and r.kind = 'step'
			and (r.attempt).place = $4 order by (r.attempt).starts desc limit 1
	), counted as (
		select coalesce((select latest.run <> 'uncounted' from latest), false) as stands
	), ended as (
		update step_starts r set run = 'ended' from latest
		where latest.run = 'uncounted' and r.issue = $1 and r.generation = latest.generation and r.task = $3 and r.kind = 'step'
			and r.attempt = latest.attempt
	)
	insert into step_starts (issue, generation, task, kind, attempt, claim, started_at, run, record, entry, entry_task, given_task,
		entry_from, entry_moved_back, plan_artifact, plan_version, branch, end_commit, given_pull_known, given_pull_repo,
		given_pull_number, role, block_id)
	select $1::text, $2::bigint, $3::text, 'step', row($4::integer, $5::bigint)::retained_attempt, $6::text, $7::timestamptz, 'open',
		$8::jsonb, $9::bigint, coalesce(phase.entry_task, ''), coalesce(phase.given, ''), coalesce(phase.moved_from, ''),
		coalesce(phase.entry_moved_back, false), coalesce(given.artifact_id, ''), coalesce(given.version, 0),
		coalesce(nullif((select task.branch from plan_tasks task where task.issue = $1 and task.generation = $2 and task.task = $3), ''), $10::text),
		'', false, '', 0, step_run_role($1, $2, $3, 'step', $4),
		coalesce((select task.block_id from plan_tasks task where task.issue = $1 and task.generation = $2 and task.task = $3), '')
	from counted
	left join lateral (select plan.artifact_id, plan.version from issue_plans plan
		where plan.issue = $1 and plan.generation = $2 order by plan.version desc limit 1) given on true
	left join lateral (select p.entry_task, coalesce(p.entry_given_task, '') as given, coalesce(p.entry_from, '') as moved_from, p.entry_moved_back
		from retained_phases p where p.issue = $1 and p.role = step_run_role($1, $2, $3, 'step', $4)
			and (p.step_task = $3 and p.step_place = $4 or p.step_task = '' and p.step_place = 0)
		order by p.step_task = '' limit 1) phase on true
	where not counted.stands
	on conflict do nothing`,
		issue, run.Generation, run.Task, run.Place, run.Starts, run.Claim, run.StartedAt, kept, run.Entry, claim.IssueBranch(issue)); err != nil {
		return fmt.Errorf("open the uncounted run %s of %s %s/%d: %w", run.Record.ID, issue, run.Task, run.Place, err)
	}
	return nil
}

func (s LegacyTaskSource) SelectedTaskForRun(issue string, tasks json.RawMessage, issueGeneration int64, run LegacyTaskRun) (id string, stopped bool, err error) {
	var steps []legacyImportStep
	if err := json.Unmarshal(tasks, &steps); err != nil {
		return "", false, fmt.Errorf("decode selected steps of %s: %w", issue, err)
	}
	var generation int64
	for _, step := range steps {
		generation = max(generation, step.Generation)
	}
	block := run.BlockID
	if block == "" {
		for _, task := range s.Tasks {
			if task.Generation == run.Generation && task.Task == run.Task {
				block = task.BlockID
				break
			}
		}
	}
	blocks := make(map[string]string)
	for _, step := range steps {
		if step.Generation == generation && step.BlockID != "" {
			blocks[step.LegacyTask] = step.BlockID
		}
	}
	for _, step := range steps {
		if step.Generation != generation || step.Place != run.Place ||
			step.Role != run.Role && !(run.Role == "architect" && step.Agent == "owner") {
			continue
		}
		if block != "" {
			if blocks[step.LegacyTask] != block {
				continue
			}
		} else if run.Generation != issueGeneration || step.LegacyTask != run.Task {
			continue
		}
		if id != "" {
			return "", false, fmt.Errorf("%w: run %s of %s matches selected steps %s and %s", ErrRetainedTaskInput, run.ID(issue), issue, id, step.ID)
		}
		id, stopped = step.ID, step.Stopped
	}
	if id == "" {
		return "", false, fmt.Errorf("%w: run %s of %s (%s, generation %d, place %d) has no matching selected step", ErrRetainedTaskInput, run.ID(issue), issue, run.Task, run.Generation, run.Place)
	}
	return id, stopped, nil
}

type StagedTaskWorkflowReport struct {
	Attempt string
	Launch  uint64
	Session string
	Facts   report.Facts
}

func StageLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, facts report.Facts) (bool, error) {
	return stageLegacyTaskWorkflowReport(ctx, pool, issue, token, session, generation, LegacyReviewReplay{}, facts)
}

type LegacyReviewReplay struct {
	Session    string
	Generation uint64
	Entry      int64
}

func StageResumedLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, prior LegacyReviewReplay, facts report.Facts) (bool, error) {
	return stageLegacyTaskWorkflowReport(ctx, pool, issue, token, session, generation, prior, facts)
}

func stageLegacyTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, token claim.Token, session string, generation uint64, prior LegacyReviewReplay, facts report.Facts) (bool, error) {
	var scoped bool
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var legacy, tasks, payload json.RawMessage
		var issueGeneration int64
		err := tx.QueryRow(ctx, `select r.legacy, r.tasks,
			case when not exists (select from `+owedTaskContinuations+` c where c.issue = r.issue) then r.payload end, r.generation
			from task_workflow_imports i join task_workflow_recovery r using (issue) where i.issue = $1 for update of i`, issue).
			Scan(&legacy, &tasks, &payload, &issueGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var source LegacyTaskSource
		if err := json.Unmarshal(legacy, &source); err != nil {
			return err
		}
		if source, err = source.WithUncountedRuns(issue, issueGeneration, tasks); err != nil {
			return err
		}
		var hasClaim bool
		for _, c := range source.Claims {
			if c.live() && c.Token == string(token) && c.Session == session && c.Generation == generation {
				hasClaim = true
				break
			}
		}
		// A replay names the claim's earlier process; the claim lock below
		// still checks the process that sends it.
		liveSession, liveGeneration := session, generation
		replay := !hasClaim && prior.Session != "" && prior.Entry > 0
		if replay {
			for _, c := range source.Claims {
				if c.live() && c.Token == string(token) && c.Session == prior.Session && c.Generation < generation {
					session, generation, hasClaim = c.Session, c.Generation, true
					break
				}
			}
		}
		if !hasClaim {
			return nil
		}
		facts.Summary = lineending.ToLF(facts.Summary)
		facts.Body = lineending.ToLF(facts.Body)
		var attempt string
		var bindings []LegacyTaskBinding
		var owned LegacyTaskBinding
		if len(payload) == 0 {
			bindings, err = readLegacyTaskBindings(ctx, tx, issue)
			if err != nil {
				return err
			}
			live, err := source.LiveTaskLaunches(issue, issueGeneration, bindings)
			if err != nil {
				return err
			}
			for id, held := range live {
				if held.Claim == string(token) && held.Session == session && held.Number == generation {
					attempt, owned = id, held
					break
				}
			}
		} else {
			attempt, err = retainedReportAttempt(payload, issue, session, generation, string(token))
			if err != nil {
				return err
			}
			owned = LegacyTaskBinding{Run: attempt, Number: generation, Claim: string(token), Session: session}
		}
		var selected *LegacyTaskRun
		for i := range source.Runs {
			run := &source.Runs[i]
			if attempt != "" && run.Claim == string(token) && source.open(*run) && run.ID(issue) == attempt {
				selected = run
				break
			}
		}
		var archivedReplay error
		if selected == nil {
			// Successful positional attestations can end the original run
			// before capture. Its given launch can prove a replay, but can
			// never authorize staging a report.
			if len(payload) != 0 {
				bindings, err = readLegacyTaskBindings(ctx, tx, issue)
				if err != nil {
					return err
				}
			}
			source, err = source.WithEndedReports(issue)
			if err != nil {
				return err
			}
			archivedReplay = source.endedReportReplay(issue, string(token), session, generation, facts, bindings)
			if archivedReplay == nil {
				return nil
			}
		}
		if replay && (selected == nil || selected.Role != string(claim.RoleReviewer) || selected.Entry != prior.Entry ||
			selected.Generation != int64(prior.Generation) || selected.Generation != issueGeneration) {
			return ErrLegacyTaskReportNotCurrent
		}
		if selected != nil && len(payload) == 0 && selected.Kind == "step" {
			_, stopped, err := source.SelectedTaskForRun(issue, tasks, issueGeneration, *selected)
			if err != nil || stopped {
				return err
			}
		}
		scoped = true
		// The process bind takes this claim lock. It fences the old run
		// even before the replacement records its session.
		var live bool
		err = tx.QueryRow(ctx, `select session = $3 and generation = $4 and
			state not in ('failed', 'retired') and process_ended_generation is distinct from generation
			from claims where token = $1 and issue = $2 for update`, token, issue, liveSession, int64(liveGeneration)).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
			return ErrLegacyTaskReportNotCurrent
		}
		if err != nil {
			return err
		}
		if archivedReplay != nil {
			return archivedReplay
		}
		var replaced bool
		if replay {
			// The earlier process's launch ended when its session changed; only another live
			// launch of that process replaces the staged report it replays.
			if err := tx.QueryRow(ctx, `select exists(select 1 from task_agent_launches
				where issue = $1 and claim_token = $2 and session = $3 and process_generation = $4
				and ended_at is null and attempt <> $5::uuid)`, issue, token, session, int64(generation), attempt).Scan(&replaced); err != nil {
				return err
			}
		} else if err := tx.QueryRow(ctx, `select exists(select 1 from task_agent_launches
			where issue = $1 and claim_token = $2 and process_generation = $3
			and ((ended_at is null and (attempt <> $4::uuid or launch <> $3 or session not in ('', $5)))
				or (ended_at is not null and attempt = $4::uuid and launch = $3)))`, issue, token, int64(generation), attempt, session).Scan(&replaced); err != nil {
			return err
		}
		if replaced {
			return ErrLegacyTaskReportNotCurrent
		}
		if kept := source.ArchivedPhaseReport(issue, *selected, owned); kept != nil {
			return kept.Replay(facts)
		}
		if selected.Role == string(claim.RoleReviewer) && selected.Entry > 0 && commitid.Valid(facts.Commit) {
			pull, err := importedSideReview(ctx, tx, issue, token, session, *selected, facts.Commit)
			if err != nil {
				return err
			}
			facts.PullRequest = pull
		}
		toValidate := facts
		if facts.PullRequest != nil {
			if (facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail") || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
				return &InvalidLegacyTaskReport{Refusal: &report.Refusal{Code: "REVIEW_REPORT_INVALID", Message: "an assigned side review records its verdict without returning or failing the task's inputs"}}
			}
			toValidate.Verdict = ""
		}
		if refusal := report.Validate(selected.Role, claim.IsPlanRoleName(claim.Role(selected.Role)), toValidate); refusal != nil {
			return &InvalidLegacyTaskReport{Refusal: refusal}
		}
		if selected.Role == string(claim.RoleReviewer) && facts.PullRequest == nil &&
			commitid.Valid(selected.StartCommit) && facts.Commit != selected.StartCommit {
			return fmt.Errorf("%w: the review must name its original head %s", ErrLegacyTaskReportNotCurrent, selected.StartCommit)
		}
		body, err := json.Marshal(facts)
		if err != nil {
			return err
		}
		if replay {
			if facts.PullRequest == nil {
				return ErrLegacyTaskReportNotCurrent
			}
			var same bool
			err := tx.QueryRow(ctx, `select session = $4 and facts = $5::jsonb from task_workflow_import_reports
				where issue = $1 and attempt = $2::uuid and launch = $3`, issue, attempt, int64(generation), session, body).Scan(&same)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrLegacyTaskReportNotCurrent
			}
			if err == nil && !same {
				return ErrLegacyTaskReportChanged
			}
			return err
		}
		var same bool
		err = tx.QueryRow(ctx, `insert into task_workflow_import_reports as kept (issue, attempt, launch, session, facts)
			values ($1, $2::uuid, $3, $4, $5::jsonb)
			on conflict (issue, attempt, launch) do update set session = kept.session
			returning kept.session = $4 and kept.facts = $5::jsonb`, issue, attempt, int64(generation), session, body).Scan(&same)
		if err == nil && !same {
			return ErrLegacyTaskReportChanged
		}
		return err
	})
	return scoped, err
}

func importedSideReview(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, session string, run LegacyTaskRun, head string) (*report.ResultPullRequest, error) {
	rows, err := tx.Query(ctx, `select distinct lower(repo), number from submitted_reviews
		where issue = $1 and claim = $2 and session = $3 and entry = $4 and head = $5
		  and assigned and review_id is not null and number <> $6
		  and ($7::timestamptz is null or recorded_at >= $7)`,
		issue, token, session, run.Entry, head, run.PRNumber, run.StartedAt)
	if err != nil {
		return nil, err
	}
	pull, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (*report.ResultPullRequest, error) {
		var pull report.ResultPullRequest
		err := row.Scan(&pull.Repository, &pull.Number)
		return &pull, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if errors.Is(err, pgx.ErrTooManyRows) {
		return nil, fmt.Errorf("%w: more than one assigned pull was reviewed at %s", ErrLegacyTaskReportNotCurrent, head)
	}
	return pull, err
}

func retainedReportAttempt(payload json.RawMessage, issue, session string, generation uint64, token string) (string, error) {
	var saved struct {
		Attempts []struct {
			ID       string `json:"id"`
			Current  bool   `json:"current"`
			Launches []struct {
				Number  uint64 `json:"number"`
				Session string `json:"session"`
				Agent   string `json:"agent_key"`
				Retired bool   `json:"retired"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(payload, &saved); err != nil {
		return "", fmt.Errorf("decode the saved task import of %s: %w", issue, err)
	}
	var id string
	for _, attempt := range saved.Attempts {
		if !attempt.Current {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Retired || launch.Session != session || launch.Number != generation || launch.Agent != token {
				continue
			}
			if id != "" && id != attempt.ID {
				return "", fmt.Errorf("%w: the import of %s gives session %s both %s and %s", ErrRetainedTaskInput, issue, session, id, attempt.ID)
			}
			id = attempt.ID
		}
	}
	return id, nil
}

func ReadTaskWorkflowReports(ctx context.Context, pool TxPool, issue string) ([]StagedTaskWorkflowReport, error) {
	return ReadOnly(ctx, pool, "read legacy reports without Dispatch receipts", func(ctx context.Context, tx pgx.Tx) ([]StagedTaskWorkflowReport, error) {
		rows, err := tx.Query(ctx, `select attempt::text, launch, session, facts from task_workflow_import_reports
			where issue = $1 and receipt is null order by attempt, launch`, issue)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StagedTaskWorkflowReport, error) {
			var r StagedTaskWorkflowReport
			err := row.Scan(&r.Attempt, &r.Launch, &r.Session, &r.Facts)
			return r, err
		})
	})
}

func CompleteTaskWorkflowReport(ctx context.Context, pool TxPool, issue string, staged StagedTaskWorkflowReport, receipt report.Receipt) error {
	if !receipt.ForLaunch(issue, staged.Attempt, staged.Launch, staged.Session) {
		return fmt.Errorf("Dispatch returned another report identity for %s launch %d", staged.Attempt, staged.Launch)
	}
	if staged.Facts.PullRequest != nil && receipt.Status == report.Historical {
		if !receipt.Facts.SameAs(staged.Facts) {
			return fmt.Errorf("Dispatch returned different facts for the assigned review of %s", issue)
		}
		return completeAssignedReviewReport(ctx, pool, issue, staged, receipt)
	}
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_workflow_import_reports set receipt = $4::jsonb where
			issue = $1 and attempt = $2::uuid and launch = $3 and receipt is null`, issue, staged.Attempt, int64(staged.Launch), receipt)
		return err
	})
}

func completeAssignedReviewReport(ctx context.Context, pool TxPool, issue string, staged StagedTaskWorkflowReport, receipt report.Receipt) error {
	return TransactScoped(ctx, pool, "finish an assigned side review", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		var legacy, tasks json.RawMessage
		var generation int64
		if err := tx.QueryRow(ctx, `select legacy, tasks, generation from task_workflow_imports where issue = $1 for update`, issue).
			Scan(&legacy, &tasks, &generation); err != nil {
			return err
		}
		var source LegacyTaskSource
		if err := json.Unmarshal(legacy, &source); err != nil {
			return err
		}
		// The staged report may belong to a run the import opened for an uncounted start.
		source, err := source.WithUncountedRuns(issue, generation, tasks)
		if err != nil {
			return err
		}
		for _, run := range source.Runs {
			if run.Kind != "step" || run.Role != string(claim.RoleReviewer) || run.ID(issue) != staged.Attempt {
				continue
			}
			if _, err := tx.Exec(ctx, `update step_starts set run = 'ended', end_commit = $8
				where issue = $1 and generation = $2 and task = $3 and kind = 'step'
				  and attempt = row($4::integer, $5::bigint)::retained_attempt and claim = $6 and entry = $7 and run = 'open'`,
				issue, run.Generation, run.Task, run.Place, run.Starts, run.Claim, run.Entry, receipt.Commit); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update task_workflow_import_reports set receipt = $4::jsonb
				where issue = $1 and attempt = $2::uuid and launch = $3 and receipt is null`,
				issue, staged.Attempt, int64(staged.Launch), receipt)
			return err
		}
		return fmt.Errorf("the historical report of %s names no imported reviewer entry", issue)
	})
}

// KeepTaskContinuation freezes the earlier writer's launch before Dispatch can receive it.
func KeepTaskContinuation(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, request json.RawMessage) (json.RawMessage, error) {
	var kept json.RawMessage
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `update task_workflow_continuations c set request = coalesce(c.request, $4::jsonb),
			legacy = case when c.request is null then $5::jsonb else c.legacy end
			from task_workflow_imports i where i.issue = $1 and i.import_id = $2::uuid and c.issue = i.issue
			and c.run = $3::uuid and i.imported_at is not null and c.legacy = $6::jsonb returning c.request`,
			issue, stage.ID, stage.PendingRun, request, stage.Legacy, stage.retainedLegacy()).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskWorkflowImportSourceChanged
		}
		return err
	})
	return kept, err
}

// CompleteTaskContinuation binds the existing process to the continued attempt and records its receipt atomically.
func CompleteTaskContinuation(ctx context.Context, pool TxPool, issue string, stage TaskWorkflowImportStage, p *ImportedTaskProcess,
	receipt json.RawMessage) (CapturedProcessCustody, error) {
	var custody CapturedProcessCustody
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		custody = CapturedProcessHeld
		var same bool
		err := tx.QueryRow(ctx, `update task_workflow_continuations c set receipt = coalesce(c.receipt, $5::jsonb)
			from task_workflow_imports i where i.issue = $1 and i.import_id = $2::uuid and c.issue = i.issue
			and c.run = $3::uuid and c.request = $4::jsonb returning c.receipt = $5::jsonb`,
			issue, stage.ID, stage.PendingRun, stage.PendingRequest, receipt).Scan(&same)
		if err != nil {
			return err
		}
		if !same {
			return ErrTaskWorkflowImportSourceChanged
		}
		if p == nil {
			return nil
		}
		if p.Attempt != stage.PendingRun || p.Issue != issue || p.Generation != p.Launch {
			return ErrTaskWorkflowImportSourceChanged
		}
		var row *capturedClaimRow
		custody, row, err = capturedProcessCustody(ctx, tx, *p)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrTaskWorkflowImportSourceChanged
		}
		switch custody {
		case CapturedProcessClosed:
			return nil
		case CapturedProcessHeld:
			held, locator := *p, row.locator
			// As the first import, bind the claim's process only where it runs the captured session at the captured
			// generation: a claim that gave the captured session up records another session or none, and the roster ends
			// the captured launch as a lost session.
			if row.generation != p.Generation || row.session != p.Session {
				held.Generation, locator = 0, nil
			}
			err = bindImportedTaskProcess(ctx, tx, held, locator, nil)
		default:
			err = endCapturedProcess(ctx, tx, *p, custody)
		}
		if err != nil || custody != CapturedProcessEnded {
			return err
		}
		return bindImportedTaskDelivery(ctx, tx, *p, custody)
	})
	if err != nil {
		return 0, err
	}
	return custody, nil
}

// CapturedProcessCustody is what a staged task import writes for a process it captured, read against the process's
// claim.
type CapturedProcessCustody uint8

const (
	// CapturedProcessHeld: the claim may still hold the captured process, or runs or launches its session again, so the
	// import binds the captured launch to the claim's process of the captured generation, or holds it for the claim. It is
	// also the custody of a process whose session the claim gave up (its abandoned session): the import holds the launch
	// with no process, as main's import holds every captured launch. The task roster ends such a launch as a lost session
	// (Store.EndLostTaskSession), at the time the claim gave the session up, only while the claim still records that
	// session as given up and records another session or none. It follows the launch where the claim runs the session
	// again, and does not end it while the claim is over (outside a retro start after the issue closed), failed or out of
	// tries, while a stop holds the task, or once the claim has given up another session.
	CapturedProcessHeld CapturedProcessCustody = iota
	// CapturedProcessEnded: a release ended the captured process, at ReleaseEnd.At.
	CapturedProcessEnded
	// CapturedProcessMoved: the claim moved on from the captured process, to another session it did not give the captured
	// one up for, an earlier generation or a later one that Answers does not count, so the captured process ended and the
	// claim's own launch goes on.
	CapturedProcessMoved
	// CapturedProcessWaits: only a release can end the captured process, and no release's evidence ends it yet. The
	// old process may still run on the kept session.
	CapturedProcessWaits
	// CapturedProcessClosed: the claim is over, since its issue left the workflow, so the import writes no custody of
	// the captured process and binds none of its deliveries, and settles.
	CapturedProcessClosed
)

// CapturedClaim is what a staged task import reads of the claim of a process it captured.
type CapturedClaim struct {
	Session        string
	Generation     uint64
	TreeArchitect  bool
	Queued         bool
	Launching      bool
	ReleaseStopped bool
	Located        bool
	Over           bool
	RelaunchOwed   bool
	// Abandoned is the session the claim gave up (claims.abandoned_session), or "".
	Abandoned string
}

// CapturedClaimOf reads a supervised claim as a staged task import reads its stored row.
func CapturedClaimOf(c supervise.Claim) CapturedClaim {
	return CapturedClaim{Session: c.Session, Generation: c.Generation, TreeArchitect: claim.IsTreeArchitect(c.Role, c.Issue, c.Tree),
		Queued: c.State == supervise.StateQueued, Launching: c.State == supervise.StateLaunching, ReleaseStopped: c.ProjectReleaseStopped,
		Located: c.Locator != nil, Over: c.Over, RelaunchOwed: c.BootRelaunchOwed, Abandoned: c.Abandoned.Session}
}

// ReleaseEnd is what the project releases after a captured process's launch say of its end: Stop, the end the first
// release that started after the launch and lists the claim on the captured session recorded for it, where a release
// that recorded another end, which left the process running, gives way to the next release that lists the claim; and
// At, when a boot ended that release, or a later one, after it deleted the issue's Sandbox. A later release's deletion
// counts where both releases recorded one cluster and namespace and the first read the issue's Sandbox there, since a
// Sandbox is named for its issue, and never where the first read it there and the later recorded another, which
// deleted another Sandbox of the issue. Where either recorded none, or the first read no Sandbox of the issue, it
// counts only where no role of the issue started after the first release, since such a start may have made a Sandbox of
// the issue on another cluster.
type ReleaseEnd struct {
	Stop ReleaseStop
	At   *time.Time
}

// ReleaseStop is the end a release recorded for a claim it lists.
type ReleaseStop uint8

const (
	// ReleaseStopNone: no release after the launch lists the claim.
	ReleaseStopNone ReleaseStop = iota
	// ReleaseStopRelease: the release's own stop, or no recorded end (the release was interrupted or could not read
	// its claims).
	ReleaseStopRelease
	// ReleaseStopQueued: the claim queued with no release mark. A release that leaves an issue's Sandbox gives the
	// claims that ran there the daemon's stop, which clears the release's mark, so it records them so.
	ReleaseStopQueued
	// ReleaseStopOther: any other end. The release did not stop the claim's process.
	ReleaseStopOther
)

func (c CapturedClaim) released() bool {
	return c.Queued && c.ReleaseStopped && !c.Located
}

// Answers says the claim still answers for a captured process: it is on the captured session, at the captured
// generation or at a later one where it still works that session: with no release's mark, a process of the session
// runs or launches again, or a boot or a pause owes the session a start; or, with no process, a refused release restart
// gave it the generation. A claim that does not answer moved on from the captured process.
func (c CapturedClaim) Answers(p ImportedTaskProcess) bool {
	return c.Session == p.Session && (c.Generation == p.Generation || c.Generation > p.Generation && (c.released() || c.resumed()))
}

func (c CapturedClaim) resumed() bool {
	return !c.ReleaseStopped && (c.Launching || c.Located && !c.Queued || c.Queued && c.RelaunchOwed && !c.Located)
}

// ReadsReleaseEnd says a release's evidence decides the end of a captured process the claim answers for: the claim is
// its tree's architect, which a release restarts, and holds a release's mark or no process.
func (c CapturedClaim) ReadsReleaseEnd() bool {
	return c.TreeArchitect && (c.ReleaseStopped || c.Queued && !c.Located)
}

func (c CapturedClaim) stoppedBy(stop ReleaseStop) bool {
	if !c.Queued || c.Located {
		return false
	}
	switch stop {
	case ReleaseStopRelease:
		return c.ReleaseStopped
	case ReleaseStopQueued:
		return !c.ReleaseStopped
	}
	return false
}

// Custody classifies a captured process against its claim and the releases' evidence. It is the one rule of the
// import's pending check, of its read of a release's evidence and of both completions, which apply it to the claim
// row they hold locked. An over claim whose process only a release could end closes it. A release's evidence ends the
// process only while the claim stands as the recorded stop left it: queued with no process, and marked by the release
// exactly where the release's own stop ended it.
func (c CapturedClaim) Custody(p ImportedTaskProcess, end ReleaseEnd) CapturedProcessCustody {
	switch {
	case !c.Answers(p):
		if p.Session != "" && c.Abandoned == p.Session {
			return CapturedProcessHeld
		}
		return CapturedProcessMoved
	case !c.ReadsReleaseEnd(), end.Stop == ReleaseStopNone && !c.ReleaseStopped:
		return CapturedProcessHeld
	case c.Over:
		return CapturedProcessClosed
	case end.At != nil && c.stoppedBy(end.Stop):
		return CapturedProcessEnded
	}
	return CapturedProcessWaits
}

type capturedClaimRow struct {
	generation uint64
	session    string
	locator    []byte
}

func capturedProcessCustody(ctx context.Context, tx pgx.Tx, p ImportedTaskProcess) (CapturedProcessCustody, *capturedClaimRow, error) {
	var (
		held        supervise.Claim
		generation  int64
		role, state string
		locator     []byte
	)
	err := tx.QueryRow(ctx, `select c.session, c.generation, c.role, c.issue, c.tree, c.state, c.release_stopped, c.locator,
		c.over is not false, c.boot_relaunch_owed, coalesce(c.abandoned_session->>'session', '') from claims c
		where c.issue = $1 and c.token = $2 for update`, p.Issue, p.Claim).
		Scan(&held.Session, &generation, &role, &held.Issue, &held.Tree, &state, &held.ProjectReleaseStopped, &locator, &held.Over,
			&held.BootRelaunchOwed, &held.Abandoned.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return CapturedProcessHeld, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	held.Generation, held.Role, held.State = uint64(generation), claim.Role(role), supervise.ClaimState(state)
	c := CapturedClaimOf(held)
	c.Located = locator != nil
	if c.Queued && !c.Located && !c.RelaunchOwed {
		if c.RelaunchOwed, err = owedReleaseRestart(ctx, tx, p.Issue, p.Claim); err != nil {
			return 0, nil, err
		}
	}
	return c.Custody(p, p.ReleaseEnd), &capturedClaimRow{generation: held.Generation, session: held.Session, locator: locator}, nil
}

func owedReleaseRestart(ctx context.Context, tx pgx.Tx, issue, token string) (bool, error) {
	var owed bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox o where o.kind = 'supervise' and o.issue = $1
		and o.payload->>'op' = 'start' and o.payload->>'ruleResume' = 'true'
		and coalesce(nullif(o.payload->>'claim', ''),
			'legion-' || lower(o.project) || '-' || lower(o.issue) || '-' || coalesce(o.payload->>'role', '')) = $2)`,
		issue, token).Scan(&owed); err != nil {
		return false, fmt.Errorf("read the release restart owed to claim %s: %w", token, err)
	}
	return owed, nil
}

func endCapturedProcess(ctx context.Context, tx pgx.Tx, p ImportedTaskProcess, custody CapturedProcessCustody) error {
	switch custody {
	case CapturedProcessEnded:
		return bindImportedTaskProcess(ctx, tx, p, nil, p.ReleaseEnd.At)
	case CapturedProcessMoved:
		return writtenImportedTaskProcess(tx.Exec(ctx, `insert into task_agent_launches as kept
			(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, ended_at)
			values ($1, $2, $3::uuid, $4, $5::uuid, $6, $7, $9, $8::uuid, clock_timestamp())
			on conflict (issue, attempt, launch) do update set ended_at = coalesce(kept.ended_at, excluded.ended_at)
			where (kept.task_key, kept.binding_id, kept.claim_token, kept.session, kept.process_generation, kept.team_run)
				= ($2, $5::uuid, $6, $7, $9, $8::uuid)`,
			p.Issue, p.Task, p.Attempt, int64(p.Launch), p.BindingID, p.Claim, p.Session, p.TeamRun, int64(p.Generation)))
	}
	return fmt.Errorf("%w: the claim %s no longer lets the import end its captured process at generation %d",
		ErrTaskWorkflowImportSourceChanged, p.Claim, p.Generation)
}

func bindImportedTaskProcess(ctx context.Context, tx pgx.Tx, p ImportedTaskProcess, locator []byte, ended *time.Time) error {
	return writtenImportedTaskProcess(tx.Exec(ctx, `insert into task_agent_launches as kept
		(issue, task_key, attempt, launch, binding_id, claim_token, session, process_generation, team_run, process_locator, ended_at)
		select $1, $2, $3::uuid, $4, $5::uuid, $6, $7, $10, $8::uuid, $11::jsonb, $9::timestamptz
		from task_issue_custody t where t.issue = $1 and t.team_run = $8::uuid
		and not exists (select from task_agent_launches active where active.issue = $1 and active.attempt <> $3::uuid
			and active.ended_at is null and (active.task_key = $2 or active.claim_token = $6 and active.process_generation = $10))
		on conflict (issue, attempt, launch) do update set ended_at = coalesce(kept.ended_at, excluded.ended_at)
		where (kept.task_key, kept.binding_id, kept.claim_token, kept.session, kept.process_generation, kept.team_run)
			= ($2, $5::uuid, $6, $7, $10, $8::uuid)`,
		p.Issue, p.Task, p.Attempt, int64(p.Launch), p.BindingID, p.Claim, p.Session, p.TeamRun, ended, int64(p.Generation), locator))
}

func writtenImportedTaskProcess(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTaskWorkflowImportSourceChanged
	}
	return nil
}

func bindImportedTaskDelivery(ctx context.Context, tx pgx.Tx, p ImportedTaskProcess, custody CapturedProcessCustody) error {
	if p.DeliveryID == "" {
		return nil
	}
	launch := storedTaskLaunch{DeliveryID: p.DeliveryID, TaskLaunch: p.TaskLaunch, TaskLaunchProof: p.TaskLaunchProof}
	_, err := tx.Exec(ctx, `update pending_task_deliveries set task_launch = $3::jsonb
		where claim_token = $1 and delivery_id = $2 and (confirmed_at is null or $4) and task_launch is null`,
		p.Claim, p.DeliveryID, launch, custody == CapturedProcessEnded)
	return err
}

// IssueStartedAfterTx says a claim of the issue may have started a process after at: one of its launches has no start
// mark (the source's launch-started event) at or before at. The mark is written at or after the start, so a launch
// whose mark is late or not yet written counts as a start after at.
func IssueStartedAfterTx(ctx context.Context, tx pgx.Tx, issue, source string, at time.Time) (bool, error) {
	var started bool
	err := tx.QueryRow(ctx, `select exists (select from claims c join claim_launches l on l.claim = c.token
		where c.issue = $1 and not exists (select from processed_events e where e.source = $2
			and e.event_id = 'launch-started:' || l.claim || ':' || l.generation::text and e.processed_at <= $3))`,
		issue, source, at).Scan(&started)
	if err != nil {
		return false, fmt.Errorf("read the starts of the claims of %s after %s: %w", issue, at.UTC().Format(time.RFC3339Nano), err)
	}
	return started, nil
}

// ProjectReleasesAfterLaunchTx reads the project's releases that started at or after the start mark of a launch (the
// source's event launchEvent), oldest first. A launch with no mark has none.
func ProjectReleasesAfterLaunchTx(ctx context.Context, tx pgx.Tx, project, source, launchEvent string) ([]ProjectRelease, error) {
	rows, err := tx.Query(ctx, `select `+projectReleaseColumns+` from project_releases
		where project = $1 and started_at >= (select processed_at from processed_events where source = $2 and event_id = $3)
		order by id`, project, source, launchEvent)
	if err != nil {
		return nil, fmt.Errorf("read the project releases of %s after launch %s: %w", project, launchEvent, err)
	}
	releases, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ProjectRelease, error) { return scanProjectRelease(row) })
	if err != nil {
		return nil, fmt.Errorf("read the project releases of %s after launch %s: %w", project, launchEvent, err)
	}
	return releases, nil
}
