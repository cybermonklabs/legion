package agentrun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const lateReceipt = "historical"

type savedRequest struct {
	key         string
	path        string
	request     launcherwire.SavedRequest
	issue       string
	attempt     string
	launch      uint64
	number      uint64
	savedAt     time.Time
	wakeAt      time.Time
	ownJob      bool
	passed      bool
	earlier     bool   // Only of a report: a wait is of the launch that its file names.
	over        string // Why a wait does not count any more, and empty while it counts.
	overForHold string // over without passed: why a wait holds the actor no more (stands).
	unreadable  error
	failure     error
	kept        bool
	answered    bool
	refused     bool
	answer      launcherwire.SavedAnswer
	receipt     string
}

func (s savedRequest) report() bool {
	_, is := s.request.(launcherwire.SavedReport)
	return is
}

func (s savedRequest) wait() bool {
	_, is := s.request.(launcherwire.SavedWait)
	return is
}

func (s savedRequest) of(launch journal.Launch) bool {
	return s.attempt != "" && s.attempt == launch.Attempt && s.launch == launch.Number
}

func (s savedRequest) unsent() bool {
	return s.request != nil && !s.answered && !s.earlier && s.over == "" && !errors.Is(s.failure, ErrNoLogin)
}

// stands says of a wait that it still holds the actor: its time has not passed, nothing later of its launch is saved,
// its launch is the agent's, and Dispatch did not refuse it. An unanswered wait stands too, and so does one that the
// launcher sends no more because the agent has worked in a later turn (passed): Dispatch ends that wait only once the
// daemon has the end of that later turn, and until then the hold is the runner's (endedEarly).
func (s savedRequest) stands() bool { return s.wait() && s.overForHold == "" && !s.refused }

func (s savedRequest) undecided() bool { return s.unsent() && !errors.Is(s.failure, ErrNotYet) }

func (s savedRequest) countsNot() bool {
	return s.receipt == lateReceipt || s.refused || s.earlier && !s.answered
}

// UnsentReports names the reports in a directory of saved requests that the run whose login was made at
// loginMade saved, and that have no final answer: an answer file that DecodeSavedAnswer does not take is none, as
// the sender sends its report again. A file that cannot be read is no report, because nobody can send it. A
// directory that is not there holds none.
func UnsentReports(directory string, loginMade time.Time) (unsent []launcherwire.SavedReport, err error) {
	keys, err := savedKeys(directory)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if data, err := readSaved(directory, key+launcherwire.SavedAnswerSuffix); err == nil {
			if _, err := DecodeSavedAnswer(data); err == nil {
				continue
			}
		}
		data, err := readSaved(directory, key+launcherwire.SavedRequestSuffix)
		if OutOfReach(err) {
			return nil, fmt.Errorf("read the saved request %s: %w", key, err)
		}
		request, _ := launcherwire.DecodeSavedRequest(data)
		if report, is := request.(launcherwire.SavedReport); is && !report.SavedAt.Before(loginMade) {
			report.Key = key
			unsent = append(unsent, report)
		}
	}
	return unsent, nil
}

// whyOver says why a wait does not count any more, and gives "" while it counts. later are the requests that were
// saved after it, and launch is the one that the agent has now. What it says is true for one moment, so each user
// reads the files and asks again when it needs to know.
func whyOver(wait savedRequest, later []savedRequest, launch journal.Launch, programRuns bool, now time.Time) string {
	sameLaunch := func(other savedRequest) bool { return other.attempt == wait.attempt && other.launch == wait.launch }
	switch {
	case wait.attempt != launch.Attempt || wait.launch != launch.Number:
		return "the agent has another launch or none"
	case !wait.wakeAt.IsZero() && !wait.wakeAt.After(now):
		return "its time has passed"
	case slices.ContainsFunc(later, sameLaunch):
		return "a later report or wait of its launch is saved"
	case wait.passed:
		return "the agent has worked in a later turn"
	case wait.ownJob && !programRuns:
		return "the job that it waits for ended with the program of the agent"
	}
	return ""
}

// endedEarly says that the daemon has what makes Dispatch end the wait with this key before its time, as the
// daemon's own rule reads it (store.TurnStartedAfterRequest): it has confirmed the end of the turn that saved the
// wait, and the end of a later turn of the same conversation that was no compaction. The runner sends the ends in
// their order and stops at the first that the daemon does not confirm (tell), so a later end that the daemon has
// confirmed says that it has the earlier one too. Until then the wait holds here, also after the agent began that
// later turn, so that no moment is left in which neither the launcher nor the daemon holds the actor for it.
func (r *runner) endedEarly(key string) bool {
	own, found := r.journal.EndWith(key)
	if !found {
		return false
	}
	later, known := r.journal.EndsAfter(own.Turn)
	return known && slices.ContainsFunc(later, func(end journal.End) bool { return end.Confirmed && !end.Compaction })
}

