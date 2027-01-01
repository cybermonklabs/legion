package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

const (
	reportUnansweredAfter = 30 * time.Minute
	unansweredNoticeBound = 3 * time.Second
)

type attemptLaunches interface {
	AttemptLaunch(ctx context.Context, issue, attempt string, launch uint64) (store.SavedTaskLaunch, bool, error)
}

type reportBodies interface {
	SubmitRunReportBody(ctx context.Context, issue, run, key string, body []byte) (dispatch.ReportAnswer, error)
	WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
}

// savedReports sends the reports that agents saved to Dispatch, with the daemon's own login. Dispatch
// lets that login report for each session, so send takes only a report whose launch the daemon
// recorded for the role that asks, and it sends the launch, the binding and the session of the record.
type savedReports struct {
	launches        attemptLaunches
	dispatch        reportBodies
	tellArchitect   func(ctx context.Context, issue, key, reason string) error
	log             *slog.Logger
	now             func() time.Time
	keepNotice      func(context.Context, string, string, string, time.Time) error
	noticeProcessed func(context.Context, string) (bool, error)
}

func wireAgentReports(runs *taskwayRuns, client dispatch.Client, st *store.Store, log *slog.Logger) error {
	if runs == nil {
		return nil
	}
	sender, ok := client.(reportBodies)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot send a saved report")
	}
	records := record.NewStore()
	runs.sends(savedReports{
		launches: st, dispatch: sender, log: log, now: time.Now, tellArchitect: noticeKeeper(st),
		keepNotice: func(ctx context.Context, issue, key, reason string, at time.Time) error {
			return api.KeepSavedReportNotice(ctx, st.Pool(), records, issue, key, reason, at)
		},
		noticeProcessed: func(ctx context.Context, key string) (bool, error) {
			return api.SavedReportNoticeProcessed(ctx, st.Pool(), records, key)
		},
	})
	return nil
}

func noticeKeeper(st *store.Store) func(ctx context.Context, issue, key, reason string) error {
	records := record.NewStore()
	return func(ctx context.Context, issue, key, reason string) error {
		return api.KeepReportNotice(ctx, st.Pool(), records, issue, key, reason, time.Now())
	}
}

func (s savedReports) send(ctx context.Context, role claim.Token, file json.RawMessage) (status int, body string, err error) {
	if heard, is := shimwire.ReadRefusedReport(file); is {
		status, body = heard.Status, heard.Answer
		file, err = json.Marshal(heard.Report)
	} else {
		status, body, err = s.answer(ctx, role, file)
	}
	issue, held := role.IssueKey()
	if !held || err == nil && (status/100 == 2 || lostToACorrection(status, body)) {
		return status, body, err
	}
	key := string(role) + "/" + reportKey(file)
	if err != nil {
		s.tellUnanswered(ctx, role, issue, key, file, err)
		return 0, "", err
	}
	if err := s.tellArchitect(ctx, issue, key, refusalReason(role, issue, file, status, body)); err != nil {
		return 0, "", fmt.Errorf("save the notice about a refused report: %w", err)
	}
	return status, body, nil
}

func reportKey(file json.RawMessage) string {
	if lost, is := shimwire.ReadUnreadableReport(file); is {
		return strings.TrimSuffix(path.Base(lost.File), launcherwire.SavedRequestSuffix)
	}
	request, _ := launcherwire.DecodeSavedRequest(file)
	if saved, is := request.(launcherwire.SavedReport); is {
		return saved.Key
	}
	sum := sha256.Sum256(file)
	return hex.EncodeToString(sum[:])
}

func (s savedReports) tellUnanswered(ctx context.Context, role claim.Token, issue, key string, file json.RawMessage, cause error) {
	request, _ := launcherwire.DecodeSavedRequest(file)
	saved, is := request.(launcherwire.SavedReport)
	if !is || s.now().Sub(saved.SavedAt) < reportUnansweredAfter {
		return
	}
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), unansweredNoticeBound)
	defer done()
	slot, _ := role.Slot()
	if err := s.tellArchitect(ctx, issue, "unanswered/"+key, fmt.Sprintf("%s that the %s of %s saved at %s has no final answer yet. "+
		"It is not lost, and nobody needs to do the work again: Legion sends it until there is an answer. Until then the agent gets no next task. "+
		"If Dispatch can never take it, cancel the task in a new plan version: Dispatch then keeps this report as history only, "+
		"Legion stops sending it, and the agent is free. Work that is still needed then needs a new task. The last try: %s",
		reportName(saved), slot, issue, saved.SavedAt.UTC().Format(time.RFC3339), storetext.FarSideError(cause.Error()))); err != nil {
		s.log.Warn("the architect has not heard of a report without a final answer", "claim", role, "error", err)
	}
}

