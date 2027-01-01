package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

type judgeReadDeadline struct {
	context.Context
	at time.Time
}

func (c judgeReadDeadline) Deadline() (time.Time, bool) { return c.at, true }

func TestAnUnarmedJudgeRunReadKeepsItsOwnTenSecondBound(t *testing.T) {
	t.Parallel()
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example", JudgeDispatchExchangeTokenFile: filepath.Join(t.TempDir(), "unused")}, "https://broker.example", roundtrip.Func(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected exchange")
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	var deadline time.Time
	var bounded bool
	dispatch.reader.HTTP.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		deadline, bounded = r.Context().Deadline()
		return nil, errors.New("deadline inspected")
	})
	started := time.Now()
	if _, err := dispatch.reader.Issue(context.Background(), "EX-42"); err == nil {
		t.Fatal("deadline inspection unexpectedly read an issue")
	}
	if !bounded || deadline.Before(started.Add(10*time.Second)) || deadline.After(time.Now().Add(10*time.Second)) {
		t.Fatalf("read deadline=%s present=%t; want its own 10s guard", deadline, bounded)
	}
	runDeadline := time.Now().Add(35 * time.Second)
	controlled, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := judgeReadDeadline{Context: controlled, at: runDeadline}
	entered := make(chan context.Context, 1)
	dispatch.reader.HTTP.Timeout = 0
	dispatch.reader.HTTP.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	done := make(chan error, 1)
	go func() { _, err := dispatch.reader.Issue(run, "EX-42"); done <- err }()
	ctx := testwait.Receive(t, "the unarmed judge-run issue read", entered)
	if got, bounded := ctx.Deadline(); !bounded || !got.Equal(runDeadline) || run.Err() != nil {
		t.Fatalf("controlled read deadline=%s present=%t run error=%v; want the live reported run parent", got, bounded, run.Err())
	}
	cancel()
	if err := testwait.Receive(t, "the canceled unarmed read", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("read = %v; want parent cancellation", err)
	}
}

func TestTheSharedJudgeReaderPreservesTheNearerDispatchPhase(t *testing.T) {
	t.Parallel()
	for _, armed := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "armed none"}[armed], func(t *testing.T) {
			started := time.Now()
			parent, cancel := requests.JudgeDispatchOn(context.Background(), clock.Real(), time.Now().Add(35*time.Second))
			defer cancel()
			if at, bounded := parent.Deadline(); !bounded || at.Before(started.Add(5*time.Second)) || at.After(time.Now().Add(5*time.Second)) {
				t.Fatalf("Dispatch phase deadline=%s present=%t; want a 5s parent", at, bounded)
			}
			assertJudgeReadParent(t, parent, cancel, armed, 5*time.Second, false)
		})
	}
}

func TestTheSharedJudgeReaderHonorsTheAssigneeReadsShorterParent(t *testing.T) {
	t.Parallel()
	for _, armed := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "armed none"}[armed], func(t *testing.T) {
			started := time.Now()
			parent, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if at, bounded := parent.Deadline(); !bounded || at.Before(started.Add(3*time.Second)) || at.After(time.Now().Add(3*time.Second)) {
				t.Fatalf("assignee deadline=%s present=%t; want a 3s parent", at, bounded)
			}
			assertJudgeReadParent(t, parent, cancel, armed, 3*time.Second, true)
		})
	}
}

func assertJudgeReadParent(t *testing.T, parent context.Context, cancel context.CancelFunc, armed bool, most time.Duration, assignee bool) {
	t.Helper()
	want, bounded := parent.Deadline()
	cancel()
	if !bounded {
		t.Fatal("the nearer parent has no deadline")
	}
	controlled, cancelRead := context.WithCancel(context.WithoutCancel(parent))
	defer cancelRead()
	parent = judgeReadDeadline{Context: controlled, at: want}
	var timers clock.Clock
	if armed {
		_, timers = testGiveUp(clock.DeadlineAt(time.Time{}, false))
	}
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example", JudgeDispatchExchangeTokenFile: filepath.Join(t.TempDir(), "unused")}, "https://broker.example", roundtrip.Func(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected exchange")
	}), timers)
	if err != nil {
		t.Fatal(err)
	}
	var seen context.Context
	dispatch.reader.HTTP.Transport = judgeHTTP(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		seen = r.Context()
		return nil, errors.New("deadline inspected")
	}), timers).Transport
	if assignee {
		_, err = dispatch.reader.Assignee(parent, "EX-42")
	} else {
		_, err = dispatch.reader.Issue(parent, "EX-42")
	}
	if err == nil || seen == nil {
		t.Fatal("deadline inspection did not reach a failed Dispatch read")
	}
	got, bounded := seen.Deadline()
	if !bounded || !got.Equal(want) || time.Until(got) > most {
		t.Fatalf("read replaced nearer %s parent %s with %s", most, want, got)
	}
	entered := make(chan context.Context, 1)
	dispatch.reader.HTTP.Timeout = 0
	dispatch.reader.HTTP.Transport = judgeHTTP(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	}), timers).Transport
	done := make(chan error, 1)
	go func() {
		var err error
		if assignee {
			_, err = dispatch.reader.Assignee(parent, "EX-42")
		} else {
			_, err = dispatch.reader.Issue(parent, "EX-42")
		}
		done <- err
	}()
	seen = testwait.Receive(t, "the shared Dispatch reader's parent", entered)
	if got, bounded := seen.Deadline(); !bounded || !got.Equal(want) || seen.Err() != nil {
		t.Fatalf("controlled read deadline=%s present=%t error=%v; want the live reported %s parent %s", got, bounded, seen.Err(), most, want)
	}
	cancelRead()
	if err := testwait.Receive(t, "the shared Dispatch read's cancellation", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("read=%v; want parent cancellation", err)
	}
}

func TestTheExistingClusterTestLinkAdmitsTheDiagnostic(t *testing.T) {
	t.Parallel()
	projection := filepath.Join(t.TempDir(), "missing-projection")
	binary, giveUp := brokerGivingUpInCluster(t)
	ran := runAtStart(t, "cluster diagnostic", binary, []string{
		"BROKER_JUDGE_DISPATCH_URL=http://127.0.0.1:1", "BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + projection,
		"BROKER_PUBLIC_URL=http://127.0.0.1:1", "BROKER_LISTEN_ADDR=127.0.0.1:1",
		"BROKER_SECRETS_STORE=memory", "KUBERNETES_SERVICE_HOST=cluster.example", giveUp,
	}, judgeDispatchCheckCommand, "--issue", "EX-42", "--ask", "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a")
	if ran.exit != 1 || strings.Count(ran.stdout, "status=0") != 2 || strings.Contains(ran.stderr, "for tests alone") {
		t.Fatalf("exit=%d output=%s; want admitted read failure", ran.exit, ran.output())
	}
}
