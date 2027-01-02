package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestARelaunchSentenceOpensTheRootArchitectsCatchUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	engine := testEngine(config.DesignGateRootIssues, nil)
	sentence := supervise.RelaunchSentence(supervise.EndedWork{Cause: "its pod was replaced", Turn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	const tree = "the tree of LEGION-1 at generation 1 as the daemon records it now; start or resume it as your role says" + wantGatedCatchUp
	reasons := func() []string {
		t.Helper()
		got := []string{}
		for _, payload := range noticeRows(t, pool) {
			if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
				got = append(got, notice.Reason)
			}
		}
		return got
	}
	ready := func(launch int, relaunch string) {
		t.Helper()
		token, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
		if err != nil {
			t.Fatalf("claim token: %v", err)
		}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", fmt.Sprintf("supervise:%s:%d:ready", token, launch),
			intake.ClaimReady{Issue: "LEGION-1", Role: claim.RoleArchitect, Launch: uint64(launch), Relaunch: relaunch}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the ready of launch %d: %v", launch, err)
		}
	}

	ready(2, sentence)
	if got, want := reasons(), sentence+"\n\n"+tree; len(got) != 1 || got[0] != want {
		t.Fatalf("the relaunched architect's catch-up reasons %q, want the one %q: the sentence, then the tree as before", got, want)
	}

	ready(3, "")
	if got := reasons(); len(got) != 1 || got[0] != tree {
		t.Fatalf("a ready that carries no sentence wrote catch-up reasons %q, want the tree alone", got)
	}
}
