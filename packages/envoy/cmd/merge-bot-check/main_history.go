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
)

// mainCommit is one commit of main's first-parent history as git gives it.
type mainCommit struct {
	SHA         string    `json:"sha"`
	Parents     []string  `json:"parents"`
	CommittedAt time.Time `json:"committed_at"`
}

// checkoutDir is the checkout git reads. Under `bazel run` the working directory is the binary's
// runfiles, and the checkout is BUILD_WORKSPACE_DIRECTORY.
func checkoutDir() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

// firstParentHistory is ref's whole first-parent history in the checkout dir, newest first, in the
// order main reached its commits. It reads every commit and orders nothing by committer date: the
// merge queue committed a group before main moved to it, so committer dates are out of order on
// main, and a reader places each commit by its pull request's merge. run refuses a --main-ref that
// starts with "-" (exit 2), and --end-of-options keeps any ref a ref. A shallow checkout is an
// error: git prints its oldest commit with no parent, as it prints the root.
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
		if len(fields) < 2 || len(fields[0]) != 40 {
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

// mainUpdate is one update of main in GitHub's activity log
// (GET /repos/{repo}/activity?ref=refs/heads/main).
type mainUpdate struct {
	ID        int64     `json:"id"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"activity_type"`
	Actor     *runActor `json:"actor"`
}

// activityLog pages GitHub's activity log of main, newest first, by the cursor in each page's Link
// header. next is the page to read, "" once the log has ended.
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

// compareKey names a force push as GitHub's compare names its range.
func compareKey(update mainUpdate) string { return update.Before + "..." + update.After }

// createdFrom is the before of the update that created main: the all-zero commit.
var createdFrom = strings.Repeat("0", 40)

// historyIndex is, by commit, its place on history, tip first.
func historyIndex(history []mainCommit) map[string]int {
	at := make(map[string]int, len(history))
	for i, commit := range history {
		at[commit.SHA] = i
	}
	return at
}

// forced is whether update moved main to a commit on history from a commit not below it there, as a
// force push does: which commits it brought depends on its merge base (arrivals). The update that
// created main came from createdFrom, and is not forced.
func forced(at map[string]int, update mainUpdate) bool {
	i, found := at[update.After]
	j, below := at[update.Before]
	return found && update.Before != createdFrom && (!below || j <= i)
}

// forcedUpdates is each update of activity that is forced on history.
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

// arrivals is, by commit of history, the update of main that brought it: an update moves main
// from its before to its after, and brings each first-parent commit from after down to, not
// including, before. The update that created main brings its after and every commit below it. A
// force push (forced) brings the commits from after down to, not including, its merge base in
// bases (by compareKey), so a rewind to a commit main held before brings nothing; with no merge
// base recorded, it brings after alone. A commit that two updates bring keeps the newer. A commit
// no update brought, such as one whose update the log lacks, has no arrival.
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
		case update.Before == createdFrom:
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

// landing is when commit reached main: when the update of main that brought it happened, as main's
// activity log records it. Main holds each first-parent commit from that moment, whatever its
// committer date; GitHub stamps a pull request's merged_at up to a second later.
func landing(arrival map[string]mainUpdate, commit string) (time.Time, bool) {
	update, arrived := arrival[commit]
	return update.Timestamp.UTC(), arrived
}

// landedBefore is whether commit reached main before at.
func landedBefore(arrival map[string]mainUpdate, commit string, at time.Time) bool {
	landed, arrived := landing(arrival, commit)
	return arrived && landed.Before(at)
}