// inOrder puts the requests in the order in which they were saved, which their numbers give, and says of each wait
// whether it still counts. Only requests without a number, or with the same one from two commands at one time, need
// the clock.
func inOrder(requests []savedRequest, launch journal.Launch, programRuns bool, now time.Time) {
	slices.SortFunc(requests, func(a, b savedRequest) int {
		return cmp.Or(cmp.Compare(a.number, b.number), a.savedAt.Compare(b.savedAt), cmp.Compare(a.key, b.key))
	})
	for i := range requests {
		if requests[i].wait() {
			requests[i].over = whyOver(requests[i], requests[i+1:], launch, programRuns, now)
			unpassed := requests[i]
			unpassed.passed = false
			requests[i].overForHold = whyOver(unpassed, requests[i+1:], launch, programRuns, now)
		}
	}
}

// OutOfReach says that a file could not be read now, which says nothing about the file.
func OutOfReach(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOMEM)
}

func (r *runner) savedKeys() ([]string, error) { return savedKeys(r.settings.Saved) }

func savedKeys(directory string) (keys []string, err error) {
	names, err := rolefile.ReadNames(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the saved requests: %w", err)
	}
	for _, name := range names {
		key, found := strings.CutSuffix(name, launcherwire.SavedRequestSuffix)
		if found && name != launcherwire.TaskFile && !strings.HasSuffix(name, launcherwire.SavedAnswerSuffix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (r *runner) savedRequests() (requests []savedRequest, all bool) {
	keys, err := r.savedKeys()
	if err != nil {
		r.log.Error("nobody knows which requests are saved", "error", err)
		return nil, false
	}
	all = true
	for _, key := range keys {
		request, err := r.savedRequest(key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if OutOfReach(err) {
			r.log.Error("a saved request cannot be read now", "key", key, "error", err)
			all = false
			continue
		}
		if err != nil {
			request = r.notReadable(key, err)
		}
		requests = append(requests, request)
	}
	state, err := r.taskState()
	launch, started := taskLaunch(state)
	if !started {
		launch = journal.Launch{}
	}
	inOrder(requests, launch, !r.programEnded.Load(), time.Now())
	all = all && !OutOfReach(err)
	return requests, all
}

func (r *runner) savedRequest(key string) (savedRequest, error) {
	path := filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
	data, err := readSaved(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
	if err != nil {
		return savedRequest{}, err
	}
	request, err := launcherwire.DecodeSavedRequest(data)
	if err != nil {
		return savedRequest{}, err
	}
	saved := savedRequest{key: key, path: path, request: request}
	switch request := request.(type) {
	case launcherwire.SavedReport:
		saved.issue, saved.attempt, saved.launch, saved.savedAt = request.Issue, request.Attempt, request.Launch, request.SavedAt
		saved.number, saved.earlier = request.Number, request.SavedAt.Before(r.settings.LoginMade)
	case launcherwire.SavedWait:
		saved.issue, saved.attempt, saved.launch, saved.savedAt = request.Issue, request.Attempt, request.Launch, request.SavedAt
		saved.number, saved.ownJob = request.Number, request.OwnJob
		saved.passed = r.journal != nil && r.journal.WorkedSince(key)
		var body struct {
			Wait struct {
				WakeAt time.Time `json:"wake_at"`
			} `json:"task_wait"`
		}
		_ = json.Unmarshal([]byte(request.Body), &body)
		saved.wakeAt = body.Wait.WakeAt
	}
	r.readAnswer(&saved)
	return saved, nil
}

func (r *runner) notReadable(key string, cause error) savedRequest {
	saved := savedRequest{key: key, path: filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix), unreadable: cause}
	r.readAnswer(&saved)
	if !saved.answered {
		r.log.Error("a saved request cannot be read", "key", key, "error", cause)
	}
	return saved
}

// try is what came of the last send of a saved request. The answer counts from here on, also while the disk does not
// take it.
type try struct {
	answer launcherwire.SavedAnswer
	err    error
}

func (r *runner) readAnswer(saved *savedRequest) {
	answer, err := r.savedAnswer(saved.key)
	saved.kept = err == nil
	if last, tried := r.tries.Load(saved.key); tried && !saved.kept {
		answer, saved.failure = last.(try).answer, last.(try).err
		err = saved.failure
	}
	if err != nil {
		return
	}
	saved.answered, saved.answer, saved.refused = true, answer, answer.Status/100 != 2
	if answer.Status == http.StatusOK {
		var receipt struct{ Status string }
		_ = json.Unmarshal([]byte(answer.Body), &receipt)
		saved.receipt = receipt.Status
	}
}

func (r *runner) savedAnswer(key string) (launcherwire.SavedAnswer, error) {
	data, err := readSaved(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	return DecodeSavedAnswer(data)
}

// DecodeSavedAnswer reads an answer file as the sender and the launcher's read of saved reports both
// take it: a launcherwire.SavedAnswer with an HTTP status, 100 to 599, and the clock of the answer.
// Anything else is no final answer, so its request stays unanswered and holds the actor's disk.
func DecodeSavedAnswer(data []byte) (launcherwire.SavedAnswer, error) {
	var answer launcherwire.SavedAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	switch {
	case answer.Status < 100 || answer.Status > 599:
		return launcherwire.SavedAnswer{}, fmt.Errorf("the saved answer has the status %d, which is no HTTP status", answer.Status)
	case answer.At.IsZero():
		return launcherwire.SavedAnswer{}, errors.New("the saved answer has no clock")
	}
	return answer, nil
}

func readSaved(directory, name string) ([]byte, error) {
	if filepath.Base(name) != name {
		return nil, fmt.Errorf("%q is no name of a file in %s", name, directory)
	}
	dir, err := rolefile.OpenDir(directory)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readIn(dir, name)
}

func readIn(dir *os.File, name string) ([]byte, error) {
	file, err := rolefile.OpenRegular(int(dir.Fd()), name, filepath.Join(dir.Name(), name), unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

func (r *runner) count(t *turn) error {
	if t.counted {
		return nil
	}
	keys, err := r.savedKeys()
	for _, before := range append(slices.Clone(r.queue), r.turn) {
		if before != nil && before.counted {
			keys = slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(before.keys, key) && !r.journal.Given(key) })
		}
	}
	t.keys, t.counted = keys, err == nil
	return err
}

func (r *runner) countEarly(t *turn) {
	if err := r.count(t); err != nil {
		r.log.Error("the saved requests of the turn are not known yet", "turn", t.id, "error", err)
	}
}

func (r *runner) holdsBack(key string) bool {
	if _, err := r.savedAnswer(key); err == nil {
		return false
	}
	request, err := r.savedRequest(key)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	if !request.wait() {
		return request.undecided()
	}
	requests, all := r.savedRequests() // Only the whole list says whether a wait still counts.
	return !all || slices.ContainsFunc(requests, func(each savedRequest) bool { return each.key == key && each.undecided() })
}

// forwardSaved sends the reports or the waits. At most one wait counts at a time, so none gets old behind another.
func (r *runner) forwardSaved(ctx context.Context, waits bool) (left bool) {
	requests, all := r.savedRequests()
	left = !all
	for _, request := range requests {
		if request.wait() != waits || request.kept || request.earlier || request.over != "" {
			continue
		}
		if _, err := r.forward(ctx, request); err != nil {
			r.log.Warn("a saved request has no final answer yet", "key", request.key, "error", err)
			left = true
		}
	}
	return left
}

func (r *runner) forward(ctx context.Context, request savedRequest) (launcherwire.SavedAnswer, error) {
	answer, err := r.savedAnswer(request.key)
	if err == nil {
		return answer, nil
	}
	var status int
	var body string
	if request.request == nil {
		status, body, err = unreadableAnswer(request)
	} else {
		if !request.answered {
			request.answer, request.failure = r.sendRequest(ctx, request)
		}
		status, body, err = request.answer.Status, request.answer.Body, request.failure
	}
	refused := err == nil && status/100 != 2
	if refused {
		if answer, err := r.savedAnswer(request.key); err == nil {
			return answer, nil
		}
		if r.journal == nil { // Only a journal can owe it to the agent, so the disk gets no answer yet.
			return request.answer, nil
		}
		err = r.failure(r.journal.Owe(refusalMessage(request.key), legionacp.ActorLegion))
	}
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	answer = launcherwire.SavedAnswer{Status: status, Body: body, At: time.Now().UTC().Truncate(time.Second)}
	if !request.answer.At.IsZero() {
		answer.At = request.answer.At
	}
	first, err := r.saveAnswer(request.key, answer)
	if err == nil && !first {
		return r.savedAnswer(request.key)
	}
	if refused {
		r.mu.Lock()
		r.gotAt[request.key] = answer.At
		r.notify()
		r.mu.Unlock()
	}
	return answer, err
}

func (r *runner) sendRequest(ctx context.Context, request savedRequest) (launcherwire.SavedAnswer, error) {
	status, body, err := r.dispatch.Send(ctx, request.key, request.request)
	if errors.Is(err, ErrNoLogin) && !r.isClosing() {
		err = errors.New(err.Error())
	}
	answer := launcherwire.SavedAnswer{Status: status, Body: body, At: time.Now().UTC().Truncate(time.Second)}
	r.tries.Store(request.key, try{answer, err})
	if err == nil {
		r.log.Info("a saved request has its final answer", "key", request.key, "wait", request.wait(),
			"issue", request.issue, "attempt", request.attempt, "launch", request.launch, "status", status)
	}
	return answer, err
}

func unreadableAnswer(request savedRequest) (status int, body string, err error) {
	said, err := json.Marshal(map[string]string{
		"code": "SAVED_REPORT_NOT_READABLE", "error": fmt.Sprintf("the launcher cannot read this file: %v", request.unreadable),
	})
	return http.StatusBadRequest, string(said), err
}

func (r *runner) saveAnswer(key string, answer launcherwire.SavedAnswer) (first bool, err error) {
	data, err := json.Marshal(answer)
	if err != nil {
		return false, err
	}
	dir, err := rolefile.OpenDir(r.settings.Saved)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	dirfd := int(dir.Fd())
	file, err := rolefile.CreateTemp(dirfd, r.settings.Saved, key+".tmp.")
	if err != nil {
		return false, err
	}
	temporary := filepath.Base(file.Name())
	defer func() { _ = rolefile.Unlinkat(dirfd, temporary, 0) }()
	_, err = file.Write(data)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return false, err
	}
	name, op := key+launcherwire.SavedAnswerSuffix, "link"
	err = unix.Linkat(dirfd, temporary, dirfd, name, 0)
	if errors.Is(err, unix.EEXIST) {
		// An answer file that DecodeSavedAnswer takes is the first final answer, and stays. Any other file is no
		// answer, and the final answer replaces it, so that the report does not hold the actor's disk for ever.
		held, unread := readIn(dir, name)
		if unread == nil {
			if _, err := DecodeSavedAnswer(held); err == nil {
				return false, nil
			}
		}
		op, err = "rename", unix.Renameat(dirfd, temporary, dirfd, name)
	}
	if err != nil {
		return false, &os.LinkError{Op: op, Old: file.Name(), New: filepath.Join(r.settings.Saved, name), Err: err}
	}
	return true, dir.Sync()
}

func (r *runner) dropSaved() {
	state, err := r.taskState()
	if err != nil {
		return
	}
	launch, _ := taskLaunch(state)
	if launch.Attempt == "" {
		launch = r.left
	}
	requests, _ := r.savedRequests()
	counts := counted(requests)
	counts[""] = len(counts) > 0
	for _, request := range requests {
		stays := (request.wait() || request.countsNot()) && !counts[request.attempt] &&
			(launch.Attempt == "" || request.attempt == "" || launch.Attempt == request.attempt)
		settled := request.answered || request.over != ""
		if stays || request.of(launch) || !request.earlier && (!settled || !r.journal.Given(request.key)) {
			continue
		}
		answer := strings.TrimSuffix(request.path, launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
		if err := errors.Join(rolefile.Remove(request.path), rolefile.Remove(answer)); err != nil {
			r.log.Error("an answered request stays on the disk", "key", request.key, "error", err)
		}
	}
}

func makeSaved(path string) error {
	parent, err := rolefile.OpenDir(filepath.Dir(path))
	if err != nil {
		return journal.Refusal(fmt.Errorf("make the directory of the saved requests: %w", err))
	}
	defer parent.Close()
	if err := rolefile.Mkdirat(int(parent.Fd()), filepath.Base(path), 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("make the directory of the saved requests: %w", &fs.PathError{Op: "mkdir", Path: path, Err: err})
	}
	fd, err := rolefile.OpenDirectory(int(parent.Fd()), filepath.Base(path), path)
	if err != nil {
		return journal.Refusal(fmt.Errorf("make the directory of the saved requests: %w", err))
	}
	_ = unix.Close(fd)
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync the directory above the saved requests: %w", err)
	}
	return nil
}
