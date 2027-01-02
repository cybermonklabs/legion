package dispatchlauncher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
)

// Wait saves a wait for the started task, tells the launcher its key and sends it to Dispatch.
func Wait(ctx context.Context, opts WriteOptions, waitingOn string, wakeAt time.Time, ownJob bool) (SendResult, error) {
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
	wait := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{
			Task: task.TaskKey, Attempt: task.Attempt, Launch: task.Launch, Session: task.Session,
			TeamRun: task.TeamRun, BindingID: task.BindingID,
		},
		WaitingOn: waitingOn, WakeAt: wakeAt,
	}
	if ownJob {
		wait.OwnJob = &ownJob
	}
	body, err := json.Marshal(report.WorkflowWaitRequest{TaskWait: &wait})
	if err != nil {
		return SendResult{}, saveUsage("INVALID_WAIT_BODY", fmt.Sprintf("encode task wait: %v", err))
	}
	number, err := saveNextNumber(opts.SavedDir)
	if err != nil {
		return SendResult{}, saveFailure("SAVE_REQUEST", fmt.Sprintf("read saved request numbers: %v", err))
	}
	now := opts.Clock.Now().UTC().Truncate(time.Millisecond)
	key := saveUUIDKey(now)
	request := launcherwire.SavedWait{
		Key: key, Method: http.MethodPut, Path: saveWaitRoute(task.Issue, key), Body: string(body), OwnJob: ownJob,
		Issue: task.Issue, Attempt: task.Attempt, Launch: task.Launch, BindingID: task.BindingID,
		Session: task.Session, SavedAt: now, Number: number,
	}
	if err := saveRequest(opts, key, request); err != nil {
		return SendResult{}, err
	}
	if err := noticeWait(ctx, opts, key); err != nil {
		return SendResult{Key: key}, err
	}
	return saveFinish(ctx, opts, request)
}

func saveWaitRoute(issue, key string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/workflow/waits/" + url.PathEscape(key)
}
