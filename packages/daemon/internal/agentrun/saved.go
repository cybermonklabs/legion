package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const lateReceipt = "historical"

type savedRequest struct {
	key      string
	path     string
	content  json.RawMessage
	request  launcherwire.SavedRequest
	savedAt  time.Time
	answered bool
	refused  bool
	answer   launcherwire.SavedAnswer
	receipt  string
}

func (s savedRequest) unsentReport() bool {
	_, wait := s.request.(launcherwire.SavedWait)
	return !wait && !s.answered
}

// UnsentReports counts the reports in a directory of saved requests that have no final answer. It
// counts a file that cannot be read too. answered has the keys of those whose answer the caller knows,
// also when it is not on the disk. A directory that is not there holds none.
func UnsentReports(directory string, answered map[string]bool) (unsent int, err error) {
	keys, err := savedKeys(directory)
	if err != nil {
		return 0, err
	}
	for _, key := range keys {
		if answered[key] {
			continue
		}
		if _, err := os.Stat(filepath.Join(directory, key+launcherwire.SavedAnswerSuffix)); err == nil {
			continue
		}
		data, _ := os.ReadFile(filepath.Join(directory, key+launcherwire.SavedRequestSuffix))
		request, _ := launcherwire.DecodeSavedRequest(data)
		if _, wait := request.(launcherwire.SavedWait); !wait {
			unsent++
		}
	}
	return unsent, nil
}

func (r *runner) savedKeys() ([]string, error) { return savedKeys(r.settings.Saved) }

func savedKeys(directory string) (keys []string, err error) {
	files, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the saved requests: %w", err)
	}
	for _, file := range files {
		key, found := strings.CutSuffix(file.Name(), launcherwire.SavedRequestSuffix)
		if found && !strings.HasSuffix(file.Name(), launcherwire.SavedAnswerSuffix) {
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
		if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOMEM) {
			r.log.Error("a saved request cannot be read now", "key", key, "error", err)
			all = false
			continue
		}
		if err != nil {
			if request, err = r.unreadable(key, err); err != nil {
				r.log.Error("nobody can hear of a saved request that cannot be read", "key", key, "error", err)
				all = false
				continue
			}
		}
		requests = append(requests, request)
	}
	return requests, all
}

func (r *runner) savedRequest(key string) (savedRequest, error) {
	path := filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		return savedRequest{}, err
	}
	request, err := launcherwire.DecodeSavedRequest(data)
	if err != nil {
		return savedRequest{}, err
	}
	saved := savedRequest{key: key, path: path, content: data, request: request}
	switch request := request.(type) {
	case launcherwire.SavedReport:
		saved.savedAt = request.SavedAt
	case launcherwire.SavedWait:
		saved.savedAt = request.SavedAt
	}
	r.readAnswer(&saved)
	return saved, nil
}

func (r *runner) unreadable(key string, cause error) (savedRequest, error) {
	saved := savedRequest{key: key, path: filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)}
	var err error
	saved.content, err = json.Marshal(shimwire.UnreadableReport{File: saved.path, Error: cause.Error()})
	r.readAnswer(&saved)
	if !saved.answered {
		r.log.Error("a saved request cannot be read", "key", key, "error", cause)
	}
	return saved, err
}

func (r *runner) readAnswer(saved *savedRequest) {
	answer, err := r.savedAnswer(saved.key)
	if err != nil {
		return
	}
	_, wait := saved.request.(launcherwire.SavedWait)
	saved.answered, saved.answer, saved.refused = true, answer, !wait && answer.Status/100 != 2
	if answer.Status == http.StatusOK {
		var receipt struct{ Status string }
		_ = json.Unmarshal([]byte(answer.Body), &receipt)
		saved.receipt = receipt.Status
	}
}

func (r *runner) savedAnswer(key string) (launcherwire.SavedAnswer, error) {
	var answer launcherwire.SavedAnswer
	data, err := os.ReadFile(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix))
	if err != nil {
		return answer, err
	}
	return answer, json.Unmarshal(data, &answer)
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
	_, wait := request.request.(launcherwire.SavedWait)
	r.mu.Lock()
	defer r.mu.Unlock()
	return !wait || !r.untaken[key]
}

