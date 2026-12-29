package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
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

func (r *runner) savedRequests() []savedRequest {
	files, err := os.ReadDir(r.settings.Saved)
	if err != nil {
		r.log.Error("read the saved requests", "error", err)
		return nil
	}
	var requests []savedRequest
	for _, file := range files {
		key, found := strings.CutSuffix(file.Name(), launcherwire.SavedRequestSuffix)
		if !found || strings.HasSuffix(file.Name(), launcherwire.SavedAnswerSuffix) {
			continue
		}
		request, err := r.savedRequest(key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			r.log.Error("a saved request cannot be read", "key", key, "error", err)
			continue
		}
		requests = append(requests, request)
	}
	return requests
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

func (r *runner) savedSince(started time.Time) []string {
	var keys []string
	for _, request := range r.savedRequests() {
		if !request.savedAt.Before(started.Truncate(time.Second)) {
			keys = append(keys, request.key)
		}
	}
	return keys
}

func (r *runner) sendReports(ctx context.Context) (left bool) {
	for _, request := range r.savedRequests() {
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
	for _, request := range r.savedRequests() {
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
	for _, request := range r.savedRequests() {
		if _, wait := request.request.(launcherwire.SavedWait); !wait || !request.answered {
			continue
		}
		answer := strings.TrimSuffix(request.path, launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
		if err := errors.Join(os.Remove(request.path), os.Remove(answer)); err != nil {
			r.log.Error("an answered wait stays on the disk", "key", request.key, "error", err)
		}
	}
}
