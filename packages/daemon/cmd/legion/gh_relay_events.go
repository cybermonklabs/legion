package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/subjectforms"
)

const ghKeyedEventsVar = "LEGION_GH_KEYED_EVENTS"

const ghEventsWaitDeadline = 3

var errGhEventsWaitMissing = errors.New(`this legion has no "legion events wait" command`)

var ghKeyedEventWait = func(ctx context.Context, subject string, since time.Time, rest time.Duration, fields []string) (listenerwire.Envelope, bool, error) {
	if !ghEventsWaitRegistered() {
		return listenerwire.Envelope{}, false, errGhEventsWaitMissing
	}
	legion, err := os.Executable()
	if err != nil {
		return listenerwire.Envelope{}, false, err
	}
	return ghEventsWait(ctx, legion, subject, since, rest, fields)
}

func ghEventsWaitRegistered() bool {
	root := newRoot(io.Discard, io.Discard, workspaceProcess{})
	target, _, err := root.Find([]string{"events", "wait"})
	return err == nil && target != nil && target.CommandPath() == root.CommandPath()+" events wait"
}

func ghEventsWait(ctx context.Context, legion, subject string, since time.Time, rest time.Duration, fields []string) (listenerwire.Envelope, bool, error) {
	var envelope listenerwire.Envelope
	rest = (rest + time.Millisecond - 1).Truncate(time.Millisecond)
	args := append([]string{"events", "wait", "--subject", subject, "--since", since.UTC().Format(time.RFC3339Nano)}, fields...)
	command := exec.CommandContext(ctx, legion, append(args, "--deadline", rest.String())...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == ghEventsWaitDeadline:
		return envelope, false, nil
	case err != nil:
		return envelope, false, fmt.Errorf("legion events wait: %w: %s", err, strings.TrimSpace(stderr.String()))
	case json.Unmarshal(out, &envelope) != nil:
		return envelope, false, errors.New("legion events wait printed no envelope")
	}
	return envelope, true, nil
}

func (k *ghKeyedWrite) awaited(r *ghRelay, upstream *http.Request) (time.Time, bool) {
	deadline, settle, now := k.attempt.Sent.Add(ghKeyedLag), k.attempt.Sent.Add(ghKeyedSettle), k.writes.now()
	subject, fields := k.eventFilter(r.owner.call)
	if subject == "" || !now.Before(deadline) {
		return settle, false
	}
	envelope, found, err := ghKeyedEventWait(upstream.Context(), subject, k.floor(), deadline.Sub(now), fields)
	switch {
	case err != nil && upstream.Context().Err() == nil:
		fmt.Fprintf(k.writes.stderr, "legion gh: could not wait for GitHub's event of an earlier attempt of this write, so the relay reads for it every %s from %s after that attempt's send, as it does with %s unset: %v\n", ghKeyedLook, ghKeyedSettle, ghKeyedEventsVar, err)
		return settle, false
	case err != nil || !found || !k.carries(envelope):
		return deadline, true
	}
	return k.early(), true
}

func (k *ghKeyedWrite) early() time.Time {
	now, settle := k.writes.now(), k.attempt.Sent.Add(ghKeyedSettle)
	if now.Before(settle) {
		return settle
	}
	return now
}

func (k *ghKeyedWrite) eventFilter(call *ghCallRecord) (string, []string) {
	if k.dispatch != nil {
		repository := strings.Split(strings.TrimPrefix(k.dispatch.repo, "/repos/"), "/")
		if len(repository) != 2 || k.dispatch.path == "" {
			return "", nil
		}
		return subjectforms.GithubWorkflowSubject(repository[0], repository[1], path.Base(k.dispatch.path), "requested"), []string{
			"--match", "kind=workflow", "--match", "event=workflow_dispatch", "--match", "head_branch=" + k.dispatch.branch(),
			"--contains", "display_title=" + k.attempt.ID,
		}
	}
	fields := []string{"--match", "kind=comment", "--match", "action=created", "--contains", "body=" + strings.TrimSpace(k.marker())}
	if issue := ghIssueComments.FindStringSubmatch(k.path); issue != nil {
		return subjectforms.GithubRepositoryPrefix(issue[1], issue[2]) + ".*." + issue[3] + ".comment", fields
	}
	if k.path != "" {
		return "", nil
	}
	if owner, name, ok := strings.Cut(call.repository, "/"); ok {
		return subjectforms.GithubRepositoryPrefix(owner, name) + ".*.*.comment", fields
	}
	if call.owner != "" {
		return subjectforms.GithubTopicPrefix + subjectforms.SanitizeSubjectSegment(call.owner) + ".*.*.*.comment", fields
	}
	return "", nil
}

func (k *ghKeyedWrite) carries(envelope listenerwire.Envelope) bool {
	var data struct {
		Kind         string `json:"kind"`
		Action       string `json:"action"`
		Event        string `json:"event"`
		HeadBranch   string `json:"head_branch"`
		DisplayTitle string `json:"display_title"`
		Body         string `json:"body"`
	}
	if json.Unmarshal([]byte(envelope.Payload), &data) != nil {
		return false
	}
	if k.dispatch != nil {
		return data.Kind == "workflow" && data.Action == "requested" && data.Event == "workflow_dispatch" &&
			data.HeadBranch == k.dispatch.branch() && strings.Contains(data.DisplayTitle, k.attempt.ID)
	}
	return data.Kind == "comment" && data.Action == "created" && strings.HasSuffix(data.Body, k.marker())
}
