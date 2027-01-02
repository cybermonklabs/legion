package workflow

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAPersonsDeclineHoldingNULIsMirroredWithReplacementCharacters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedIssue(t, pool, askRoot())
	seedClaimSession(t, pool, "architect-claim", askArchitect.ID)
	seedDeclaredRoot(t, pool)
	seedQuestion(t, pool, "ask-q", 4)
	seedQuestion(t, pool, "ask-second", 5)
	decline := declineOf("ask-q", 8, "The vendor owns that date;\x00 I do not.")
	decline.Decline.Words = "The person chose not to answer this question.\x00 Decide the next step without an answer."

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "declined", decline, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the decline = %+v, %v; want it applied", result.Refusal, err)
	}

	var declined bool
	var note, words string
	if err := pool.QueryRow(ctx, `select declined, coalesce(declined_note, ''), coalesce(declined_words, '') from root_asks where issue = $1 and ask = $2`,
		"LEGION-208", "ask-q").Scan(&declined, &note, &words); err != nil {
		t.Fatalf("read the mirror row of ask-q: %v", err)
	}
	if !declined {
		t.Errorf("the mirror row of ask-q is not declined, want the person's decline recorded")
	}
	if want := "The vendor owns that date;\uFFFD I do not."; note != want {
		t.Errorf("the mirror row of ask-q holds the note %q, want %q", note, want)
	}
	if want := "The person chose not to answer this question.\uFFFD Decide the next step without an answer."; words != want {
		t.Errorf("the mirror row of ask-q holds Dispatch's words %q, want %q", words, want)
	}
}
