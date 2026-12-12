package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

// mergeWindowTail is `envoy-dispatch merge-window-tail <owner/name>`: the one removal of the tail
// of a repository's merge queue that comes when a queue cap first applies to it
// (mergewindow.TailRemovals), printed from the window's facts in the database DATABASE_URL names,
// read once, in one read-only transaction, with the repository's effective cap from
// DISPATCH_MERGE_WINDOW_QUEUE_CAPS and the recorded base-branch required checks
// (delivery.ReadWindowTail, the read GET /api/v1/merge-window/repos/{owner}/{name}/tail and GET
// /api/v2/repositories/{owner}/{repo}/merge-window-tail answer too). The effective cap is 0 when no
// cap is configured or those checks do not include the exact name merge-window, and the command
// then plans no removal. It prints when the queue and GitHub
// were last read and when it read them, the queue's length and its cap, the entries GitHub builds a
// merge group for, front first, the entries to take out of the queue, tail first, each by its place
// and pull request, and how to dequeue them (writeWindowTail). It writes nothing and dequeues
// nothing: a role dequeues what it lists, reading each entry again before its dequeue and stopping
// at the first that is no longer QUEUED behind every entry being built. Exit 0 when it lists, the
// list empty included; 1 when the plan lists nothing (no effective cap, GitHub or the queue not read,
// an entry's state not recorded, or the recorded order not GitHub's), when a setting it reads is
// refused, or when the database cannot be read; 2 on a usage error.
func mergeWindowTail(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errOut, "merge-window-tail: name one repository, as owner/name: envoy-dispatch merge-window-tail <owner/name>")
		return 2
	}
	repos, err := mergeWindowRepos(env, false)
	if err != nil {
		fmt.Fprintf(errOut, "merge-window-tail: %v\n", err)
		return 1
	}
	repo := strings.ToLower(strings.TrimSpace(args[0]))
	if !slices.Contains(repos, repo) {
		fmt.Fprintf(errOut, "merge-window-tail: %s is not a repository DISPATCH_MERGE_WINDOW_REPOS names\n", repo)
		return 2
	}
	caps, err := mergeWindowQueueCaps(env, repos)
	if err != nil {
		fmt.Fprintf(errOut, "merge-window-tail: %v\n", err)
		return 1
	}
	databaseURL := env.get("DATABASE_URL")
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "merge-window-tail: DATABASE_URL is required")
		return 1
	}
	if err := pgdsn.Refusal(store.DSNSetting, databaseURL); err != nil {
		fmt.Fprintf(errOut, "merge-window-tail: %v\n", err)
		return 1
	}
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch merge-window-tail")
	if err != nil {
		fmt.Fprintf(errOut, "merge-window-tail: %v\n", pgdsn.ConnectError(store.DSNSetting, databaseURL, err))
		return 1
	}
	defer conn.Close(ctx)
	tail, err := delivery.ReadWindowTail(ctx, conn, repo, caps, time.Now())
	if err != nil {
		fmt.Fprintf(errOut, "merge-window-tail: %v\n", err)
		return 1
	}
	writeWindowTail(out, tail)
	if tail.Refused != "" {
		return 1
	}
	return 0
}

// writeWindowTail writes tail as the command prints it: when the queue and GitHub were read and
// when the plan was made, then why it lists nothing, or the queue's length and its cap, the entries
// being built, the entries to remove, and how to dequeue them.
func writeWindowTail(out io.Writer, tail delivery.WindowTail) {
	queueRead, gitHubRead := "not read yet", "not yet"
	if tail.QueueReadAt != nil {
		queueRead = "read at " + tail.QueueReadAt.UTC().Format(time.RFC3339)
	}
	if tail.GitHubReadAt != nil {
		gitHubRead = "at " + tail.GitHubReadAt.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(out, "merge-window-tail %s: the merge queue as %s, GitHub last read completely %s, this plan made at %s\n",
		tail.Repo, queueRead, gitHubRead, tail.MadeAt.UTC().Format(time.RFC3339))
	if tail.Refused != "" {
		fmt.Fprintf(out, "merge-window-tail %s: lists nothing: %s\n", tail.Repo, tail.Refused)
		return
	}
	entries := fmt.Sprintf("%d entries", tail.QueueEntries)
	if tail.QueueEntries == 1 {
		entries = "1 entry"
	}
	fmt.Fprintf(out, "the queue holds %s and its cap is %d\n", entries, tail.QueueCap)
	writeQueuePlaces(out, "merge groups being built, front first:", tail.Building)
	writeQueuePlaces(out, "remove, tail first:", tail.Remove)
	fmt.Fprintln(out, "before each dequeue, read that entry again: dequeue it only while it is still QUEUED and behind every entry being built; else stop, and run merge-window-tail again")
}

// writeQueuePlaces writes heading and each of places on a line of its own, with its pull request,
// its state and its head commit, the merge group GitHub builds for it, or "none" beside the
// heading where there is no place.
func writeQueuePlaces(out io.Writer, heading string, places []delivery.TailEntry) {
	if len(places) == 0 {
		fmt.Fprintln(out, heading, "none")
		return
	}
	fmt.Fprintln(out, heading)
	for _, p := range places {
		entry := "an entry GitHub names no pull request for"
		if p.Number != 0 {
			entry = fmt.Sprintf("#%d at %s", p.Number, p.Head)
		}
		entry += " (" + p.State + ")"
		if p.Group != "" {
			entry += ", merge group " + p.Group
		}
		if p.AgainstHeld {
			entry += ", put in against a held verdict"
		}
		fmt.Fprintf(out, "  place %d: %s\n", p.Place, entry)
	}
}
