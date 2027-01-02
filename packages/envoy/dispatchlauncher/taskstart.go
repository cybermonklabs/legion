package dispatchlauncher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
)

const (
	taskIdentityTimeout = 35 * time.Second
	taskReadTimeout     = 90 * time.Second
	noTaskReady         = "NO_TASK_READY"
	taskLaunchTaken     = "TASK_LAUNCH_TAKEN"
)

// TaskStartResult holds the saved task and its text, including any notice for an earlier launch.
type TaskStartResult struct {
	Task launcherwire.TaskStarted
	Text string
}

// TaskStart reads the launcher identity, then reads the task with the caller's Dispatch login.
// When Dispatch has no task, it returns an error with code NO_TASK_READY.
func TaskStart(ctx context.Context, socket Socket, detectedSession, dispatchURL string, doer Doer, clock Clock) (TaskStartResult, error) {
	identityCtx, cancelIdentity := taskDeadline(ctx, clock, taskIdentityTimeout)
	identity, err := AgentView(identityCtx, socket, detectedSession)
	cancelIdentity(nil)
	if err != nil {
		return TaskStartResult{}, err
	}

	saved, err := readSavedTasks(identity.Saved)
	if err != nil {
		problem := &Error{Code: "TASK_SAVED_REPORTS_UNREADABLE", Detail: "Cannot read the saved reports directory.", cause: err}
		return TaskStartResult{}, recordTaskFailure(identity, problem, nil, clock)
	}
	query := taskReported(saved, identity.Session)
	address := strings.TrimRight(dispatchURL, "/") + "/api/internal/agents/" + url.PathEscape(identity.Session) + "/task"
	task, taken, problem := readDispatchTask(ctx, address, query, doer, clock)
	if problem != nil {
		if problem.Code == noTaskReady || errors.Is(problem, context.Canceled) {
			return TaskStartResult{}, problem
		}
		return TaskStartResult{}, recordTaskFailure(identity, problem, taken, clock)
	}

	state := launcherwire.TaskStarted{
		Issue: task.Issue, TaskKey: task.TaskKey, Attempt: task.Attempt, Launch: task.Launch,
		BindingID: task.BindingID, TeamRun: task.TeamRun, Session: identity.Session, At: task.ReadAt.UTC(),
	}
	saved, err = readSavedTasks(identity.Saved)
	if err != nil {
		return TaskStartResult{}, &Error{Code: "TASK_SAVED_REPORTS_UNREADABLE", Detail: "Cannot read the earlier reports and waits.", cause: err}
	}
	if err := updateTaskFile(identity.Saved, func() (launcherwire.TaskState, error) { return state, nil }); err != nil {
		return TaskStartResult{}, &Error{Code: "TASK_FILE_WRITE_FAILED", Detail: "Cannot update task.json.", cause: err}
	}
	return TaskStartResult{Task: state, Text: taskWithEarlierNotices(identity.Saved, state, task.Text, saved)}, nil
}