func reportName(saved launcherwire.SavedReport) string {
	return storetext.FarSideError(fmt.Sprintf("The report for the attempt %s of %s, launch %d,", saved.Attempt, saved.Issue, saved.Launch))
}

func refusalReason(role claim.Token, issue string, file json.RawMessage, status int, body string) string {
	slot, _ := role.Slot()
	if lost, is := shimwire.ReadUnreadableReport(file); is {
		return fmt.Sprintf("A report that the %s of %s saved cannot be read, so Legion cannot send it. The file is %s: %s. "+
			"The agent is told to check its work and to report again. If no agent runs for the task, start the task again.",
			slot, issue, storetext.FarSideError(lost.File), storetext.FarSideError(lost.Error))
	}
	what := "A report"
	if request, err := launcherwire.DecodeSavedRequest(file); err == nil {
		if saved, is := request.(launcherwire.SavedReport); is {
			what = reportName(saved)
		}
	}
	return fmt.Sprintf("%s that the %s of %s saved was refused, so it does not count. If its agent does not go on by itself, tell it the reason. The answer has the status %d: %s",
		what, slot, issue, status, storetext.FarSideError(body))
}

func (s savedReports) answer(ctx context.Context, role claim.Token, file json.RawMessage) (status int, body string, err error) {
	if lost, is := shimwire.ReadUnreadableReport(file); is {
		s.log.Error("a saved report cannot be read, and nothing went to Dispatch", "claim", role, "file", lost.File, "error", lost.Error)
		return refusedReport(http.StatusBadRequest, "SAVED_REPORT_NOT_READABLE", fmt.Sprintf("the file %s cannot be read: %s", lost.File, lost.Error))
	}
	request, err := launcherwire.DecodeSavedRequest(file)
	saved, ok := request.(launcherwire.SavedReport)
	if err != nil || !ok {
		s.log.Error("a saved report cannot be read, and nothing went to Dispatch", "claim", role, "error", err)
		return refusedReport(http.StatusBadRequest, "SAVED_REPORT_NOT_READABLE", fmt.Sprintf("the daemon cannot read this saved report: %v", err))
	}
	log := s.log.With("claim", role, "issue", saved.Issue, "attempt", saved.Attempt, "launch", saved.Launch)
	launch, found, err := s.launches.AttemptLaunch(ctx, saved.Issue, saved.Attempt, saved.Launch)
	switch {
	case err != nil:
		return 0, "", fmt.Errorf("read the launch of a saved report: %w", err)
	case !found || launch.Claim != role:
		log.Error("a role asked to send the report of a launch that is not its own, and nothing went to Dispatch", "launch_claim", launch.Claim)
		return refusedReport(http.StatusForbidden, "SAVED_REPORT_NOT_THIS_ROLE", "the daemon has no record that this role had the launch of this report")
	case launch.Session == "":
		return 0, "", errors.New("the launch of the saved report has no session in the daemon's record yet")
	}
	content, err := dispatch.ReportOfLaunch([]byte(saved.Body), launch.Launch, launch.BindingID, launch.Session)
	if err != nil {
		log.Error("the body of a saved report is no object, and nothing went to Dispatch", "error", err)
		return refusedReport(http.StatusBadRequest, "SAVED_REPORT_NOT_READABLE", fmt.Sprintf("the body of this saved report is no object: %v", err))
	}
	at := s.now().UTC()
	answer, err := s.dispatch.SubmitRunReportBody(ctx, launch.Issue, launch.Attempt, uuid.NewString(), content)
	if err != nil {
		return 0, "", err
	}
	status, body, err = judgedReport(ctx, log, answer)
	if noticeErr := s.notice(ctx, saved, launch, answer, at); noticeErr != nil {
		return 0, "", errors.Join(err, fmt.Errorf("queue an architect notice for the saved report: %w", noticeErr))
	}
	return status, body, err
}

