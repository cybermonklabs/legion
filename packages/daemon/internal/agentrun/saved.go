package agentrun

import (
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
	"golang.org/x/sys/unix"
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
		if _, err := readSaved(directory, key+launcherwire.SavedAnswerSuffix); err == nil {
			continue
		}
		data, _ := readSaved(directory, key+launcherwire.SavedRequestSuffix)
		request, _ := launcherwire.DecodeSavedRequest(data)
		if _, wait := request.(launcherwire.SavedWait); !wait {
			unsent++
		}
	}
	return unsent, nil
}

func (r *runner) savedKeys() ([]string, error) { return savedKeys(r.settings.Saved) }

func savedKeys(directory string) (keys []string, err error) {
	names, err := rolefile.ReadNames(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the saved requests: %w", err)
	}
	for _, name := range names {
		key, found := strings.CutSuffix(name, launcherwire.SavedRequestSuffix)
		if found && !strings.HasSuffix(name, launcherwire.SavedAnswerSuffix) {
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
	data, err := readSaved(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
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
	data, err := readSaved(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	var answer launcherwire.SavedAnswer
	err = json.Unmarshal(data, &answer)
	return answer, err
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
		status, body, err = r.daemon.DeclareWait(ctx, saved)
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
		err = r.failure(r.journal.Owe(refusalMessage(request.key), legionacp.ActorLegion))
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
		held, unread := readIn(dir, name)
		if unread == nil && json.Unmarshal(held, new(launcherwire.SavedAnswer)) == nil {
			return false, nil
		}
		op, err = "rename", unix.Renameat(dirfd, temporary, dirfd, name)
	}
	if err != nil {
		return false, &os.LinkError{Op: op, Old: file.Name(), New: filepath.Join(r.settings.Saved, name), Err: err}
	}
	return true, dir.Sync()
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