func taskDeadline(parent context.Context, clock Clock, duration time.Duration) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	deadline := clock.After(duration)
	go func() {
		select {
		case <-deadline:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func readDispatchTask(parent context.Context, address string, query report.AgentTaskQuery, doer Doer, clock Clock) (report.AgentTask, *report.TaskLaunchTaken, *Error) {
	deadline := clock.Now().Add(taskReadTimeout)
	ctx, cancel := taskDeadline(parent, clock, taskReadTimeout)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return report.AgentTask{}, nil, &Error{Code: "TASK_START_INVALID_URL", Detail: "Cannot build the Dispatch task URL.", cause: err}
	}
	req.URL.RawQuery = url.Values{"reported": query.Reported}.Encode()

	for delay := time.Second; ctx.Err() == nil && clock.Now().Before(deadline); delay *= 2 {
		result := tryDispatchTask(doer, req.Clone(ctx))
		if ctx.Err() == nil && clock.Now().Before(deadline) && !result.retry {
			return result.task, result.taken, result.problem
		}
		if ctx.Err() != nil || !clock.Now().Before(deadline) {
			break
		}
		select {
		case <-clock.After(min(delay, deadline.Sub(clock.Now()))):
		case <-ctx.Done():
		}
	}
	if cause := context.Cause(parent); cause != nil {
		return report.AgentTask{}, nil, &Error{Code: "TASK_START_CANCELED", Detail: "The task read was canceled.", cause: cause}
	}
	return report.AgentTask{}, nil, &Error{Code: "TASK_START_TIMEOUT", Detail: "Dispatch did not provide a task within 90 seconds.", cause: context.DeadlineExceeded}
}

type taskRead struct {
	task    report.AgentTask
	taken   *report.TaskLaunchTaken
	problem *Error
	retry   bool
}

func tryDispatchTask(doer Doer, req *http.Request) taskRead {
	resp, err := doer.Do(req)
	if err != nil || resp == nil {
		var problem *Error
		if errors.As(err, &problem) {
			return taskRead{problem: problem}
		}
		return taskRead{retry: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 && resp.StatusCode < 600 {
		return taskRead{retry: true}
	}
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		if err != nil {
			return taskRead{retry: true}
		}
		var task report.AgentTask
		err := json.Unmarshal(data, &task)
		if err != nil || task.Issue == "" || task.TaskKey == "" || task.Attempt == "" || task.Launch == 0 ||
			task.BindingID == "" || task.TeamRun == "" || task.Text == "" || task.ReadAt.IsZero() {
			return taskRead{problem: &Error{Code: "TASK_START_INVALID_ANSWER", Detail: "Dispatch sent an incomplete or malformed task.", cause: err}}
		}
		return taskRead{task: task}
	}

	var problem dispatchwire.Problem
	if err == nil {
		_ = json.Unmarshal(data, &problem)
	}
	if resp.StatusCode == http.StatusNotFound && problem.Code == noTaskReady {
		return taskRead{problem: &Error{Code: noTaskReady, Detail: "No task is ready."}}
	}
	reason := cmp.Or(problem.Error, problem.Detail, fmt.Sprintf("Dispatch returned HTTP %d for the task read.", resp.StatusCode))
	failure := &Error{Code: cmp.Or(problem.Code, "TASK_START_REFUSED"), Detail: reason}
	if resp.StatusCode == http.StatusConflict && problem.Code == taskLaunchTaken {
		var taken report.TaskLaunchTaken
		if json.Unmarshal(data, &taken) == nil && taken.Attempt != "" && taken.Launch > 0 {
			return taskRead{problem: failure, taken: &taken}
		}
	}
	return taskRead{problem: failure}
}

func recordTaskFailure(identity launcherwire.AgentIdentity, failure *Error, taken *report.TaskLaunchTaken, clock Clock) *Error {
	err := updateTaskFile(identity.Saved, func() (launcherwire.TaskState, error) {
		state, err := readTaskState(identity.Saved)
		if err != nil {
			var fileErr *os.PathError
			if errors.As(err, &fileErr) {
				return nil, err
			}
		}
		failed := launcherwire.TaskFailed{Reason: failure.Detail, Session: identity.Session, At: clock.Now().UTC()}
		if started, ok := state.(launcherwire.TaskStarted); ok {
			if taken == nil || started.Attempt != taken.Attempt || started.Launch != uint64(taken.Launch) {
				return nil, nil
			}
			failed.Issue, failed.TaskKey, failed.Attempt, failed.Launch = started.Issue, started.TaskKey, started.Attempt, started.Launch
			failed.BindingID, failed.TeamRun, failed.Session = started.BindingID, started.TeamRun, started.Session
		}
		return failed, nil
	})
	if err != nil {
		return &Error{Code: "TASK_FILE_WRITE_FAILED", Detail: "Cannot update task.json. " + failure.Detail, cause: err}
	}
	return failure
}

type taskSave struct {
	request launcherwire.SavedRequest
	answer  *launcherwire.SavedAnswer
}

func readSavedTasks(savedDir string) ([]taskSave, error) {
	root, err := os.OpenRoot(savedDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var saved []taskSave
	for _, file := range files {
		name := file.Name()
		key, found := strings.CutSuffix(name, launcherwire.SavedRequestSuffix)
		if !found || !file.Type().IsRegular() || name == launcherwire.TaskFile || strings.HasSuffix(name, launcherwire.SavedAnswerSuffix) {
			continue
		}
		request := readTaskSave(root, name)
		switch request := request.(type) {
		case launcherwire.SavedReport:
			if request.Key == key {
				saved = append(saved, taskSave{request, readTaskSavedAnswer(root, key)})
			}
		case launcherwire.SavedWait:
			if request.Key == key {
				saved = append(saved, taskSave{request, nil})
			}
		}
	}
	return saved, nil
}

func readTaskSave(root *os.Root, name string) launcherwire.SavedRequest {
	file, err := root.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, launcherwire.SavedRequestBytes+1))
	if err != nil || len(data) > launcherwire.SavedRequestBytes {
		return nil
	}
	request, _ := launcherwire.DecodeSavedRequest(data)
	return request
}

func readTaskSavedAnswer(root *os.Root, key string) *launcherwire.SavedAnswer {
	name := key + launcherwire.SavedAnswerSuffix
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil
	}
	var answer launcherwire.SavedAnswer
	if json.Unmarshal(data, &answer) != nil {
		return nil
	}
	var problem dispatchwire.Problem
	_ = json.Unmarshal([]byte(answer.Body), &problem)
	switch {
	case answer.Status < 200 || answer.Status >= 600,
		answer.Status >= 300 && answer.Status < 400,
		answer.Status == 401 || answer.Status == 408 || answer.Status == 429,
		answer.Status == 403 && problem.Code != "",
		answer.Status == 409 && (problem.Code == "KEY_COMMITTED" || problem.Code == "KEY_IN_FLIGHT"),
		answer.Status >= 500 && !(answer.Status == 503 && problem.Code == "CHECK_STATES_UNSETTLED"),
		answer.Status < 300 && problem.Code == "ANSWER_NOT_KEPT":
		return nil
	default:
		return &answer
	}
}

