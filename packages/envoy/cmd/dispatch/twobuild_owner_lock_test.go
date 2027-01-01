//go:build twobuild && testhooks

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	previousApplication = "dispatch-previous-build"
	currentApplication  = "dispatch-current-build"
)

var (
	previousWriters = []string{previousApplication, issuekit.IssuePatchApplicationName}
	currentWriters  = []string{currentApplication, issuekit.IssuePatchApplicationName}
)

var ownerLockStatement = regexp.MustCompile(`pg_advisory_xact_lock|public\.owner_lock\(`)

func (b *twoBuilds) startNamed(t *testing.T, previous bool, application string, env ...map[string]string) *dispatchProcess {
	t.Helper()
	values := map[string]string{}
	for _, more := range env {
		maps.Copy(values, more)
	}
	url := b.databaseURL(t) + "&application_name=" + application
	if previous {
		options := b.options(values)
		options.WebDist = b.build.path("web")
		b.a = b.build.executable().start(t, url, options)
		waitTwoBuildHealthy(t, b.a)
		return b.a
	}
	b.b = b.launchCurrent(t, url, values)
	waitTwoBuildReady(t, b.b)
	return b.b
}

type buildSide struct {
	name, application string
	writers           []string
}

func (b *twoBuilds) sideOf(process *dispatchProcess) buildSide {
	if process == b.previous() {
		return buildSide{b.previousName(), previousApplication, previousWriters}
	}
	return buildSide{b.currentName(), currentApplication, currentWriters}
}

type crossBuildWrite struct {
	process      *dispatchProcess
	method, path string
	body         string
}

func (w crossBuildWrite) send() <-chan httpAnswer { return w.sendAs(asUser(dispatchTestLogin)) }

func (w crossBuildWrite) sendAs(header http.Header) <-chan httpAnswer {
	answered := make(chan httpAnswer, 1)
	go func() {
		answer, err := w.process.trySend(w.method, w.path, w.body, header)
		if err != nil {
			answer = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		answered <- answer
	}()
	return answered
}

func awaitAnswer(t *testing.T, answered <-chan httpAnswer, what string) httpAnswer {
	t.Helper()
	return testwait.Receive(t, what+" to answer", answered)
}

func awaitedLockType(t *testing.T, database *store.Store, pid uint32) string {
	t.Helper()
	var lockType string
	if err := database.Pool.QueryRow(context.Background(), `select locktype from pg_locks where pid = $1 and not granted`, pid).Scan(&lockType); err != nil {
		t.Fatalf("read the lock backend %d waits on: %v", pid, err)
	}
	return lockType
}

func raceAcrossBuilds(t *testing.T, builds *twoBuilds, issue string, first, second crossBuildWrite) (httpAnswer, httpAnswer, string) {
	t.Helper()
	firstSide, secondSide := builds.sideOf(first.process), builds.sideOf(second.process)
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	firstAnswered := first.send()
	firstPID, _ := queuedBackend(t, builds.database, holder, firstSide.writers, ownerLockStatement)
	secondAnswered := second.send()
	secondPID, waitingOn := queuedBackend(t, builds.database, holder, secondSide.writers, ownerLockStatement, firstPID)
	if secondPID == firstPID {
		t.Fatalf("both writes queued on backend %d, want different backends", firstPID)
	}
	for _, queued := range []struct {
		pid  uint32
		name string
	}{{firstPID, firstSide.name}, {secondPID, secondSide.name}} {
		if lockType := awaitedLockType(t, builds.database, queued.pid); lockType != "advisory" {
			t.Errorf("the %s's write waits on a %s lock behind the issue's owner lock the test holds, want an advisory lock: neither build takes the issue's row before its write phase",
				queued.name, lockType)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return awaitAnswer(t, firstAnswered, "the "+firstSide.name+"'s write of the race, once the lock on the issue was let go,"),
		awaitAnswer(t, secondAnswered, "the "+secondSide.name+"'s write of the race, once the lock on the issue was let go,"),
		waitingOn
}

func TestTwoBuildsSerialiseOneOwnersWritersBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startNamed(t, true, previousApplication)
	if protocol := registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName()); protocol != store.OwnerLockProtocol {
		t.Fatalf("the %s registers owner lock protocol %d; want %d, this tree's, so it can serve beside this tree",
			builds.previousName(), protocol, store.OwnerLockProtocol)
	}
	current := builds.startNamed(t, false, currentApplication)
	project := uniqueProjectKey(t, "OWN")
	current.createProject(t, project, "Owner locks")

	t.Run("this build's conditional PATCH beside the previous build's PATCH", func(t *testing.T) {
		issue, _ := current.createIssueIn(t, project, "Retitled by both builds", "A spec.\n")
		var sequence int64
		if err := builds.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		const previousTitle, currentTitle = "Retitled by the previous build", "Retitled by this build"
		first, second, waitingOn := raceAcrossBuilds(t, builds, issue,
			crossBuildWrite{process: previous, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"title":"` + previousTitle + `"}`},
			crossBuildWrite{process: current, method: http.MethodPatch, path: "/api/v1/issues/" + issue,
				body: fmt.Sprintf(`{"title":%q,"expected_sequence":%d}`, currentTitle, sequence)})
		t.Logf("this build's PATCH waited in %q", waitingOn)
		if first.status != http.StatusOK {
			t.Fatalf("the %s's PATCH answered %s", builds.previousName(), first)
		}
		if second.status != http.StatusConflict || second.code() != "ISSUE_CHANGED" {
			t.Errorf("this build's PATCH conditional on sequence %d, sent while the %s's PATCH that moved it was under way, answered %s; want 409 ISSUE_CHANGED, as it answers once that PATCH has committed",
				sequence, builds.previousName(), second)
		}
		var title string
		if err := builds.database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, issue).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title != previousTitle {
			t.Errorf("the issue's title is %q, want the %s's %q: this build read the sequence before that PATCH committed and wrote over it",
				title, builds.previousName(), previousTitle)
		}
	})

	labels := map[*dispatchProcess]string{previous: "previous-build", current: "current-build"}
	for _, order := range []struct {
		name          string
		first, second *dispatchProcess
	}{
		{"the previous build's label beside this build's labels_add", previous, current},
		{"this build's label beside the previous build's labels_add", current, previous},
	} {
		t.Run(order.name, func(t *testing.T) {
			issue, _ := current.createIssueIn(t, project, "Labelled by both builds", "A spec.\n")
			adds := func(process *dispatchProcess) crossBuildWrite {
				return crossBuildWrite{process: process, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["` + labels[process] + `"]}`}
			}
			first, second, waitingOn := raceAcrossBuilds(t, builds, issue, adds(order.first), adds(order.second))
			firstName, secondName := builds.buildName(order.first), builds.buildName(order.second)
			t.Logf("the %s's labels_add waited in %q", secondName, waitingOn)
			if first.status != http.StatusOK || second.status != http.StatusOK {
				t.Fatalf("the %s's PATCH answered %s and the %s's %s", firstName, first, secondName, second)
			}
			var stored []string
			if err := builds.database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, issue).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(stored, labels[order.first]) || !slices.Contains(stored, labels[order.second]) {
				t.Errorf("the issue's labels are %v; want both builds': the %s read the labels before the %s's commit and wrote over them",
					stored, secondName, firstName)
			}
		})
	}
}
