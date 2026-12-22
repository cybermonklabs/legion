package daemon

import (
	"context"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// The recording point of a read is the stream's last sequence when that read begins (spec v21 R6),
// and each pull request a boot reads keeps its own, two of one number in two repositories included
// (the deep audit's finding 1, https://github.com/cybermonklabs/legion/pull/9402#issuecomment-7697108860).
// CAPTURE-1 links acme/widgets#86, its own pull request, and acme/gadgets#86, on a branch of no
// task, and the daemon records neither; the boot reads widgets#86 at stream sequence 11 and
// gadgets#86 at 20, and each is recorded at its own read's point. A synchronize of widgets#86 stored
// at 15 is newer than widgets#86's recording:
//   - kept, reads widgets first: it is kept, and the boot records widgets#86 at 11 and applies it;
//   - kept, reads gadgets first: the same, with the boot's reads the other way round;
//   - live, reads widgets first: it is delivered after the boot, and applies.
//
// Control: key the recording points by the number alone (intake's pointKey without the repository),
// and every run fails: in the two that read widgets first, widgets#86 is recorded at 20 and the
// synchronize does nothing; in the other, gadgets#86 is recorded at 11.
//
//nolint:paralleltest // a test that holds the hooks of #86 would reach these facts of #86.
func TestRuntimeEachPullRequestABootReadsIsRecordedAtItsOwnRead(t *testing.T) {
	for _, tc := range []struct {
		name         string
		kept         bool
		gadgetsFirst bool
	}{
		{name: "kept, reads widgets first", kept: true},
		{name: "kept, reads gadgets first", kept: true, gadgetsFirst: true},
		{name: "live, reads widgets first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKindRig(t, "synchronize")
			ctx := context.Background()
			if _, err := r.pool.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86),
				('CAPTURE-1', 'acme/gadgets', 86)`); err != nil {
				t.Fatalf("link acme/widgets#86 and acme/gadgets#86 from CAPTURE-1: %v", err)
			}
			synchronize := replayFact("synchronize", false)
			if tc.kept {
				if err := r.deliver(15, "synchronize-86", synchronize); err != nil {
					t.Fatalf("deliver the synchronize of widgets#86 at 15: %v", err)
				}
				if got := keptOf(t, r.pool, 86); got != 1 {
					t.Fatalf("kept facts of #86 = %d, want the synchronize kept", got)
				}
			}
			widgets := bootLinkRead(86, "legion/CAPTURE-1")
			gadgets := bootLinkRead(86, "contrib/gadgets-86")
			gadgets.Repo, gadgets.HeadRepo, gadgets.BaseRepo, gadgets.URL = "acme/gadgets", "acme/gadgets", "acme/gadgets", "https://github.com/acme/gadgets/pull/86"
			gadgets.StreamAt = intake.StreamPoint{Created: keptStream, Seq: 20}
			reads := []intake.PullRequestLinkReadDone{widgets, gadgets}
			if tc.gadgetsFirst {
				reads = []intake.PullRequestLinkReadDone{gadgets, widgets}
			}
			boot := intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
				Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}, {Repo: "acme/gadgets", Number: 86}}}},
				Reads:  reads,
			}}
			if err := r.w.applyBoot(ctx, boot); err != nil {
				t.Fatalf("the boot fact: %v", err)
			}
			if !tc.kept {
				if err := r.deliver(15, "synchronize-86", synchronize); err != nil {
					t.Fatalf("deliver the synchronize of widgets#86 at 15 after the boot: %v", err)
				}
			}
			for _, want := range []struct {
				repo string
				seq  int64
			}{{"acme/widgets", 11}, {"acme/gadgets", 20}} {
				var seq *int64
				if err := r.pool.QueryRow(ctx, `select recorded_stream_seq from pull_requests where lower(repo) = $1 and number = 86`, want.repo).Scan(&seq); err != nil {
					t.Fatalf("read the recording point of %s#86: %v", want.repo, err)
				}
				if seq == nil || *seq != want.seq {
					got := "none"
					if seq != nil {
						got = strconv.FormatInt(*seq, 10)
					}
					t.Fatalf("%s#86 recorded at %s, want %d: the recording point of its own read", want.repo, got, want.seq)
				}
			}
			if _, pr := capturePhase(t, r.pool); pr == nil || pr.HeadSHA != replayMovedHead {
				t.Fatalf("widgets#86 = %+v, want its head moved to %s by the synchronize stored at 15; the facts applied %q", pr, replayMovedHead, r.applies())
			}
		})
	}
}
