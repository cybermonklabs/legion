package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type deadlineReader struct {
	*fake.Runtime
	deadline time.Time
	bounded  bool
	kinds    []string
}

func (r *deadlineReader) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.deadline, r.bounded = ctx.Deadline()
	r.kinds = append(r.kinds, githubrate.CallerOf(ctx))
	return r.Runtime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
}

func (r *deadlineReader) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.kinds = append(r.kinds, githubrate.CallerOf(ctx))
	return r.Runtime.WorkspaceWork(ctx, issue, token, mergedHeads)
}

func TestPodUpdateWorkspaceReadsUseTheirOwnCallerKind(t *testing.T) {
	t.Parallel()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	token, err := claim.NewToken("legion", "LEGION-8", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		process runtime.Known
		call    string
	}{
		{name: "launcher", call: "PodWorkspaceWork"},
		{name: "role", process: runtime.Known{Claim: token}, call: "WorkspaceWork"},
	} {
		t.Run(row.name, func(t *testing.T) {
			reader := &deadlineReader{Runtime: fake.NewRuntime()}
			s := &supervision{plan: plan{project: "legion", orphanSweep: time.Minute}, runtime: reader,
				supervisor: &supervisor{store: st}, log: quietLogger()}
			read := s.readPodWorkspace(t.Context(), "LEGION-8", supervise.PodRound("pod-a"), row.process, viaIssue, time.Now(), false)
			if read.err != nil {
				t.Fatal(read.err)
			}
			if got := reader.CallsOf(row.call); len(got) != 1 {
				t.Fatalf("%s was called %d times, want once", row.call, len(got))
			}
			if len(reader.kinds) != 1 || reader.kinds[0] != "pod_update" {
				t.Fatalf("workspace reads ran under the caller kinds %q, want one under pod_update", reader.kinds)
			}
		})
	}
}

type slowWorkspaceReader struct {
	*fake.Runtime
	dirty bool
}

func (r *slowWorkspaceReader) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return runtime.WorkspaceWork{}, ctx.Err()
	case <-timer.C:
		return runtime.WorkspaceWork{PodUID: "pod-a", Head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Changed: r.dirty}, nil
	}
}

func TestRoundWaitsForASlowWorkspaceReadAndKeepsUncommittedWork(t *testing.T) {
	t.Parallel()
	for _, dirty := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "dirty"}[dirty], func(t *testing.T) {
			reader := &slowWorkspaceReader{Runtime: fake.NewRuntime(), dirty: dirty}
			st := outboxTreeStore(t, isolatedOutboxPool(t))
			s := &supervision{
				cfg:     config.Config{SlowCommandTimeout: 10 * time.Millisecond},
				plan:    plan{project: "legion", orphanSweep: 10 * time.Millisecond},
				runtime: reader, supervisor: &supervisor{store: st}, log: quietLogger(),
			}
			read := s.readPodWorkspace(context.Background(), "LEGION-8", supervise.PodRound("pod-a"), runtime.Known{}, viaIssue, time.Now(), false)
			if read.err != nil {
				t.Fatalf("the slow workspace read failed: %v", read.err)
			}
			if kept := roundKeeps("image", read); kept != dirty {
				t.Fatalf("the round keeps the pod = %t for dirty=%t, want %t", kept, dirty, dirty)
			}
		})
	}
}

// The round's read has at least 30 minutes, plus one sweep interval for the round trip. A larger
// configured slow-command budget still applies.
func TestAPodWorkspaceReadIsBoundedByItsRoundBudget(t *testing.T) {
	t.Parallel()
	const sweep = time.Minute
	for _, tc := range []struct {
		slow, want time.Duration
	}{{7 * time.Minute, 30 * time.Minute}, {2 * time.Hour, 2 * time.Hour}} {
		reader := &deadlineReader{Runtime: fake.NewRuntime()}
		st := outboxTreeStore(t, isolatedOutboxPool(t))
		s := &supervision{cfg: config.Config{SlowCommandTimeout: tc.slow}, plan: plan{project: "legion", orphanSweep: sweep}, runtime: reader,
			supervisor: &supervisor{store: st}, log: quietLogger()}
		start := time.Now()
		s.readPodWorkspace(context.Background(), "LEGION-8", supervise.PodRound("pod-a"), runtime.Known{}, viaIssue, start, false)
		if !reader.bounded {
			t.Fatal("the daemon gave the read no deadline")
		}
		end := time.Now()
		if reader.deadline.Before(start.Add(tc.want+sweep)) || reader.deadline.After(end.Add(tc.want+sweep)) {
			t.Fatalf("the daemon gave the read a deadline %v after it began, want %v", reader.deadline.Sub(start), tc.want+sweep)
		}
	}
}
