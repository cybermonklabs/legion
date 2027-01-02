package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type mainCommit struct {
	SHA         string    `json:"sha"`
	Parents     []string  `json:"parents"`
	CommittedAt time.Time `json:"committed_at"`
}

func checkoutDir() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

func firstParentHistory(ctx context.Context, dir, ref string) ([]mainCommit, error) {
	fail := func(err error) error { return fmt.Errorf("git log --first-parent %s in %s: %w", ref, dir, err) }
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "log", "--first-parent", "--no-show-signature", "--format=%H %cI %P", "--end-of-options", ref, "--").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fail(err)
	}
	history := []mainCommit{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !commitid.Valid(fields[0]) {
			return nil, fail(fmt.Errorf("a line that is no commit: %q", line))
		}
		at, err := time.Parse(time.RFC3339, fields[1])
		if err != nil {
			return nil, fail(err)
		}
		history = append(history, mainCommit{SHA: fields[0], Parents: fields[2:], CommittedAt: at.UTC()})
	}
	if n := len(history); n > 0 && len(history[n-1].Parents) == 0 {
		shallow, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-shallow-repository").Output()
		if err != nil {
			return nil, fmt.Errorf("git rev-parse --is-shallow-repository in %s: %w", dir, err)
		}
		if strings.TrimSpace(string(shallow)) == "true" {
			return nil, fmt.Errorf("the checkout in %s is shallow: %s's first-parent history stops at %s; fetch all of it", dir, ref, history[n-1].SHA)
		}
	}
	return history, nil
}

type mainUpdate struct {
	ID        int64     `json:"id"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"activity_type"`
	Actor     *runActor `json:"actor"`
}

type activityLog struct {
	c    *apiClient
	next string
}

func (l *activityLog) page(ctx context.Context) ([]mainUpdate, error) {
	b, headers, err := l.c.request(ctx, http.MethodGet, l.next, nil)
	if err != nil {
		return nil, err
	}
	var page []mainUpdate
	if err := json.Unmarshal(b, &page); err != nil || page == nil {
		return nil, fmt.Errorf("GitHub's activity log of main: invalid page")
	}
	if l.next, err = nextLink(headers.Get("Link"), l.c.github); err != nil {
		return nil, err
	}
	if len(page) == 0 && l.next != "" {
		return nil, fmt.Errorf("GitHub's activity log of main: an empty page claims a next page")
	}
	return page, nil
}

func compareKey(update mainUpdate) string { return update.Before + "..." + update.After }

func historyIndex(history []mainCommit) map[string]int {
	at := make(map[string]int, len(history))
	for i, commit := range history {
		at[commit.SHA] = i
	}
	return at
}

func forced(at map[string]int, update mainUpdate) bool {
	i, found := at[update.After]
	j, below := at[update.Before]
	return found && !commitid.Zero(update.Before) && (!below || j <= i)
}

func forcedUpdates(history []mainCommit, activity []mainUpdate) []mainUpdate {
	at := historyIndex(history)
	var pushes []mainUpdate
	for _, update := range activity {
		if forced(at, update) {
			pushes = append(pushes, update)
		}
	}
	return pushes
}

func arrivals(history []mainCommit, activity []mainUpdate, bases map[string]string) map[string]mainUpdate {
	at := historyIndex(history)
	brought := map[string]mainUpdate{}
	for _, update := range activity {
		i, found := at[update.After]
		if !found {
			continue
		}
		end := i + 1
		switch {
		case commitid.Zero(update.Before):
			end = len(history)
		case forced(at, update):
			if j, onHistory := at[bases[compareKey(update)]]; onHistory && j >= i {
				end = j
			}
		default:
			end = at[update.Before]
		}
		for _, commit := range history[i:end] {
			if _, seen := brought[commit.SHA]; !seen {
				brought[commit.SHA] = update
			}
		}
	}
	return brought
}

func landing(arrival map[string]mainUpdate, commit string) (time.Time, bool) {
	update, arrived := arrival[commit]
	return update.Timestamp.UTC(), arrived
}

func landedBefore(arrival map[string]mainUpdate, commit string, at time.Time) bool {
	landed, arrived := landing(arrival, commit)
	return arrived && landed.Before(at)
}
