package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnUnarmedJudgeRunReadKeepsItsOwnTenSecondBound(t *testing.T) {
	t.Parallel()
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example", JudgeDispatchExchangeTokenFile: filepath.Join(t.TempDir(), "unused")}, "https://broker.example", judgeRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected exchange")
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan context.Context, 1)
	dispatch.reader.HTTP.Transport = judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	run, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	started := time.Now()
	done := make(chan error, 1)
	go func() { _, err := dispatch.reader.Issue(run, "EX-42"); done <- err }()
	ctx := testwait.Receive(t, "the unarmed judge-run issue read", entered)
	deadline, bounded := ctx.Deadline()
	if !bounded || deadline.Before(started.Add(10*time.Second)) || deadline.After(time.Now().Add(10*time.Second)) {
		t.Fatalf("read deadline=%s present=%t; want its own 10s guard before the 35s run", deadline, bounded)
	}
	if run.Err() != nil {
		t.Fatalf("read ended its enclosing run: %v", run.Err())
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
			parent, cancel := requests.JudgeDispatchOn(context.Background(), clock.Real(), time.Now().Add(35*time.Second))
			defer cancel()
			assertJudgeReadParent(t, parent, cancel, armed, 5*time.Second, false)
		})
	}
}

func TestTheSharedJudgeReaderHonorsTheAssigneeReadsShorterParent(t *testing.T) {
	t.Parallel()
	for _, armed := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "armed none"}[armed], func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			assertJudgeReadParent(t, parent, cancel, armed, 3*time.Second, true)
		})
	}
}

func assertJudgeReadParent(t *testing.T, parent context.Context, cancel context.CancelFunc, armed bool, most time.Duration, assignee bool) {
	t.Helper()
	var timers clock.Clock
	if armed {
		_, timers = testGiveUp(clock.DeadlineAt(time.Time{}, false))
	}
	dispatch, err := judgeDispatch(config.JudgeDispatchSettings{JudgeDispatchURL: "https://dispatch.example", JudgeDispatchExchangeTokenFile: filepath.Join(t.TempDir(), "unused")}, "https://broker.example", judgeRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected exchange")
	}), timers)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan context.Context, 1)
	dispatch.reader.HTTP.Transport = judgeHTTP(judgeRoundTrip(func(r *http.Request) (*http.Response, error) {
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
	seen := testwait.Receive(t, "the shared Dispatch reader's parent", entered)
	got, bounded := seen.Deadline()
	want, _ := parent.Deadline()
	if !bounded || !got.Equal(want) || time.Until(got) > most {
		t.Fatalf("read replaced nearer %s parent %s with %s", most, want, got)
	}
	cancel()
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
