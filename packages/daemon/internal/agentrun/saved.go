package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"golang.org/x/sys/unix"
)

const lockAgain = 100 * time.Millisecond

var errLeftAlone = errors.New("no saved wait has this key")

type savedRequest struct {
	key      string
	path     string
	request  launcherwire.SavedRequest
	savedAt  time.Time
	answered bool
}

func (r *runner) savedKeys() (map[string]bool, error) {
	files, err := os.ReadDir(r.settings.Saved)
	if err != nil {
		return nil, fmt.Errorf("read the saved requests: %w", err)
	}
	keys := make(map[string]bool)
	for _, file := range files {
		key, found := strings.CutSuffix(file.Name(), launcherwire.SavedRequestSuffix)
		if found && !strings.HasSuffix(file.Name(), launcherwire.SavedAnswerSuffix) {
			keys[key] = true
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
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		request, err := r.savedRequest(key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			r.log.Error("a saved request cannot be read", "key", key, "error", err)
			all = false
			continue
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
	saved := savedRequest{key: key, path: path, request: request}
	switch request := request.(type) {
	case launcherwire.SavedReport:
		saved.savedAt = request.SavedAt
	case launcherwire.SavedWait:
		saved.savedAt = request.SavedAt
	}
	_, err = r.savedAnswer(key)
	saved.answered = err == nil
	return saved, nil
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
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if !r.known[key] && (r.known != nil || !r.isOlder(key, t)) {
			t.saved = append(t.saved, key)
		}
	}
	t.counted, r.known = true, keys
	return nil
}

func (r *runner) countEarly(t *turn) {
	if err := r.count(t); err != nil {
		r.log.Error("the saved requests of the turn are not known yet", "turn", t.id, "error", err)
	}
}

func (r *runner) learnKeys() {
	keys, err := r.savedKeys()
	if err != nil {
		r.log.Error("the saved requests from before a turn are not known", "error", err)
		return
	}
	r.known = keys
}

func (r *runner) isOlder(key string, t *turn) bool {
	ends := r.journal.Ends()
	if slices.ContainsFunc(ends, func(end journal.End) bool { return slices.Contains(end.Saved, key) }) {
		return true
	}
	request, err := r.savedRequest(key)
	if err == nil && (request.savedAt.After(t.started) || request.savedAt.Before(t.started.Truncate(time.Second))) {
		return !request.savedAt.After(t.started)
	}
	return len(ends) > 0 && ends[0].Number > 1
}

func (r *runner) holdsBack(key string) bool {
	if _, err := r.savedAnswer(key); err == nil {
		return false
	}
	request, err := r.savedRequest(key)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.log.Error("the end of a turn does not wait for a saved request that cannot be read", "key", key, "error", err)
		}
		return false
	}
	_, wait := request.request.(launcherwire.SavedWait)
	r.mu.Lock()
	defer r.mu.Unlock()
	return !wait || !r.untaken[key]
}

func (r *runner) sendReports(ctx context.Context) (left bool) {
	requests, all := r.savedRequests()
	left = !all
	for _, request := range requests {
		if _, report := request.request.(launcherwire.SavedReport); !report || request.answered {
			continue
		}
		if err := r.host.Run(ctx, Command{
			Argv:        []string{r.settings.Dispatch, "resend", request.path},
			Environment: r.settings.Environment,
			Directory:   r.settings.Directory,
		}); err != nil {
			r.log.Warn("a saved report was not sent", "key", request.key, "error", err)
		}
		if _, err := r.savedAnswer(request.key); err != nil {
			left = true
		}
	}
	return left
}

func (r *runner) sendWaits(ctx context.Context) (left bool) {
	requests, all := r.savedRequests()
	left = !all
	for _, request := range requests {
		if _, wait := request.request.(launcherwire.SavedWait); !wait || request.answered {
			continue
		}
		if _, err := r.sendWait(ctx, request.key); err != nil {
			r.log.Warn("a saved wait has no final answer yet", "key", request.key, "error", err)
			left = true
		}
	}
	return left
}

func (r *runner) sendWait(ctx context.Context, key string) (launcherwire.SavedAnswer, error) {
	var answer launcherwire.SavedAnswer
	file, err := os.Open(filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix))
	if err != nil {
		return answer, err
	}
	defer func() { _ = file.Close() }()
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return answer, fmt.Errorf("lock the saved wait: %w", err)
		}
		select {
		case <-ctx.Done():
			return answer, ctx.Err()
		case <-time.After(lockAgain):
		}
	}
	saved, err := r.savedRequest(key)
	if err != nil {
		return answer, err
	}
	if saved.answered {
		return r.savedAnswer(key)
	}
	wait, ok := saved.request.(launcherwire.SavedWait)
	if !ok {
		return answer, errLeftAlone
	}
	status, body, err := r.daemon.DeclareWait(ctx, wait)
	if untaken := errors.Is(err, ErrWaitNotTaken); untaken || ctx.Err() == nil {
		r.mu.Lock()
		r.untaken[key] = untaken
		r.mu.Unlock()
	}
	if err != nil {
		return answer, err
	}
	answer = launcherwire.SavedAnswer{Status: status, Body: body, At: time.Now().UTC().Truncate(time.Second)}
	return answer, r.saveAnswer(key, answer)
}

func (r *runner) saveAnswer(key string, answer launcherwire.SavedAnswer) error {
	data, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(r.settings.Saved, key+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)); err != nil {
		return err
	}
	directory, err := os.Open(r.settings.Saved)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func (r *runner) dropWaits() {
	requests, _ := r.savedRequests()
	for _, request := range requests {
		if _, wait := request.request.(launcherwire.SavedWait); !wait || !request.answered {
			continue
		}
		answer := strings.TrimSuffix(request.path, launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
		if err := errors.Join(os.Remove(request.path), os.Remove(answer)); err != nil {
			r.log.Error("an answered wait stays on the disk", "key", request.key, "error", err)
		}
	}
}
