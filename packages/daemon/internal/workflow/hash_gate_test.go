package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var hashFill = dispatch.Actor{Kind: "system", ID: "digest-fill"}

func hashMark(seq int64) record.EventMark {
	return record.EventMark{Seq: seq, At: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute)}
}

func hashGateFact(t *testing.T, key, name string, seq int64, actor dispatch.Actor, change func(payload map[string]any)) intake.DispatchArtifact {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "hash-gate", name))
	if err != nil {
		t.Fatalf("read the hash-gate fixture %s: %v", name, err)
	}
	var file struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(raw, &file); err != nil || file.Type == "" || file.Payload == nil {
		t.Fatalf("the hash-gate fixture %s is %s (%v), want an event's type and payload", name, raw, err)
	}
	change(file.Payload)
	event, err := json.Marshal(map[string]any{
		"id": 9000 + seq, "issue_key": key, "artifact_id": nil, "project": "LEGION", "seq": seq, "type": file.Type,
		"actor": map[string]string{"kind": actor.Kind, "id": actor.ID}, "notify": true,
		"created_at": hashMark(seq).At.Format(time.RFC3339Nano), "payload": file.Payload,
	})
	if err != nil {
		t.Fatalf("encode the event of %s: %v", name, err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", key, event)
	if err != nil || len(unread) != 0 {
		t.Fatalf("decode %s = %v, unread %v; want it decoded whole", event, err, unread)
	}
	artifact, ok := fact.(intake.DispatchArtifact)
	if !ok {
		t.Fatalf("decode %s = %#v, want an artifact fact", event, fact)
	}
	return artifact
}

const (
	owedVersion   = "artifact-version.json"
	filledVersion = "artifact-version-filled.json"
)

func versionOf(t *testing.T, file, key, document string, version int, seq int64) intake.DispatchArtifact {
	t.Helper()
	return hashGateFact(t, key, file, seq, askArchitect, func(payload map[string]any) {
		payload["artifact_id"], payload["version"] = document, map[string]any{"number": version}
	})
}

func digestOf(t *testing.T, key, document string, version int, seq int64, current bool, approved int) intake.DispatchArtifact {
	t.Helper()
	return hashGateFact(t, key, "artifact-digest.json", seq, hashFill, func(payload map[string]any) {
		payload["artifact_id"], payload["version"], payload["approval_current"] = document, version, current
		if current {
			payload["approved_version"] = approved
			return
		}
		delete(payload, "approved_version")
		delete(payload, "approved_sha256")
	})
}

func hashReview(key, document string, kind intake.DispatchArtifactKind, version int, seq int64, reason string) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: key, ArtifactID: document, Kind: kind, Version: version, Mark: hashMark(seq), Actor: askPerson, Reason: reason}
}

func gateSeedRead(key, document string, version, latest int, review record.EventMark, owed, stands bool, read record.EventMark) intake.DispatchArtifact {
	fact := intake.DispatchArtifact{Key: key, ArtifactID: document, Kind: intake.DispatchArtifactApproved, Version: version, Mark: review,
		Actor: askPerson, Latest: latest, DigestOwed: new(owed), VerdictMark: read}
	if !owed {
		fact.Verdict = new(stands)
	}
	return fact
}

func hashTree(t *testing.T, pool *pgxpool.Pool, took int) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "a child under test", Parent: new(gatedRoot), Phase: phase.Testing,
		Generation: 4, Status: "testing", Rank: "V"}, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	versions := map[record.DesignStep]int{record.DesignStepSpec: took}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, versions)
	seedTold(t, pool, "LEGION-209", record.AudienceHolder, versions)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, versions)
}

func hashWaitingRoot(t *testing.T, pool *pgxpool.Pool, waited int, since int64) {
	t.Helper()
	root := askRoot()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{GateVersion: waited, Artifact: gateDoc, Since: hashMark(since)}
	seedAt(t, pool, root, root.Phase)
}

func editClosed(latest int, verdictSeq int64) record.DesignGate {
	return record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: latest, ApprovedVersion: new(5), ApprovedMark: hashMark(10),
		Verdict: &record.GateVerdict{Version: latest, Current: false, Mark: hashMark(verdictSeq)}, ToldOpen: new(false), EverOpened: true}
}

func openAt(latest, approved int, approvedSeq, verdictSeq int64) record.DesignGate {
	return record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: latest, ApprovedVersion: new(approved), ApprovedMark: hashMark(approvedSeq),
		Verdict: &record.GateVerdict{Version: latest, Current: true, Mark: hashMark(verdictSeq)}, ToldOpen: new(true), EverOpened: true}
}

func onBasisAt(root, basisVersion int) record.DesignGate {
	basis := approvedBasis()
	basis.Version, basis.RegisteredAt, basis.RootVersion = basisVersion, basisEngineNow, root
	return record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: root, ApprovedVersion: new(root), Basis: basis,
		RestsOn: []string{basisAncestor}, EverOpened: true}
}

func pendingAt(rootVersion int) record.DesignGate {
	basis := pendingBasis()
	basis.RegisteredAt, basis.RootVersion = basisEngineNow, rootVersion
	return record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 3, Basis: basis}
}

func assertHashGate(t *testing.T, pool *pgxpool.Pool, issue string, open, told bool, approved int) record.DesignGate {
	t.Helper()
	gate := gateState(t, pool, issue)
	got := 0
	if gate.ApprovedVersion != nil {
		got = *gate.ApprovedVersion
	}
	if record.GateOpen(gate) != open || record.ToldStanding(gate) != told || got != approved {
		t.Fatalf("the spec row of %s = %#v (verdict %+v): open %t, told open %t, approved %d; want %t, %t, %d",
			issue, gate, gate.Verdict, record.GateOpen(gate), record.ToldStanding(gate), got, open, told, approved)
	}
	return gate
}

