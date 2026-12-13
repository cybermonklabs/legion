package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A gate's registration and each artifact event that opens or closes it write one Info line
// naming the issue, the document and the version, so the journal says what the design gate did
// without a read of the daemon's state. A changes request on a gate already closed changes nothing
// and has a line of its own. Each line is written once the fact's transaction commits, so a fact
// retried after a failed commit writes it once.
//
// The lines that record a step opened tie the opening to the one approval that made it: the line
// of a gate opened or closed names the sequence of the fact that moved it (seq, 0 for a fact that
// gives none), and the registration's line names the sequence of the approval it took (seq, 0
// where it took none) and whether the step was open before it (was_open), read from the step's
// held row whatever document that row names. A registration that reads a person's approval first
// opens the step with no opened line, and the live event of that approval that follows writes none
// either, so the registration's line, open=true was_open=false, is the record of that opening; a
// registration made again while the step is open, of the same document or of another one, is no
// opening.
func TestTheDesignGateLogsItsRegistrationAndEachOpenOrClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", Rank: "U"})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	apply := func(id string, fact intake.Fact) []string {
		t.Helper()
		logged.Reset()
		if _, err := intake.ApplyFact(context.Background(), pool, "api", id, fact, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		lines := []string{}
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			if strings.Contains(line, "design gate") {
				lines = append(lines, line[strings.Index(line, "msg="):])
			}
		}
		return lines
	}
	for _, step := range []struct {
		name string
		fact intake.Fact
		want []string
	}{
		// The registration writes the first row of the one gated step, which takes the tree's work
		// from released to held: a registration moves the standing gate as an artifact event does,
		// and every write of a row that can is told (putGateTold). The telling comes before the
		// log line of the registration itself, since the row is written first.
		{"registration", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 2},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: the design gate moved and every phase worker of the tree and the root's architect are told" issue=LEGION-1 tree=LEGION-1 step=spec version=2 open=false told=1`,
				`msg="workflow: transaction committed" log_message="workflow: design gate registered" issue=LEGION-1 artifact=art-1 step=spec version=2 open=false was_open=false seq=0 changes_requested=false gated_steps=[spec]`,
			}},
		{"changes requested on the closed gate", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactChangesRequested, Version: 2, Reason: "tighten it"},
			[]string{`msg="workflow: transaction committed" log_message="workflow: design gate changes requested" issue=LEGION-1 artifact=art-1 version=2`}},
		{"a new version", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactVersion, Version: 3},
			nil},
		{"the approval", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: person, Mark: record.EventMark{Seq: 7}},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: design gate opened" issue=LEGION-1 artifact=art-1 event=approved version=3 seq=7`,
				`msg="workflow: transaction committed" log_message="workflow: the design gate moved and every phase worker of the tree and the root's architect are told" issue=LEGION-1 tree=LEGION-1 step=spec version=3 open=true told=1`,
			}},
		{"a version after the approval", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactVersion, Version: 4},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: design gate closed" issue=LEGION-1 artifact=art-1 event=version version=4 seq=0`,
				// The root is still admitted: an approval opens the gate and the waiting line
				// starts the first phase at its slot (StartFirstPhase), which this test's
				// admission stub does not do, so the architect is the one holder there is.
				`msg="workflow: transaction committed" log_message="workflow: the design gate moved and every phase worker of the tree and the root's architect are told" issue=LEGION-1 tree=LEGION-1 step=spec version=4 open=false told=1`,
			}},
		// The registration of the closed step whose read carries the person's approval of version 4
		// opens it: its line is the record of the opening. Its read began at the approval's own
		// sequence (Since), as register_gate fills it.
		{"a registration that reads a person's approval of the closed step", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 4,
			DispatchVersion: 4, ApprovedVersion: 4, ApprovedMark: record.EventMark{Seq: 9}, ReviewedBy: person, Since: record.EventMark{Seq: 9}},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: the design gate moved and every phase worker of the tree and the root's architect are told" issue=LEGION-1 tree=LEGION-1 step=spec version=4 open=true told=0`,
				`msg="workflow: transaction committed" log_message="workflow: design gate registered" issue=LEGION-1 artifact=art-1 step=spec version=4 open=true was_open=false seq=9 changes_requested=false gated_steps=[spec]`,
			}},
		// The live event of that approval finds the step open, and writes no opened line.
		{"the live approval the registration read", intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 4,
			Actor: person, Mark: record.EventMark{Seq: 9}},
			nil},
		// The same document registered again while the step is open, by a read that began past the
		// review the gate holds, so it is not one a newer review turns back.
		{"a second registration of the open step's document", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 4,
			DispatchVersion: 4, ApprovedVersion: 4, ApprovedMark: record.EventMark{Seq: 9}, ReviewedBy: person, Since: record.EventMark{Seq: 10}},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: design gate registered" issue=LEGION-1 artifact=art-1 step=spec version=4 open=true was_open=true seq=9 changes_requested=false gated_steps=[spec]`,
			}},
		// Another document registered on the same step while it is open on the first: the held
		// row names the first document, and it was open.
		{"a registration of another document on the open step", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-2", Version: 2,
			DispatchVersion: 2, ApprovedVersion: 2, ApprovedMark: record.EventMark{Seq: 11}, ReviewedBy: person, Since: record.EventMark{Seq: 11}},
			[]string{
				`msg="workflow: transaction committed" log_message="workflow: design gate registered" issue=LEGION-1 artifact=art-2 step=spec version=2 open=true was_open=true seq=11 changes_requested=false gated_steps=[spec]`,
			}},
	} {
		if got := apply(step.name, step.fact); strings.Join(got, "\n") != strings.Join(step.want, "\n") {
			t.Fatalf("%s logged %q; want %q", step.name, got, step.want)
		}
	}
}

// A gate fact whose transaction does not commit writes no line: its retry writes it.
func TestAGateFactThatDoesNotCommitLogsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", Rank: "U"})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	errRolledBack := errors.New("the test rolls the registration back")
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := engine.Apply(ctx, tx, intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 2}); err != nil {
			return fmt.Errorf("apply the registration: %w", err)
		}
		return errRolledBack
	}); !errors.Is(err, errRolledBack) {
		t.Fatalf("the registration = %v, want it rolled back", err)
	}
	if strings.Contains(logged.String(), "design gate") {
		t.Fatalf("logged %q for a registration that never committed", logged.String())
	}
}
