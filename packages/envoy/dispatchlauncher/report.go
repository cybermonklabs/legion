package dispatchlauncher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
)

// Report saves and sends a report of the started task. The command leaf passes the body bytes
// from --body or --body-file. A body with the task's proof is sent without re-encoding it.
func Report(ctx context.Context, opts WriteOptions, body []byte) (SendResult, error) {
	if opts.DryRun {
		return SendResult{}, nil
	}
	if opts.SocketPath == "" {
		return SendResult{}, saveFailure("LAUNCHER_REQUIRED", "not in a managed session (ENVOY_LAUNCHER_SOCKET is not set)")
	}
	task, err := ReadStarted(opts.SavedDir)
	if err != nil {
		return SendResult{}, err
	}
	now := opts.Clock.Now().UTC().Truncate(time.Millisecond)
	body, err = saveReportBody(body, task, now)
	if err != nil {
		return SendResult{}, err
	}
	number, err := saveNextNumber(opts.SavedDir)
	if err != nil {
		return SendResult{}, saveFailure("SAVE_REQUEST", fmt.Sprintf("read saved request numbers: %v", err))
	}
	key := saveUUIDKey(now)
	request := launcherwire.SavedReport{
		Key: key, Method: http.MethodPut, Path: saveReportRoute(task.Issue, task.Attempt), Body: string(body),
		Issue: task.Issue, Attempt: task.Attempt, Launch: task.Launch, BindingID: task.BindingID,
		Session: task.Session, SavedAt: now, Number: number,
	}
	if err := saveRequest(opts, key, request); err != nil {
		return SendResult{}, err
	}
	return saveFinish(ctx, opts, request)
}

func saveReportRoute(issue, attempt string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/runs/" + url.PathEscape(attempt) + "/" + report.DurableWriteRoute
}

func saveReportBody(body []byte, task launcherwire.TaskStarted, now time.Time) ([]byte, error) {
	var members map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &members) != nil || members == nil {
		return nil, saveUsage("INVALID_REPORT_BODY", "report body must be a JSON object")
	}
	for field := range members {
		if strings.EqualFold(field, "session") {
			return nil, saveFailure("REPORT_SESSION_FIELD", "body must not contain a session field")
		}
	}
	var proof report.Submission
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return nil, saveUsage("INVALID_REPORT_BODY", fmt.Sprintf("invalid report body: %v", err))
	}
	_, hasLaunch := members["launch"]
	_, hasBinding := members["binding_id"]
	if (hasLaunch || proof.Launch != 0) && proof.Launch != task.Launch {
		return nil, saveFailure("REPORT_LAUNCH_MISMATCH", "body launch does not match identity launch")
	}
	if (hasBinding || proof.BindingID != "") && proof.BindingID != task.BindingID {
		return nil, saveFailure("REPORT_BINDING_MISMATCH", "body binding_id does not match identity binding_id")
	}
	at, err := now.MarshalJSON()
	if err != nil {
		return nil, saveFailure("INVALID_SAVE_TIME", "the clock value cannot be saved")
	}
	if len(proof.SavedAt) != 0 && !bytes.Equal(proof.SavedAt, at) {
		return nil, saveUsage("INVALID_REPORT_SAVED_AT", "body saved_at must match the time of this save")
	}
	if hasLaunch && hasBinding {
		return body, nil
	}
	proof.Launch, proof.BindingID, proof.SavedAt = task.Launch, task.BindingID, at
	return json.Marshal(proof)
}
