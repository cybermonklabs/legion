package daemon

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	launches attemptLaunches
	dispatch reportBodies
	log      *slog.Logger
}

func wireAgentReports(runs *taskwayRuns, client dispatch.Client, st *store.Store, log *slog.Logger) error {
	if runs == nil {
		return nil
	}
	sender, ok := client.(reportBodies)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot send a saved report")
	}
	runs.sends(savedReports{launches: st, dispatch: sender, log: log})
	return nil
}

// send returns the final answer to a saved report, of Dispatch or of the daemon itself, and an error
// while there is none.
func (s savedReports) send(ctx context.Context, role claim.Token, file json.RawMessage) (status int, body string, err error) {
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
		return 0, "", fmt.Errorf("no final answer of Dispatch: %d %s", answer.Status, said.Code)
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