func taskReported(saved []taskSave, session string) report.AgentTaskQuery {
	var query report.AgentTaskQuery
	for _, item := range saved {
		if request, ok := item.request.(launcherwire.SavedReport); ok && request.Session == session && item.answer == nil {
			query.Reported = append(query.Reported, request.Attempt+":"+strconv.FormatUint(request.Launch, 10))
		}
	}
	slices.Sort(query.Reported)
	query.Reported = slices.Compact(query.Reported)
	return query
}

type taskSaveOrder struct {
	number uint64
	at     time.Time
	key    string
}

func (o taskSaveOrder) after(other taskSaveOrder) bool {
	return other.key == "" || cmp.Or(cmp.Compare(o.number, other.number), o.at.Compare(other.at), cmp.Compare(o.key, other.key)) > 0
}

func taskWithEarlierNotices(savedDir string, state launcherwire.TaskStarted, text string, saved []taskSave) string {
	var previousReport, previousWait taskSaveOrder
	for _, item := range saved {
		switch request := item.request.(type) {
		case launcherwire.SavedReport:
			if request.Attempt == state.Attempt && request.Launch < state.Launch && taskReportDoesNotCount(item.answer) {
				candidate := taskSaveOrder{request.Number, request.SavedAt, request.Key}
				if candidate.after(previousReport) {
					previousReport = candidate
				}
			}
		case launcherwire.SavedWait:
			if request.Attempt == state.Attempt && request.Launch < state.Launch {
				candidate := taskSaveOrder{request.Number, request.SavedAt, request.Key}
				if candidate.after(previousWait) {
					previousWait = candidate
				}
			}
		}
	}
	var notices []string
	if previousReport.key != "" {
		path := filepath.Join(savedDir, previousReport.key+launcherwire.SavedRequestSuffix)
		notices = append(notices, fmt.Sprintf("An earlier start of this work saved a report that does not count. It is in the file `%s`. The answer of Dispatch lies beside it if there is one. Do not do the work again. Check whether that report is still true. If it is, send it as your own with `dispatch report`. If it is not, do only what is missing, and report that.", path))
	}
	if previousWait.key != "" {
		path := filepath.Join(savedDir, previousWait.key+launcherwire.SavedRequestSuffix)
		notices = append(notices, fmt.Sprintf("An earlier start of this work declared a wait. It does not hold for you. It is in the file `%s`. Check whether you still have to wait. If you do, declare it again with `dispatch task wait`.", path))
	}
	if len(notices) == 0 {
		return text
	}
	return strings.Join(notices, "\n") + "\n\n" + text
}

func taskReportDoesNotCount(answer *launcherwire.SavedAnswer) bool {
	if answer == nil || answer.Status >= 300 {
		return true
	}
	var receipt report.Receipt
	return json.Unmarshal([]byte(answer.Body), &receipt) == nil && receipt.Status == "historical"
}