func lostToACorrection(status int, body string) bool {
	var said struct{ Code, Error string }
	return status == http.StatusConflict && json.Unmarshal([]byte(body), &said) == nil &&
		said.Code == "RUN_REPORT_CONFLICT" && said.Error == "this submission already holds different report facts"
}

func (s savedReports) notice(ctx context.Context, saved launcherwire.SavedReport, launch store.SavedTaskLaunch,
	answer dispatch.ReportAnswer, at time.Time) error {
	refusal := cmp.Or(answer.Refusal, &dispatch.Error{})
	if uuid.Validate(saved.Key) != nil || answer.Status != http.StatusServiceUnavailable || refusal.Code != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
		return nil
	}
	waited := at.Sub(saved.SavedAt)
	if saved.SavedAt.IsZero() || waited < 10*time.Minute {
		return nil
	}
	key := "pull-wait/" + saved.Key
	if processed, err := s.noticeProcessed(ctx, key); err != nil || processed {
		return err
	}
	snapshot, err := s.dispatch.WorkflowSnapshot(ctx, launch.Issue)
	if err != nil {
		return fmt.Errorf("read the workflow for the saved report wait notice: %w", err)
	}
	attempt, _ := taskAttemptOf(snapshot, launch.Attempt)
	if slices.ContainsFunc(attempt.Launches, func(remote dispatch.WorkflowLaunch) bool {
		return remote.Number == launch.Launch && remote.Retired
	}) {
		return nil
	}
	var facts struct {
		Pull struct {
			Repository string
			Number     int
		} `json:"pull_request"`
	}
	waitsFor := ""
	if json.Unmarshal([]byte(saved.Body), &facts) == nil && facts.Pull.Repository != "" && facts.Pull.Number > 0 {
		waitsFor = fmt.Sprintf(" names %s#%d and", storetext.FarSideText(facts.Pull.Repository), facts.Pull.Number)
	}
	reason := fmt.Sprintf(
		"Check whether task %s of %s already has an accepted report. If it does, or if the launch was stopped or replaced, nothing more is needed. "+
			"The saved report for attempt %s%s has waited %s. "+
			"Check that the named pull request is open in the named repository. If the repository or number is wrong, tell the agent to correct it and report again with the same task launch. "+
			"If both are right, the GitHub event may be missing. A new event on that pull request, such as a push or an edit, lets the saved report settle.\n\n"+
			"Dispatch says %s",
		launch.Task, launch.Issue, launch.Attempt, waitsFor, waited.Truncate(time.Second), storetext.FarSideError(refusal.Message))
	return s.keepNotice(ctx, launch.Issue, key, reason, at)
}

func judgedReport(ctx context.Context, log *slog.Logger, answer dispatch.ReportAnswer) (status int, body string, err error) {
	refusal := cmp.Or(answer.Refusal, &dispatch.Error{})
	reason := storetext.FarSideError(refusal.Message)
	attrs := []any{"http", answer.Status}
	if answer.Refusal == nil {
		attrs = append(attrs, "receipt", answer.Receipt.ID, "status", answer.Receipt.Status)
	} else {
		attrs = append(attrs, "code", refusal.Code, "reason", reason)
	}
	verdict := dispatch.KeyedVerdict(answer.Status, refusal.Code, answer.Echoed, answer.Replayed)
	ofTheReport := answer.Status/100 == 4 && (strings.HasPrefix(refusal.Code, "RUN_REPORT_") || refusal.Code == dispatch.IssueNotFound)
	if verdict != dispatch.Landed && verdict != dispatch.Refused && !ofTheReport {
		log.WarnContext(ctx, "Dispatch gave no final answer to a saved report; the launcher sends it again", attrs...)
		return 0, "", fmt.Errorf("no final answer of Dispatch: %d %s %s", answer.Status, refusal.Code, reason)
	}
	level := slog.LevelInfo
	if answer.Status == http.StatusForbidden {
		level = slog.LevelError
	}
	log.Log(ctx, level, "sent a saved report to Dispatch", attrs...)
	return answer.Status, string(answer.Body), nil
}

func refusedReport(status int, code, reason string) (int, string, error) {
	body, err := json.Marshal(map[string]string{"code": code, "error": reason})
	return status, string(body), err
}
