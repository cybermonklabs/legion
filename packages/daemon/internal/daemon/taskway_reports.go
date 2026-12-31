package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
}

// savedReports sends the reports that agents saved to Dispatch, with the daemon's own login. Dispatch
// lets that login report for each session, so send takes only a report whose launch the daemon
// recorded for the role that asks, and it sends the launch, the binding and the session of the record.
type savedReports struct {
	launches      attemptLaunches
	dispatch      reportBodies
	tellArchitect func(ctx context.Context, issue, key, reason string) error
	log           *slog.Logger
}

func wireAgentReports(runs *taskwayRuns, client dispatch.Client, st *store.Store, log *slog.Logger) error {
	if runs == nil {
		return nil
	}
	sender, ok := client.(reportBodies)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot send a saved report")
	}
	waits, ok := client.(dispatch.TaskWaitClient)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot declare a wait")
	}
	runs.sends(savedReports{launches: st, dispatch: sender, log: log, tellArchitect: noticeKeeper(st)})
	runs.declares(savedWaits{launches: st, dispatch: waits, taken: st, log: log})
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
	if !held || err == nil && status/100 == 2 {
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
	if !is || time.Since(saved.SavedAt) < reportUnansweredAfter {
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
	content, err := reportOfLaunch(launch, saved.Body)
	if err != nil {
		log.Error("the body of a saved report is no object, and nothing went to Dispatch", "error", err)
		return refusedReport(http.StatusBadRequest, "SAVED_REPORT_NOT_READABLE", fmt.Sprintf("the body of this saved report is no object: %v", err))
	}
	answer, err := s.dispatch.SubmitRunReportBody(ctx, launch.Issue, launch.Attempt, uuid.NewString(), content)
	if err != nil {
		return 0, "", err
	}
	return judgedReport(ctx, log, answer)
}

func judgedReport(ctx context.Context, log *slog.Logger, answer dispatch.ReportAnswer) (status int, body string, err error) {
	var said struct{ ID, Status, Code, Error string }
	_ = json.Unmarshal(answer.Body, &said)
	attrs := []any{"http", answer.Status}
	if said.Code == "" {
		attrs = append(attrs, "receipt", said.ID, "status", said.Status)
	} else {
		attrs = append(attrs, "code", said.Code, "reason", said.Error)
	}
	verdict := dispatch.KeyedVerdict(answer.Status, said.Code, answer.Echoed, answer.Replayed)
	ofTheReport := answer.Status/100 == 4 && (strings.HasPrefix(said.Code, "RUN_REPORT_") || said.Code == "ISSUE_NOT_FOUND")
	if verdict != dispatch.Landed && verdict != dispatch.Refused && !ofTheReport {
		log.WarnContext(ctx, "Dispatch gave no final answer to a saved report; the launcher sends it again", attrs...)
		return 0, "", fmt.Errorf("no final answer of Dispatch: %d %s %s", answer.Status, said.Code, storetext.FarSideError(said.Error))
	}
	level := slog.LevelInfo
	if answer.Status == http.StatusForbidden {
		level = slog.LevelError
	}
	log.Log(ctx, level, "sent a saved report to Dispatch", attrs...)
	return answer.Status, string(answer.Body), nil
}

func reportOfLaunch(launch store.SavedTaskLaunch, body string) ([]byte, error) {
	var written map[string]jsontext.Value
	if err := jsonv2.Unmarshal([]byte(body), &written); err != nil {
		return nil, err
	}
	if written == nil {
		return nil, errors.New("it is null")
	}
	recorded := []string{"launch", "binding_id", "session"}
	content := map[string]any{"launch": launch.Launch, "binding_id": launch.BindingID, "session": launch.Session}
	for name, value := range written {
		if !slices.ContainsFunc(recorded, func(own string) bool { return strings.EqualFold(own, name) }) {
			content[name] = value
		}
	}
	return jsonv2.Marshal(content)
}

func refusedReport(status int, code, reason string) (int, string, error) {
	body, err := json.Marshal(map[string]string{"code": code, "error": reason})
	return status, string(body), err
}

func modelNoticeKeeper(pool *store.Pool, now func() time.Time) func(ctx context.Context, issue string, role claim.Role, key, reason string) error {
	records := record.NewStore()
	return func(ctx context.Context, issue string, role claim.Role, key, reason string) error {
		return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			member, err := records.Issue(ctx, tx, issue)
			if err != nil || member == nil || claim.IsTreeArchitect(role, issue, member.Tree) {
				return err
			}
			fresh, err := records.MarkProcessed(ctx, tx, "taskway-model-failed", key)
			if err != nil || !fresh {
				return err
			}
			row, err := record.NewOutboxRow(issue, record.Notice{Kind: record.ProviderErrorsNotice, Role: role, Reason: reason}, now().UTC())
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		})
	}
}