func assertNoticeCount(t *testing.T, pool *pgxpool.Pool, kind record.NoticeKind, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and payload->>'kind' = $1`, string(kind)).Scan(&got); err != nil {
		t.Fatalf("count %s notices: %v", kind, err)
	}
	if got != want {
		t.Fatalf("%s notices = %d, want %d", kind, got, want)
	}
}

func assertNothingSent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, kind := range []record.OutboxKind{record.OutboxKindRoleMessage, record.OutboxKindNotice, record.OutboxKindDesignChanges, record.OutboxKindGateSeed} {
		assertOutboxCount(t, pool, string(kind), 0)
	}
}

func assertTreeTold(t *testing.T, pool *pgxpool.Pool, bodies ...[3]string) {
	t.Helper()
	var root, child []record.RoleMessage
	for _, body := range bodies {
		root = append(root, record.RoleMessage{Role: treeRoleToken(t, gatedRoot, claim.RolePlanner), Body: body[0]},
			record.RoleMessage{Role: treeRoleToken(t, gatedRoot, claim.RoleArchitect), Body: body[1]})
		child = append(child, record.RoleMessage{Role: treeRoleToken(t, "LEGION-209", claim.RoleTester), Body: body[2]})
	}
	assertRoleMessages(t, pool, gatedRoot, root)
	assertRoleMessages(t, pool, "LEGION-209", child)
}

func toEveryone(body string) [3]string { return [3]string{body, body, body} }

func assertWait(t *testing.T, pool *pgxpool.Pool, waited int, by record.Answer, detail string, reviewed int) {
	t.Helper()
	waiting := recordedRoot(t, pool).Awaiting
	switch {
	case waiting == nil:
		t.Fatal("LEGION-208 waits on nothing, want its gate wait kept")
	case waiting.GateVersion != waited:
		t.Fatalf("wait = %+v, want it on version %d", waiting, waited)
	case by == "" && waiting.AnsweredAt != nil:
		t.Fatalf("wait = %+v, want it unanswered", waiting)
	case by == "":
	case waiting.AnsweredAt == nil || waiting.AnsweredBy != by || waiting.AnsweredDetail != detail:
		t.Fatalf("wait = %+v, want it answered by %s, %q", waiting, by, detail)
	case reviewed == 0 && waiting.AnsweredDocument != nil && waiting.AnsweredDocument.Version != 0,
		reviewed != 0 && (waiting.AnsweredDocument == nil || waiting.AnsweredDocument.Version != reviewed):
		t.Fatalf("wait answered of %+v, want version %d reviewed", waiting.AnsweredDocument, reviewed)
	}
}

func relayOfParked(t *testing.T, pool *pgxpool.Pool, steps []record.DesignStep, issue string, notice record.Notice) record.RelayOutcome {
	t.Helper()
	decision, ok := record.SpecDecision(notice.Kind)
	if !ok {
		t.Fatalf("a %s notice is no spec decision", notice.Kind)
	}
	until := time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)
	parked := record.Issue{Key: issue, Tree: issue, Project: "LEGION", Title: "parked", Phase: phase.Done, Generation: 4, Status: "backlog",
		DispatchStatus: "backlog", Rank: "U", LingerUntil: &until}
	var outcome record.RelayOutcome
	seedRecord(t, pool, func(tx pgx.Tx) error {
		gates, err := record.NewStore().GatesOf(t.Context(), tx, issue)
		if err != nil {
			return err
		}
		if superseded := NoticeSuperseded(gates, steps, issue, notice, decision); superseded != nil {
			t.Fatalf("the %s notice %+v reads superseded by %+v, want it the person's word", notice.Kind, notice, superseded)
		}
		outcome, err = record.RelayParkedDecision(t.Context(), tx, record.NewStore(), issue, parked, true,
			record.ParkedDecision{Ref: notice.Ref, Decision: decision, Actor: notice.Actor, At: notice.Review.At, Seq: notice.Review.Seq,
				Artifact: notice.Artifact, Version: notice.Version}, notice, steps)
		return err
	})
	return outcome
}

func openedWithVerdict(approved, current int) string {
	return fmt.Sprintf("The design gate of LEGION-208 opened: a person approved version %d of its spec document (artifact-208), "+
		"which Dispatch reports current for version %d, and every step the deployment gates now stands open, "+
		"so the design you are working to is the approved one. A merge the closed gate held is released.", approved, current)
}

// If this test fails because it is brittle, delete it.
// The workflow follows Dispatch's verdict on whether the approval of a gated document stands
// (dispatch://INFRA-6065, R3 and R5), one subtest per W row of the plan's state table, beside W6b
// (a review of the latest version while its digest is owed answers a wait once), W10c (a step
// open on a basis that entered hash mode on a version of its own reads closed once the basis
// ends, since its entry verdict is the root's own), W21 (a registration whose read owes the
// digest answers no wait for a person until the digest settles that version), W22 (a rise of
// the approved version an owed digest held back queues the news at the settlement) and W29 (the
// boot's reset after an earlier release's boot tells nothing, and the gate seed's verdict then
// tells the change from the standing version mode reads, R2). Each row
// asserts the record it leaves (record.GateOpen, record.ToldStanding, the approved version, the
// root's wait) and the outbox rows it queues, exactly. Every event fact is decoded from the wire
// fixtures of packages/contracts/fixtures/hash-gate through intake.DecodeDispatchEvent; every
// read is the fact the gate seed builds of a read of Dispatch.
// W20 replays the rows' facts with no digest field and asserts today's results.
func TestHashGateFollowsDispatchApprovalVerdict(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	steps := config.DesignGateRootIssues.Steps()
	rig := func(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact)) {
		t.Helper()
		pool := migratedPool(t)
		apply := applyFacts(t, pool, engine)
		return pool, func(id string, fact intake.Fact) {
			t.Helper()
			if result := apply(id, fact); result.Refusal != nil {
				t.Fatalf("%s refused: %#v", id, result.Refusal)
			}
		}
	}

	t.Run("W1", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 5)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true})

		apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 20))
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 5); !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v, want version 6 owing its digest", gate)
		}
		gates := gatesOf(t, pool, gatedRoot)
		if _, held := classify.StandingGate(engine.cfg.Steps, gates); !held || !engine.standingGateTold(gates) {
			t.Fatal("while the digest is owed, want the merger's start held and the tree's standing told open")
		}
		assertNothingSent(t, pool)

		apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 21, true, 5))
		assertHashGate(t, pool, gatedRoot, true, true, 5)
		if _, held := classify.StandingGate(engine.cfg.Steps, gatesOf(t, pool, gatedRoot)); held {
			t.Fatal("once the digest reports the approval current, want the merger's start released")
		}
		assertNothingSent(t, pool)
	})

	t.Run("W2", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 5)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true})

		apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 20))
		assertOutboxCount(t, pool, string(record.OutboxKindRoleMessage), 0)
		apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 21, false, 0))

		assertHashGate(t, pool, gatedRoot, false, false, 5)
		assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 6, false)))
		assertOutboxCount(t, pool, string(record.OutboxKindNotice), 0)
		assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
	})

	t.Run("W3", func(t *testing.T) {
		t.Parallel()
		t.Run("the tree is told the opening", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 5)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true})
			apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 20))
			apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 21, false, 0))

			apply("version-7", versionOf(t, owedVersion, gatedRoot, gateDoc, 7, 30))
			assertHashGate(t, pool, gatedRoot, false, false, 5)
			apply("digest-7", digestOf(t, gatedRoot, gateDoc, 7, 31, true, 5))

			assertHashGate(t, pool, gatedRoot, true, true, 5)
			opened := openedWithVerdict(5, 7)
			assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 6, false)),
				[3]string{opened + " " + nothingChangedClause(5), opened + " " + treeNothingChangedClause(5), opened + " " + nothingChangedClause(5)})
			approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
			if len(approved) != 1 || approved[0].Version != 5 || approved[0].Actor != "" || approved[0].Review != hashMark(10) || approved[0].Artifact != gateDoc {
				t.Fatalf("design-approved notices = %+v, want one of version 5, no actor, at the approval's mark m10", approved)
			}
			assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
			assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
			if outcome := relayOfParked(t, pool, steps, gatedRoot, approved[0]); outcome != record.RelayNoPerson {
				t.Fatalf("the relay of the opening on a parked tree = %v, want RelayNoPerson", outcome)
			}
		})
		t.Run("a root waiting on the gate is answered as an approval answers it", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashWaitingRoot(t, pool, 6, 25)
			seedGate(t, pool, editClosed(6, 21))
			seedTold(t, pool, gatedRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 5})

			apply("version-7", versionOf(t, owedVersion, gatedRoot, gateDoc, 7, 24))
			assertWait(t, pool, 7, "", "", 0)
			apply("digest-7", digestOf(t, gatedRoot, gateDoc, 7, 31, true, 5))

			assertHashGate(t, pool, gatedRoot, true, true, 5)
			assertWait(t, pool, 7, record.AnsweredByApproval, "version 5", 5)
			assertNoticeCount(t, pool, "design-approved", 0)
			assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
		})
		t.Run("an opening on no approval of the person's sends no notice", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 5)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 6,
				Verdict: &record.GateVerdict{Version: 6, Current: false, Mark: hashMark(21)}, ToldOpen: new(false)})

			apply("digest-7", digestOf(t, gatedRoot, gateDoc, 7, 31, true, 5))

			assertHashGate(t, pool, gatedRoot, true, true, 0)
			assertNoticeCount(t, pool, "design-approved", 0)
			assertOutboxCount(t, pool, string(record.OutboxKindNotice), 0)
		})
	})

	t.Run("W4", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 5)
		seedGate(t, pool, editClosed(6, 21))

		apply("approved-6", stepApproval(gatedRoot, gateDoc, 6, hashMark(40)))

		assertHashGate(t, pool, gatedRoot, true, true, 6)
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Version != 6 || approved[0].Actor != askPerson.Name() {
			t.Fatalf("design-approved notices = %+v, want one of version 6 by %s", approved, askPerson.Name())
		}
		assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
		assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 1)
		assertOutboxCount(t, pool, string(record.OutboxKindRoleMessage), 0)
		assertOpeningsOwed(t, pool, gatedRoot, gatedRoot+"/architect", gatedRoot+"/holder", "LEGION-209/holder")
	})

	t.Run("W4b", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 6)
		seedGate(t, pool, openAt(6, 6, 40, 40))

		apply("changes-6", hashReview(gatedRoot, gateDoc, intake.DispatchArtifactChangesRequested, 6, 60, "name the rollback path"))

		gate := assertHashGate(t, pool, gatedRoot, false, false, 0)
		if gate.Verdict == nil || gate.Verdict.Current || gate.Verdict.Version != 6 {
			t.Fatalf("the verdict = %+v, want false at 6", gate.Verdict)
		}
		if changes := noticesOfKind(t, pool, gatedRoot, "design-changes-requested"); len(changes) != 1 || changes[0].Reason != "name the rollback path" {
			t.Fatalf("design-changes-requested notices = %+v, want the person's request", changes)
		}
		assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
		assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 6, false)))
		assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
	})

	t.Run("W5", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 7)
		seedGate(t, pool, openAt(7, 7, 40, 40))

		apply("approved-6", stepApproval(gatedRoot, gateDoc, 6, hashMark(50)))

		if gate := assertHashGate(t, pool, gatedRoot, true, true, 7); gate.Verdict == nil || gate.Verdict.Mark != hashMark(40) {
			t.Fatalf("the verdict = %+v, want it as it was", gate.Verdict)
		}
		assertOutboxCount(t, pool, string(record.OutboxKindGateSeed), 1)
		for _, kind := range []record.OutboxKind{record.OutboxKindRoleMessage, record.OutboxKindNotice, record.OutboxKindDesignChanges} {
			assertOutboxCount(t, pool, string(kind), 0)
		}
	})

	t.Run("W6", func(t *testing.T) {
		t.Parallel()
		for _, current := range []bool{true, false} {
			t.Run(fmt.Sprintf("digest %t", current), func(t *testing.T) {
				t.Parallel()
				pool, apply := rig(t)
				hashWaitingRoot(t, pool, 5, 20)
				seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})

				apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 30))
				assertHashGate(t, pool, gatedRoot, false, false, 4)
				assertWait(t, pool, 5, "", "", 0)

				apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 31, current, 4))
				assertHashGate(t, pool, gatedRoot, current, current, 4)
				assertWait(t, pool, 6, record.AnsweredByVersion, "version 6", 0)
			})
		}
	})

	t.Run("W6b", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashWaitingRoot(t, pool, 5, 20)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})

		apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 30))
		assertWait(t, pool, 5, "", "", 0)
		apply("approved-6", stepApproval(gatedRoot, gateDoc, 6, hashMark(31)))

		assertHashGate(t, pool, gatedRoot, true, true, 6)
		assertWait(t, pool, 5, record.AnsweredByApproval, "version 6", 6)
	})

	t.Run("W7", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashWaitingRoot(t, pool, 5, 20)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})

		apply("version-6", versionOf(t, owedVersion, gatedRoot, gateDoc, 6, 15))
		assertWait(t, pool, 6, "", "", 0)
		apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 31, false, 0))

		assertHashGate(t, pool, gatedRoot, false, false, 4)
		assertWait(t, pool, 6, "", "", 0)
	})

	t.Run("W8", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 4)
		seedGate(t, pool, onBasisAt(4, 3))

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 30, false, 0))

		if gate := assertHashGate(t, pool, gatedRoot, true, true, 4); !gate.OnBasis() || gate.Verdict == nil || gate.Verdict.Current {
			t.Fatalf("the spec row = %+v (verdict %+v), want it on its basis, tracking the root's own verdict false", gate, gate.Verdict)
		}
		assertNothingSent(t, pool)
	})

	t.Run("W9", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 4)
		seedGate(t, pool, onBasisAt(4, 3))

		apply("ancestor-version-4", versionOf(t, owedVersion, basisAncestor, basisDoc, 4, 30))
		apply("ancestor-digest-4", digestOf(t, basisAncestor, basisDoc, 4, 31, true, 3))

		if gate := assertHashGate(t, pool, gatedRoot, true, true, 4); !gate.OnBasis() || gate.Verdict != nil {
			t.Fatalf("the spec row = %+v, want it on its basis, in version mode", gate)
		}
		assertNothingSent(t, pool)
		assertOutboxCount(t, pool, string(record.OutboxKindPendingBasisSeed), 0)
	})

	t.Run("W10", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, verdict string
			fact          func(t *testing.T) intake.DispatchArtifact
		}{
			{"the ancestor's digest", "Dispatch's verdict on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec) is that the approval that stood for its version 4 no longer stands.",
				func(t *testing.T) intake.DispatchArtifact {
					return digestOf(t, basisAncestor, basisDoc, 4, 50, false, 0)
				}},
			{"a read of the ancestor's document", "Dispatch reports that the approval of the primary document of LEGION-100 (dispatch://LEGION-100/spec) that stood for its version 4 does not stand for its latest version 5.",
				func(*testing.T) intake.DispatchArtifact {
					return gateSeedRead(basisAncestor, basisDoc, 4, 5, hashMark(20), false, false, hashMark(50))
				}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool, apply := rig(t)
				hashTree(t, pool, 4)
				seedGate(t, pool, onBasisAt(4, 4))

				apply("ancestor-verdict", tc.fact(t))

				if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil || len(gate.RestsOn) != 1 {
					t.Fatalf("the spec row = %+v, want its basis ended and its rest on %s kept", gate, basisAncestor)
				}
				ended := noticesOfKind(t, pool, gatedRoot, "basis-ended")
				if len(ended) != 1 || ended[0].Version != 4 || ended[0].Actor != "" || ended[0].Role != claim.RoleArchitect ||
					ended[0].Ref != "dispatch://LEGION-100/spec" || !strings.Contains(ended[0].Reason, tc.verdict) ||
					!strings.Contains(ended[0].Reason, "The step stays closed") {
					t.Fatalf("basis-ended notices = %+v, want one naming %q", ended, tc.verdict)
				}
				assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
				assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 4, false)))
			})
		}
	})

	t.Run("W10b", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			fact func(t *testing.T) intake.DispatchArtifact
		}{
			{"the ancestor's digest", func(t *testing.T) intake.DispatchArtifact {
				return digestOf(t, basisAncestor, basisDoc, 4, 30, false, 0)
			}},
			{"a read of the ancestor's document", func(*testing.T) intake.DispatchArtifact {
				return gateSeedRead(basisAncestor, basisDoc, 4, 5, hashMark(20), false, false, hashMark(30))
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool, apply := rig(t)
				hashTree(t, pool, 4)
				seedGate(t, pool, onBasisAt(4, 4))

				apply("ancestor-verdict-late", tc.fact(t))

				if gate := assertHashGate(t, pool, gatedRoot, true, true, 4); !gate.OnBasis() {
					t.Fatalf("the spec row = %+v, want it still open on its basis", gate)
				}
				assertNoticeCount(t, pool, "basis-ended", 0)
				assertOutboxCount(t, pool, string(record.OutboxKindRoleMessage), 0)
			})
		}
	})

	t.Run("W10c", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 4)
		seedGate(t, pool, onBasisAt(4, 4))

		apply("version-4-replayed", versionOf(t, filledVersion, gatedRoot, gateDoc, 4, 30))
		if gate := assertHashGate(t, pool, gatedRoot, true, true, 4); !gate.OnBasis() || gate.Verdict == nil || record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v (verdict %+v), want it on its basis in hash mode, owing no digest", gate, gate.Verdict)
		}
		assertNothingSent(t, pool)

		apply("ancestor-digest-4", digestOf(t, basisAncestor, basisDoc, 4, 41, false, 0))

		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil || len(gate.RestsOn) != 1 {
			t.Fatalf("the spec row = %+v, want its basis ended and its rest on %s kept", gate, basisAncestor)
		}
		const verdict = "Dispatch's verdict on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec) is that the approval that stood for its version 4 no longer stands."
		ended := noticesOfKind(t, pool, gatedRoot, "basis-ended")
		if len(ended) != 1 || ended[0].Version != 4 || ended[0].Actor != "" || ended[0].Role != claim.RoleArchitect ||
			ended[0].Ref != "dispatch://LEGION-100/spec" || !strings.Contains(ended[0].Reason, verdict) ||
			!strings.Contains(ended[0].Reason, "The step stays closed") {
			t.Fatalf("basis-ended notices = %+v, want one naming %q", ended, verdict)
		}
		assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
		assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 4, false)))
	})

	t.Run("W11", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 3)
		seedGate(t, pool, onBasisAt(3, 3))

		apply("version-4", versionOf(t, filledVersion, gatedRoot, gateDoc, 4, 30))
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 3); !gate.OnBasis() || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v, want it on its basis while version 4 owes its digest", gate)
		}
		assertNothingSent(t, pool)

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 31, false, 0))
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
			t.Fatalf("the spec row = %+v, want its basis ended", gate)
		}
		assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 4, false)))
		assertNoticeCount(t, pool, "basis-ended", 0)
	})

	t.Run("W12", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 2)
		pending := pendingAt(3)
		pending.ApprovedVersion, pending.ApprovedMark = new(2), hashMark(4)
		pending.Verdict, pending.ToldOpen = &record.GateVerdict{Version: 2, Current: true, Mark: hashMark(5)}, new(false)
		seedGate(t, pool, pending)

		apply("digest-3", digestOf(t, gatedRoot, gateDoc, 3, 31, false, 0))

		if gate := assertHashGate(t, pool, gatedRoot, false, false, 2); !gate.PendingOnBasis() {
			t.Fatalf("the spec row = %+v, want it still waiting on ask-100", gate)
		}
		assertNothingSent(t, pool)
	})

	t.Run("W12b", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 2)
		pending := pendingAt(3)
		pending.ApprovedVersion, pending.ApprovedMark = new(2), hashMark(4)
		pending.Verdict, pending.ToldOpen = &record.GateVerdict{Version: 2, Current: true, Mark: hashMark(5)}, new(false)
		seedGate(t, pool, pending)

		apply("digest-3", digestOf(t, gatedRoot, gateDoc, 3, 31, true, 2))

		if gate := assertHashGate(t, pool, gatedRoot, true, true, 2); gate.Basis != nil {
			t.Fatalf("the spec row = %+v, want its wait ended", gate)
		}
		ended := noticesOfKind(t, pool, gatedRoot, "basis-ended")
		const own = "Dispatch reports the approval of version 2 of the primary document of LEGION-208 (dispatch://LEGION-208/spec), the root's own document, current for version 3."
		if len(ended) != 1 || ended[0].Actor != "" || !strings.Contains(ended[0].Reason, own) || !strings.Contains(ended[0].Reason, "no longer waits on approval request ask-100") {
			t.Fatalf("basis-ended notices = %+v, want one saying %q", ended, own)
		}
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Version != 2 || approved[0].Actor != "" || approved[0].Review != hashMark(4) {
			t.Fatalf("design-approved notices = %+v, want one of version 2 with no actor", approved)
		}
	})

	t.Run("W12c", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 2)
		seedGate(t, pool, pendingAt(0))

		apply("version-4", versionOf(t, owedVersion, gatedRoot, gateDoc, 4, 30))
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); !gate.PendingOnBasis() {
			t.Fatalf("the spec row = %+v, want it still waiting while version 4 owes its digest", gate)
		}
		assertNoticeCount(t, pool, "basis-ended", 0)

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 31, false, 0))
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
			t.Fatalf("the spec row = %+v, want its wait ended", gate)
		}
		const newer = "Version 4 of the primary document of LEGION-208 (dispatch://LEGION-208/spec), the root's own document, is newer than version 3, which the step was registered at."
		if ended := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(ended) != 1 || ended[0].Actor != "" || !strings.Contains(ended[0].Reason, newer) {
			t.Fatalf("basis-ended notices = %+v, want one saying %q", ended, newer)
		}
	})

	carriedRig := func(t *testing.T, copy record.DesignGate) (*pgxpool.Pool, func(string, intake.Fact)) {
		t.Helper()
		pool, apply := rig(t)
		seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: gatedRoot, Project: "LEGION", Title: "the old root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U"}, phase.Done)
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-209", Project: "LEGION", Title: "the carried root", Parent: new(gatedRoot), Phase: phase.Admitted, Generation: 2,
			Status: "in_progress", Rank: "V", HandedOver: true, HandedOverFrom: gatedRoot, LastDispatchSeq: 1})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		seedGate(t, pool, copy)
		return pool, apply
	}

	t.Run("W13", func(t *testing.T) {
		t.Parallel()
		pool, apply := carriedRig(t, record.DesignGate{Issue: "LEGION-209", ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(3),
			ApprovedMark: hashMark(10), Carried: true})

		apply("old-root-digest-4", digestOf(t, gatedRoot, gateDoc, 4, 40, true, 3))

		if gate := assertHashGate(t, pool, "LEGION-209", true, true, 3); !gate.Carried {
			t.Fatalf("the copy = %+v, want it still a carried copy", gate)
		}
		opened := noticesOfKind(t, pool, "LEGION-209", "carried-gate-opened")
		const verdict = "Dispatch reports the approval of LEGION-208's spec document current for version 4, which opens the gate LEGION-209 carried"
		if len(opened) != 1 || opened[0].Actor != "" || opened[0].Version != 3 || !strings.Contains(opened[0].Reason, verdict) {
			t.Fatalf("carried-gate-opened notices = %+v, want one with no actor whose reason says %q", opened, verdict)
		}
		if outcome := relayOfParked(t, pool, steps, "LEGION-209", opened[0]); outcome != record.RelayNoPerson {
			t.Fatalf("the relay of the opening on a parked tree = %v, want RelayNoPerson", outcome)
		}
	})

	t.Run("W14", func(t *testing.T) {
		t.Parallel()
		pool, apply := carriedRig(t, record.DesignGate{Issue: "LEGION-209", ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4),
			ApprovedMark: hashMark(10), Carried: true, EverOpened: true})

		apply("old-root-digest-5", digestOf(t, gatedRoot, gateDoc, 5, 40, false, 0))

		if gate := assertHashGate(t, pool, "LEGION-209", true, true, 4); gate.Verdict != nil || gate.LatestVersion != 4 {
			t.Fatalf("the copy = %+v, want it as it was", gate)
		}
		assertNothingSent(t, pool)
	})

	standing := func(state string, owed *bool) dispatch.Approval {
		approval := dispatch.Approval{IssueKey: basisAncestor, State: state, Version: new(4), LatestVersion: 5, DigestOwed: owed,
			By: askPerson, Seq: 60, At: hashMark(60).At}
		if owed != nil && !*owed {
			approval.CurrentSHA256 = new(strings.Repeat("a", 64))
		}
		return approval
	}

	t.Run("W15", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)

		apply("read", seedRead(standing("approved", new(false)), ancestorAtWork))

		gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
		if !gate.OnBasis() || !record.GateOpen(gate) || !record.ToldStanding(gate) || gate.Basis.Version != 4 ||
			gate.Basis.Approval != (record.EventMark{Seq: 60, At: hashMark(60).At}) || gate.Basis.Approver != askPerson.Name() {
			t.Fatalf("the spec step = %#v (basis %+v), want it open on the person's approval of version 4 at m60", gate, gate.Basis)
		}
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Version != 4 || approved[0].Actor != askPerson.Name() || approved[0].Ref != "dispatch://LEGION-100/spec" {
			t.Fatalf("design-approved notices = %+v, want the one that names the basis", approved)
		}
		assertNoticeCount(t, pool, "basis-ended", 0)
	})

	t.Run("W15b", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)

		apply("read", seedRead(standing("stale", new(false)), ancestorAtWork))

		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
			t.Fatalf("the spec step = %#v, want its wait ended", gate)
		}
		const newer = "Version 5 of the primary document of LEGION-100 (dispatch://LEGION-100/spec) is newer than version 4, which the request asks a person to approve."
		if ended := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(ended) != 1 || !strings.Contains(ended[0].Reason, newer) {
			t.Fatalf("basis-ended notices = %+v, want one naming %q", ended, newer)
		}
		assertNoticeCount(t, pool, "design-approved", 0)
	})

	t.Run("W16", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)
		told := basisTold(t, pool)

		apply("read", seedRead(standing("approved", new(true)), ancestorAtWork))

		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); !gate.PendingOnBasis() || gate.Basis.Pending.Ask != "ask-100" {
			t.Fatalf("the spec step = %#v, want it still waiting on ask-100", gate)
		}
		if now := basisTold(t, pool); now != told {
			t.Fatalf("notices of the step on the basis = %d, want the %d before the read", now, told)
		}
	})

	t.Run("W17", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)
		seeds, told := pendingSeeds(t, pool, gatedRoot), basisTold(t, pool)

		apply("ancestor-digest-5", digestOf(t, basisAncestor, basisDoc, 5, 70, true, 4))

		if queued := pendingSeeds(t, pool, gatedRoot); len(queued) != len(seeds)+1 || queued[len(queued)-1] != theSeed {
			t.Fatalf("pending-basis seeds = %#v, want the %d before the digest and the cue's %#v", queued, len(seeds), theSeed)
		}
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); !gate.PendingOnBasis() {
			t.Fatalf("the spec step = %#v, want it still waiting", gate)
		}
		if now := basisTold(t, pool); now != told {
			t.Fatalf("notices of the step on the basis = %d, want the %d before the digest", now, told)
		}
	})

	t.Run("W18", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		twoStepped := stepsEngine(twoSteps(), nil)
		apply := applyFacts(t, pool, twoStepped)
		seedMergingRoot(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4),
			ApprovedMark: hashMark(10), EverOpened: true})
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2,
			ApprovedVersion: new(2), ApprovedMark: hashMark(11), EverOpened: true})
		seedTreeLifecycle(t, pool, gatedRoot)
		took := map[record.DesignStep]int{record.DesignStepCriteria: 2, record.DesignStepSpec: 4}
		seedTold(t, pool, gatedRoot, record.AudienceHolder, took)
		seedTold(t, pool, gatedRoot, record.AudienceArchitect, took)

		apply("spec-5", versionOf(t, owedVersion, gatedRoot, gateDoc, 5, 30))
		apply("criteria-3", versionOf(t, owedVersion, gatedRoot, criteriaDoc, 3, 31))
		apply("criteria-digest-3", digestOf(t, gatedRoot, criteriaDoc, 3, 32, true, 2))

		gates := gatesOf(t, pool, gatedRoot)
		if criteria := gates[record.DesignStepCriteria]; !record.GateOpen(criteria) || !record.ToldStanding(criteria) || record.DigestOwed(criteria) {
			t.Fatalf("the criteria row = %+v, want it settled open on its own digest", criteria)
		}
		if spec := gates[record.DesignStepSpec]; record.GateOpen(spec) || !record.ToldStanding(spec) || !record.DigestOwed(spec) {
			t.Fatalf("the spec row = %+v, want it owing its digest, told open", spec)
		}
		if _, held := classify.StandingGate(twoStepped.cfg.Steps, gates); !held || !twoStepped.standingGateTold(gates) {
			t.Fatal("want the merger's start held and the tree's standing told open while the spec's digest is owed")
		}
		assertNothingSent(t, pool)

		apply("spec-digest-5", digestOf(t, gatedRoot, gateDoc, 5, 33, true, 4))
		assertHashGate(t, pool, gatedRoot, true, true, 4)
		assertNothingSent(t, pool)
	})

	t.Run("W19", func(t *testing.T) {
		t.Parallel()
		answered := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
		waiting := record.Awaiting{GateVersion: 7, Artifact: gateDoc, Since: hashMark(25), AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
			AnsweredDetail: "version 5", AnsweredDocument: &record.AnsweredDocument{Artifact: gateDoc, Step: record.DesignStepSpec, Version: 5}}
		open := openAt(7, 5, 10, 31)
		window := openAt(7, 5, 10, 31)
		window.LatestVersion = 8
		for _, tc := range []struct {
			name string
			gate record.DesignGate
			want string
		}{
			{"open on the approval of 5 at 7", open,
				" Your primary document is approved at version 5, which Dispatch reports current for version 7, and the design gate is open: " + DesignApprovedWake},
			{"told open while version 8 owes its digest", window,
				" Your primary document is approved at version 5, which Dispatch reports current for version 7, and the design gate is open: " + DesignApprovedWake},
			{"closed at 7 on a verdict that the approval does not stand", editClosed(7, 31),
				" The approval of version 5 stands, and the primary document is now at version 7, for which Dispatch does not report that approval current."},
		} {
			task := resumeTask(gatedRoot, waiting, record.DesignStepSpec, specGates(tc.gate), nil, true)
			if !strings.Contains(task, tc.want) || strings.Contains(task, "which is not approved") {
				t.Errorf("%s: resume task = %q, want it to say %q and never \"which is not approved\"", tc.name, task, tc.want)
			}
		}
		const standing = "its primary document is registered at version 7 and a person has approved it at version 5, which Dispatch reports current for version 7"
		gate := record.TreeGate{Steps: steps, Rows: specGates(open)}
		if said := gateStanding(gate); said != standing || !gate.ToldOpen() {
			t.Errorf("the architect's start says %q (open %t), want %q, open", said, gate.ToldOpen(), standing)
		}
		if (record.TreeGate{Steps: steps, Rows: specGates(editClosed(7, 31))}).ToldOpen() {
			t.Error("the architect's start reads a gate told closed as open")
		}
		pool := migratedPool(t)
		seedIssue(t, pool, askRoot())
		seedGate(t, pool, window)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			caught, _, err := TreeCatchUp(t.Context(), tx, record.NewStore(), steps, askRoot())
			if err == nil && (len(caught.Gates) != 1 || !caught.Gates[0].Open || caught.Gates[0].Approved != 5 || caught.Gates[0].Version != 8) {
				t.Errorf("the catch-up states %+v, want the spec open as told, approved 5 at version 8", caught.Gates)
			}
			return err
		})
	})

	t.Run("W20", func(t *testing.T) {
		t.Parallel()
		version := func(key, document string, number int, seq int64) intake.DispatchArtifact {
			return intake.DispatchArtifact{Key: key, ArtifactID: document, Kind: intake.DispatchArtifactVersion, Version: number, Mark: hashMark(seq), Actor: askArchitect}
		}
		openAtFive := record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true}
		inVersionMode := func(t *testing.T, pool *pgxpool.Pool, issue string) {
			t.Helper()
			if gate := gateState(t, pool, issue); gate.Verdict != nil || gate.ToldOpen != nil {
				t.Fatalf("the spec row of %s = %+v, want it in version mode", issue, gate)
			}
		}
		t.Run("W1 and W2", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 5)
			seedGate(t, pool, openAtFive)
			apply("version-6", version(gatedRoot, gateDoc, 6, 20))
			assertHashGate(t, pool, gatedRoot, false, false, 5)
			inVersionMode(t, pool, gatedRoot)
			assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 6, false)))
			assertOutboxCount(t, pool, string(record.OutboxKindNotice), 0)
			assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
		})
		t.Run("W3", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 5)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 6, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true})
			apply("version-7", version(gatedRoot, gateDoc, 7, 30))
			assertHashGate(t, pool, gatedRoot, false, false, 5)
			inVersionMode(t, pool, gatedRoot)
			assertNothingSent(t, pool)
		})
		t.Run("W4", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 5)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 6, ApprovedVersion: new(5), ApprovedMark: hashMark(10), EverOpened: true})
			apply("approved-6", stepApproval(gatedRoot, gateDoc, 6, hashMark(40)))
			assertHashGate(t, pool, gatedRoot, true, true, 6)
			inVersionMode(t, pool, gatedRoot)
			assertNoticeCount(t, pool, "design-approved", 1)
			assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 1)
		})
		t.Run("W4b", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 6)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 6, ApprovedVersion: new(6), ApprovedMark: hashMark(40), EverOpened: true})
			apply("changes-6", hashReview(gatedRoot, gateDoc, intake.DispatchArtifactChangesRequested, 6, 60, "name the rollback path"))
			assertHashGate(t, pool, gatedRoot, false, false, 0)
			inVersionMode(t, pool, gatedRoot)
			assertNoticeCount(t, pool, "design-changes-requested", 1)
			assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 6, false)))
			assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
		})
		t.Run("W5", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 7)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 7, ApprovedVersion: new(7), ApprovedMark: hashMark(40), EverOpened: true})
			apply("approved-6", stepApproval(gatedRoot, gateDoc, 6, hashMark(50)))
			assertHashGate(t, pool, gatedRoot, true, true, 7)
			inVersionMode(t, pool, gatedRoot)
			assertNothingSent(t, pool)
		})
		for _, tc := range []struct {
			name   string
			seq    int64
			by     record.Answer
			detail string
		}{{"W6", 30, record.AnsweredByVersion, "version 6"}, {"W7", 15, "", ""}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool, apply := rig(t)
				hashWaitingRoot(t, pool, 5, 20)
				seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})
				apply("version-6", version(gatedRoot, gateDoc, 6, tc.seq))
				inVersionMode(t, pool, gatedRoot)
				assertWait(t, pool, 6, tc.by, tc.detail, 0)
			})
		}
		t.Run("W9", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 4)
			seedGate(t, pool, onBasisAt(4, 3))
			apply("ancestor-version-4", version(basisAncestor, basisDoc, 4, 30))
			if gate := assertHashGate(t, pool, gatedRoot, true, true, 4); !gate.OnBasis() {
				t.Fatalf("the spec row = %+v, want it on its basis", gate)
			}
			assertNothingSent(t, pool)
		})
		t.Run("W11", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 3)
			seedGate(t, pool, onBasisAt(3, 3))
			apply("version-4", version(gatedRoot, gateDoc, 4, 30))
			if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
				t.Fatalf("the spec row = %+v, want its basis ended at once", gate)
			}
			assertTreeTold(t, pool, toEveryone(gateMovedBody(record.DesignStepSpec, gateDoc, 4, false)))
		})
		t.Run("W12c", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 2)
			seedGate(t, pool, pendingAt(0))
			apply("version-4", version(gatedRoot, gateDoc, 4, 30))
			if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
				t.Fatalf("the spec row = %+v, want its wait ended at once", gate)
			}
			const newer = "Version 4 of the primary document of LEGION-208 (dispatch://LEGION-208/spec), the root's own document, is newer than version 3, which the step was registered at."
			if ended := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(ended) != 1 || !strings.Contains(ended[0].Reason, newer) {
				t.Fatalf("basis-ended notices = %+v, want one saying %q", ended, newer)
			}
		})
		t.Run("W13", func(t *testing.T) {
			t.Parallel()
			pool, apply := carriedRig(t, record.DesignGate{Issue: "LEGION-209", ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(3),
				ApprovedMark: hashMark(10), Carried: true})
			apply("old-root-approved-4", stepApproval(gatedRoot, gateDoc, 4, hashMark(40)))
			assertHashGate(t, pool, "LEGION-209", true, true, 4)
			inVersionMode(t, pool, "LEGION-209")
			if opened := noticesOfKind(t, pool, "LEGION-209", "carried-gate-opened"); len(opened) != 1 || opened[0].Actor != askPerson.Name() || opened[0].Version != 4 {
				t.Fatalf("carried-gate-opened notices = %+v, want today's, by %s", opened, askPerson.Name())
			}
		})
		t.Run("W15", func(t *testing.T) {
			t.Parallel()
			pool, _, apply := registeredPending(t)
			apply("read", seedRead(standing("approved", nil), ancestorAtWork))
			if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
				t.Fatalf("the spec step = %#v, want its wait ended by the newer version, as today", gate)
			}
			assertNoticeCount(t, pool, "basis-ended", 1)
		})
		t.Run("W21", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashWaitingRoot(t, pool, 5, 20)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})
			apply("register-6", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, Version: 6, DispatchVersion: 6,
				Since: hashMark(25), RequestWaitsOnAgent: true})
			inVersionMode(t, pool, gatedRoot)
			assertWait(t, pool, 6, record.AnsweredByVersion, "version 6", 0)
		})
	})

	t.Run("W21", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashWaitingRoot(t, pool, 5, 20)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(4), ApprovedMark: hashMark(5)})

		apply("register-6", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, Version: 6, DispatchVersion: 6,
			Since: hashMark(25), RequestWaitsOnAgent: true, DigestOwed: new(true), VerdictMark: hashMark(25)})
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 4); !record.DigestOwed(gate) || gate.LatestVersion != 6 {
			t.Fatalf("the spec row = %+v, want version 6 owing its digest", gate)
		}
		assertWait(t, pool, 5, "", "", 0)

		apply("digest-6", digestOf(t, gatedRoot, gateDoc, 6, 31, false, 0))
		assertHashGate(t, pool, gatedRoot, false, false, 4)
		assertWait(t, pool, 6, record.AnsweredByVersion, "version 6", 0)
	})

	t.Run("W22", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 7)
		seedGate(t, pool, openAt(7, 7, 10, 10))

		apply("seed-read", gateSeedRead(gatedRoot, gateDoc, 8, 9, hashMark(40), true, false, hashMark(41)))
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 8); !record.DigestOwed(gate) || gate.LatestVersion != 9 {
			t.Fatalf("the spec row = %+v, want version 9 owing its digest", gate)
		}
		assertNothingSent(t, pool)

		apply("digest-9", digestOf(t, gatedRoot, gateDoc, 9, 50, true, 8))
		assertHashGate(t, pool, gatedRoot, true, true, 8)
		assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 1)
		for _, kind := range []record.OutboxKind{record.OutboxKindRoleMessage, record.OutboxKindNotice, record.OutboxKindGateSeed} {
			assertOutboxCount(t, pool, string(kind), 0)
		}
	})

	t.Run("W23", func(t *testing.T) {
		t.Parallel()
		registered := func(t *testing.T, pool *pgxpool.Pool) {
			t.Helper()
			gate := assertHashGate(t, pool, gatedRoot, true, true, 4)
			if !gate.OnBasis() || gate.Basis.RootVersion != 4 {
				t.Fatalf("the spec row = %+v (basis %+v), want it still on its basis at root version 4", gate, gate.Basis)
			}
			assertNoticeCount(t, pool, "design-approved", 0)
			assertNoticeCount(t, pool, "basis-ended", 0)
			assertOutboxCount(t, pool, string(record.OutboxKindRoleMessage), 0)
		}
		again := intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4, DispatchVersion: 4, Basis: approvedBasis(), ViewOf: basisAncestor}
		t.Run("while the root's version owes its digest", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 3)
			seedLiveAncestor(t, pool)
			stood := onBasisAt(3, 3)
			stood.Verdict, stood.ToldOpen = &record.GateVerdict{Version: 3, Current: false, Mark: hashMark(9)}, new(true)
			seedGate(t, pool, stood)
			apply("version-4", versionOf(t, owedVersion, gatedRoot, gateDoc, 4, 30))
			if gate := assertHashGate(t, pool, gatedRoot, false, true, 3); !gate.OnBasis() || !record.DigestOwed(gate) {
				t.Fatalf("the spec row = %+v, want it on its basis while version 4 owes its digest", gate)
			}

			fact := again
			fact.Since, fact.DigestOwed = record.EventMark{Seq: 31}, new(true)
			apply("register-again", fact)
			registered(t, pool)

			apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 32, false, 0))
			registered(t, pool)
		})
		t.Run("with the verdict floor at the held verdict's sequence", func(t *testing.T) {
			t.Parallel()
			pool, apply := rig(t)
			hashTree(t, pool, 4)
			seedLiveAncestor(t, pool)
			stood := onBasisAt(4, 3)
			stood.Verdict, stood.ToldOpen = &record.GateVerdict{Version: 4, Current: false, Mark: hashMark(30)}, new(true)
			seedGate(t, pool, stood)

			fact := again
			fact.Since, fact.DigestOwed, fact.Verdict = record.EventMark{Seq: 30}, new(false), new(false)
			fact.VerdictMark = record.EventMark{Seq: 30, At: hashMark(30).At.Add(time.Minute)}
			apply("register-again", fact)
			registered(t, pool)

			apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 31, false, 0))
			registered(t, pool)
		})
	})

	t.Run("W24", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		seedGatedTree(t, pool)
		seedLiveAncestor(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4,
			Verdict: &record.GateVerdict{Version: 3, Current: false, Mark: hashMark(9)}, ToldOpen: new(false)})

		fact := onBasis(approvedBasis(), 31)
		fact.DigestOwed = new(true)
		apply("register-on-basis", fact)

		gate := assertHashGate(t, pool, gatedRoot, true, true, 4)
		if !gate.OnBasis() || gate.Basis.RootVersion != 4 || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v (basis %+v), want it open on its basis at root version 4 while 4 owes its digest", gate, gate.Basis)
		}
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Ref != "dispatch://LEGION-100/spec" || approved[0].Version != 3 || approved[0].Actor != "user:alice" {
			t.Fatalf("design-approved notices = %+v, want one naming LEGION-100's document at version 3 as the basis", approved)
		}
		rows, err := pool.Query(t.Context(), `select payload->>'body' from outbox where kind = 'role_message' and issue = $1 order by id`, gatedRoot)
		if err != nil {
			t.Fatalf("read the role messages: %v", err)
		}
		bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(bodies) == 0 || !strings.HasPrefix(bodies[0], "The design gate of LEGION-208 opened") {
			t.Fatalf("role messages = %q (%v), want the opening told to the tree", bodies, err)
		}
		if took := toldVersions(t, pool, gatedRoot)[gatedRoot+"/architect"]; took[record.DesignStepSpec] != 4 {
			t.Fatalf("the root architect's row takes %v, want the baseline of version 4 the first opening took", took)
		}
	})

	t.Run("W25", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		seedGatedTree(t, pool)
		seedLiveAncestor(t, pool)
		seedGate(t, pool, pendingAt(3))

		apply("version-4", versionOf(t, owedVersion, gatedRoot, gateDoc, 4, 30))
		apply("read", seedRead(standing("approved", new(false)), ancestorAtWork))

		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); !gate.PendingOnBasis() || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v, want it still pending while version 4 owes its digest", gate)
		}
		assertNoticeCount(t, pool, "design-approved", 0)
		assertNoticeCount(t, pool, "resting-root", 0)
		if bodies := messageBodies(t, pool); len(bodies) != 0 {
			t.Fatalf("Dispatch messages = %q, want no basis message", bodies)
		}

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 31, false, 0))
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); gate.Basis != nil {
			t.Fatalf("the spec row = %+v, want its wait ended", gate)
		}
		assertNoticeCount(t, pool, "basis-ended", 1)
		assertNoticeCount(t, pool, "design-approved", 0)
	})

	stoodWhileOwed := func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact)) {
		t.Helper()
		seedLiveAncestor(t, pool)
		stood := onBasisAt(3, 3)
		stood.Verdict, stood.ToldOpen = &record.GateVerdict{Version: 3, Current: false, Mark: hashMark(9)}, new(true)
		seedGate(t, pool, stood)
		apply("version-4", versionOf(t, owedVersion, gatedRoot, gateDoc, 4, 30))
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 3); !gate.OnBasis() || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v, want it on its basis while version 4 owes its digest", gate)
		}
	}

	t.Run("W26", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 3)
		stoodWhileOwed(t, pool, apply)

		apply("ancestor-digest-4", digestOf(t, basisAncestor, basisDoc, 4, 50, false, 0))
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 0); gate.Basis != nil || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v, want its basis ended while version 4 owes its digest, told open as before", gate)
		}
		assertNoticeCount(t, pool, "basis-ended", 1)

		newer := approvedBasis()
		newer.Version, newer.Approval = 4, record.EventMark{Seq: 60, At: basisApprovedAt.Add(time.Hour)}
		newer.Serves = []string{"dispatch://LEGION-100/spec#b-r1@v4"}
		fact := onBasis(newer, 31)
		fact.DigestOwed = new(true)
		apply("register-on-a-new-basis", fact)
		onNewBasis := func() {
			t.Helper()
			gate := assertHashGate(t, pool, gatedRoot, true, true, 4)
			if !gate.OnBasis() || gate.Basis.Version != 4 || gate.Basis.Approval != newer.Approval || gate.Basis.RootVersion != 4 {
				t.Fatalf("the spec row = %+v (basis %+v), want it open on the approval of LEGION-100's version 4 at root version 4", gate, gate.Basis)
			}
		}
		onNewBasis()

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 32, false, 0))
		onNewBasis()
		assertNoticeCount(t, pool, "basis-ended", 1)
		assertOutboxCount(t, pool, string(record.OutboxKindRoleMessage), 0)
	})

	t.Run("W27", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		seedGatedTree(t, pool)
		stoodWhileOwed(t, pool, apply)

		fact := onBasis(pendingBasis(), 31)
		fact.DigestOwed = new(true)
		apply("register-pending", fact)
		if gate := assertHashGate(t, pool, gatedRoot, false, true, 0); !gate.PendingOnBasis() || gate.Basis.RootVersion != 4 || !record.DigestOwed(gate) {
			t.Fatalf("the spec row = %+v (basis %+v), want it pending at root version 4 while 4 owes its digest, told open as before", gate, gate.Basis)
		}

		apply("read", seedRead(standing("approved", new(false)), ancestorAtWork))
		openOnBasis := func() {
			t.Helper()
			gate := assertHashGate(t, pool, gatedRoot, true, true, 4)
			if !gate.OnBasis() || gate.Basis.Version != 4 || gate.Basis.RootVersion != 4 ||
				gate.Basis.Approval != (record.EventMark{Seq: 60, At: hashMark(60).At}) || gate.Basis.Approver != askPerson.Name() {
				t.Fatalf("the spec row = %+v (basis %+v), want it open on the person's approval of LEGION-100's version 4 at m60, at root version 4", gate, gate.Basis)
			}
		}
		openOnBasis()
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Ref != "dispatch://LEGION-100/spec" || approved[0].Version != 4 || approved[0].Actor != askPerson.Name() {
			t.Fatalf("design-approved notices = %+v, want the one that names LEGION-100's version 4 as the basis", approved)
		}

		apply("digest-4", digestOf(t, gatedRoot, gateDoc, 4, 32, false, 0))
		openOnBasis()
		assertNoticeCount(t, pool, "basis-ended", 0)
	})

	t.Run("W28", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		seedGatedTree(t, pool)
		seedLiveAncestor(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 1,
			Verdict: &record.GateVerdict{Version: 1, Current: false, Mark: hashMark(9)}, ToldOpen: new(false)})
		apply("version-2", versionOf(t, owedVersion, gatedRoot, gateDoc, 2, 20))
		apply("version-3", versionOf(t, owedVersion, gatedRoot, gateDoc, 3, 21))
		fact := onBasis(pendingBasis(), 22)
		fact.Version, fact.DispatchVersion, fact.DigestOwed = 3, 3, new(true)
		apply("register-pending", fact)
		stillPending := func(owed bool) {
			t.Helper()
			if gate := assertHashGate(t, pool, gatedRoot, false, false, 0); !gate.PendingOnBasis() || gate.Basis.RootVersion != 3 || record.DigestOwed(gate) != owed {
				t.Fatalf("the spec row = %+v (basis %+v), want it pending at root version 3, owing its digest %t", gate, gate.Basis, owed)
			}
			assertNoticeCount(t, pool, "design-approved", 0)
		}
		stillPending(true)

		apply("digest-2", digestOf(t, gatedRoot, gateDoc, 2, 23, true, 2))
		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.Verdict == nil || gate.Verdict.Version != 2 || !gate.Verdict.Current {
			t.Fatalf("the spec row = %+v (verdict %+v), want the verdict true at 2", gate, gate.Verdict)
		}
		stillPending(true)
		apply("read-in-the-window", seedRead(standing("approved", new(false)), ancestorAtWork))
		stillPending(true)

		seeds := pendingSeeds(t, pool, gatedRoot)
		apply("digest-3", digestOf(t, gatedRoot, gateDoc, 3, 24, false, 0))
		stillPending(false)
		assertNoticeCount(t, pool, "basis-ended", 0)
		if queued := pendingSeeds(t, pool, gatedRoot); len(queued) != len(seeds)+1 || queued[len(queued)-1] != theSeed {
			t.Fatalf("pending-basis seeds = %#v, want the %d before the digest of 3 and its %#v", queued, len(seeds), theSeed)
		}

		apply("seed-read", seedRead(standing("approved", new(false)), ancestorAtWork))
		gate := assertHashGate(t, pool, gatedRoot, true, true, 3)
		if !gate.OnBasis() || gate.Basis.Version != 4 || gate.Basis.RootVersion != 3 ||
			gate.Basis.Approval != (record.EventMark{Seq: 60, At: hashMark(60).At}) || gate.Basis.Approver != askPerson.Name() {
			t.Fatalf("the spec row = %+v (basis %+v), want it open on the person's approval of LEGION-100's version 4 at m60, at root version 3", gate, gate.Basis)
		}
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Ref != "dispatch://LEGION-100/spec" || approved[0].Version != 4 || approved[0].Actor != askPerson.Name() {
			t.Fatalf("design-approved notices = %+v, want the one that names LEGION-100's version 4 as the basis", approved)
		}
	})

	t.Run("W29", func(t *testing.T) {
		t.Parallel()
		pool, apply := rig(t)
		hashTree(t, pool, 4)
		seedGate(t, pool, openAt(5, 4, 10, 30))
		var earlier int64
		if err := pool.QueryRow(t.Context(), `insert into daemon_boot (project, started_at) values ('LEGION', $1) returning id`, basisEngineNow).Scan(&earlier); err != nil {
			t.Fatalf("record the earlier release's boot: %v", err)
		}
		var reset record.GateReset
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reset, err = record.ResetGatesAfterEarlierRelease(ctx, tx, record.NewStore(), "LEGION", steps, basisEngineNow)
			return err
		}); err != nil {
			t.Fatalf("the boot's reset: %v", err)
		}
		want := record.GateReset{EarlierBoot: earlier, Rows: 1, Seeds: 1, Moved: []record.GatesMoved{{Issue: gatedRoot, Changes: []record.StateFieldChange{
			{Field: record.StateFieldDesignGate, Step: string(record.DesignStepSpec), Old: json.RawMessage(`"open"`), New: json.RawMessage(`"closed"`)}}}}}
		if !reflect.DeepEqual(reset, want) {
			t.Fatalf("the reset answered %+v, want %+v: the spec row put in version mode, its move from open to closed, and its seed queued", reset, want)
		}
		if gate := assertHashGate(t, pool, gatedRoot, false, false, 4); gate.Verdict != nil || gate.ToldOpen != nil {
			t.Fatalf("the spec row = %+v (verdict %+v), want it in version mode", gate, gate.Verdict)
		}
		for _, kind := range []record.OutboxKind{record.OutboxKindRoleMessage, record.OutboxKindNotice, record.OutboxKindDesignChanges} {
			assertOutboxCount(t, pool, string(kind), 0)
		}
		assertOutboxCount(t, pool, string(record.OutboxKindGateSeed), 1)

		apply("seed-read", gateSeedRead(gatedRoot, gateDoc, 4, 5, hashMark(10), false, true, hashMark(40)))

		assertHashGate(t, pool, gatedRoot, true, true, 4)
		opened := openedWithVerdict(4, 5)
		assertTreeTold(t, pool, [3]string{opened + " " + nothingChangedClause(4), opened + " " + treeNothingChangedClause(4), opened + " " + nothingChangedClause(4)})
		approved := noticesOfKind(t, pool, gatedRoot, "design-approved")
		if len(approved) != 1 || approved[0].Version != 4 || approved[0].Actor != askPerson.Name() || approved[0].Review != hashMark(10) ||
			approved[0].Artifact != gateDoc {
			t.Fatalf("design-approved notices = %+v, want one of version 4 by %s, at the approval's mark m10", approved, askPerson.Name())
		}
		assertOutboxCount(t, pool, string(record.OutboxKindNotice), 1)
		assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
	})
}