func (r *runner) forwardSaved(ctx context.Context, waits bool) (left bool) {
	requests, all := r.savedRequests()
	left = !all
	for _, request := range requests {
		if _, wait := request.request.(launcherwire.SavedWait); wait != waits || request.answered {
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
	saved, wait := request.request.(launcherwire.SavedWait)
	if wait {
		if err = r.forwardWaitsBefore(ctx, saved); err == nil {
			status, body, err = r.daemon.DeclareWait(ctx, saved)
		}
		if untaken := errors.Is(err, ErrWaitNotTaken); untaken || ctx.Err() == nil {
			r.mu.Lock()
			r.untaken[request.key] = untaken
			r.mu.Unlock()
		}
	} else {
		status, body, err = r.daemon.SendReport(ctx, request.key, request.content)
	}
	refused := err == nil && !wait && status/100 != 2
	if refused {
		if answer, err := r.savedAnswer(request.key); err == nil {
			return answer, nil
		}
		err = r.failure(r.journal.Owe(refusalMessage(request.key)))
	}
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	answer = launcherwire.SavedAnswer{Status: status, Body: body, At: time.Now().UTC().Truncate(time.Second)}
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

func (r *runner) forwardWaitsBefore(ctx context.Context, wait launcherwire.SavedWait) error {
	requests, all := r.savedRequests()
	if !all {
		return errors.New("nobody knows which waits the agent declared before this one")
	}
	for _, request := range requests {
		older, is := request.request.(launcherwire.SavedWait)
		if !is || request.answered || !older.SavedAt.Before(wait.SavedAt) {
			continue
		}
		if _, err := r.forward(ctx, request); err != nil {
			return fmt.Errorf("the wait %s that the agent declared before has no final answer yet: %w", request.key, err)
		}
	}
	return nil
}

func (r *runner) saveAnswer(key string, answer launcherwire.SavedAnswer) (first bool, err error) {
	data, err := json.Marshal(answer)
	if err != nil {
		return false, err
	}
	file, err := os.CreateTemp(r.settings.Saved, key+".*.tmp")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return false, err
	}
	name := filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)
	err = os.Link(file.Name(), name)
	if errors.Is(err, fs.ErrExist) {
		if _, unread := r.savedAnswer(key); unread == nil {
			return false, nil
		}
		err = os.Rename(file.Name(), name)
	}
	if err != nil {
		return false, err
	}
	directory, err := os.Open(r.settings.Saved)
	if err != nil {
		return false, err
	}
	return true, errors.Join(directory.Sync(), directory.Close())
}

func (r *runner) lateReport(launch journal.Launch) (path string) {
	requests, _ := r.savedRequests()
	var newest time.Time
	for _, request := range requests {
		report, _ := request.request.(launcherwire.SavedReport)
		if request.receipt == lateReceipt && report.Attempt == launch.Attempt && report.Launch < launch.Number && !request.savedAt.Before(newest) {
			path, newest = request.path, request.savedAt
		}
	}
	return path
}

func (r *runner) dropSaved() {
	requests, _ := r.savedRequests()
	launch, _ := r.journal.Launch()
	counts := counted(requests)
	counts[""] = len(counts) > 0
	for _, request := range requests {
		report, _ := request.request.(launcherwire.SavedReport)
		stays := (request.receipt == lateReceipt || request.refused) && !counts[report.Attempt] &&
			(launch.Attempt == "" || report.Attempt == "" || launch.Attempt == report.Attempt)
		if stays || !request.answered || r.unheard(request, counts) || !r.journal.Given(request.key) {
			continue
		}
		answer := strings.TrimSuffix(request.path, launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
		if err := errors.Join(os.Remove(request.path), os.Remove(answer)); err != nil {
			r.log.Error("an answered request stays on the disk", "key", request.key, "error", err)
		}
	}
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
