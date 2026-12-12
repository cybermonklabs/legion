package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// closeHistory is source data decoded by the live event decoder, not authority attached to the
// closing fact. The issue was created at from (S=1), its status changed from that to status at S=2,
// then a comment advanced the complete reading to V=3.
func closeHistory(t *testing.T, key, from, status string, actor dispatch.Actor, links []intake.PullRequestLink) (intake.DispatchIssue, []json.RawMessage) {
	t.Helper()
	external := make([]map[string]string, 0, len(links))
	detail := make([]dispatch.IssueLink, 0, len(links))
	for _, link := range links {
		url := fmt.Sprintf("https://github.com/%s/pull/%d", link.Repo, link.Number)
		external = append(external, map[string]string{"url": url})
		detail = append(detail, dispatch.IssueLink{URL: url})
	}
	created := map[string]any{"key": key, "status": from, "title": "the complete reading", "parent": waitRoot,
		"rank": "V", "labels": []string{}, "resolved_repo": waitRepo, "blocked_by": []string{}, "external_links": external}
	payload := maps.Clone(created)
	payload["status"], payload["changed"] = status, []string{"status"}
	var events []json.RawMessage
	for _, event := range []map[string]any{
		{"issue_key": key, "seq": 1, "type": "issue.created", "actor": dispatch.Actor{Kind: "user", ID: "the-author"}, "payload": created},
		{"issue_key": key, "seq": 2, "type": "issue.updated", "actor": actor, "payload": payload},
		{"issue_key": key, "seq": 3, "type": "comment.created", "actor": dispatch.Actor{Kind: "user", ID: "the-author"}, "payload": map[string]any{"body": "the later comment"}},
	} {
		event["id"], event["notify"], event["project"] = event["seq"], true, "LEGION"
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, raw)
	}
	decoded, unread, err := intake.DecodeDispatchEvent("LEGION", key, events[1])
	if err != nil || len(unread) != 0 {
		t.Fatalf("decode the status source: %v, unread %v", err, unread)
	}
	if fact, ok := decoded.(intake.DispatchIssue); !ok || fact.Status != status {
		t.Fatalf("the decoded source is %#v, want the actual status change", decoded)
	}
	reading := intake.ObservedIssue(dispatch.Issue{Key: key, Project: "LEGION", Status: status, Title: "the complete reading",
		Parent: record.ParentOf(waitRoot), Rank: "V", ResolvedRepo: waitRepo, LastSeq: 3, Links: detail, LinksKnown: true})
	return reading, events
}

func closeSourceOf(t *testing.T, recorded record.Issue, reading intake.DispatchIssue, events []json.RawMessage) *intake.ReadingSource {
	t.Helper()
	change, err := intake.NewestStatusChange(events, reading.Seq)
	if err != nil {
		t.Fatal(err)
	}
	return &intake.ReadingSource{Reading: reading, LinksAfter: recorded.LastDispatchSeq, Change: change}
}

func mirrorCloseReading(t *testing.T, rig *waitRig, reading intake.DispatchIssue) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: reading.Key, Project: "LEGION", Seq: reading.Seq,
			Status: record.Carry(reading.Status), Parent: record.Carry(reading.Parent)})
	})
}

func pendingCloseRig(t *testing.T, role claim.Role) *waitRig {
	t.Helper()
	rig := newWaitRig(t, role)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	return rig
}

func closeReadingOpen(t *testing.T, rig *waitRig, key string) bool {
	t.Helper()
	var rows []record.DispatchIssueRow
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		rows, err = rig.engine.store.DispatchIssuesOf(t.Context(), tx, []string{key})
		return err
	})
	// The read also holds the row of each issue key's row lists as a blocker.
	row := ownMirror(rows, key)
	if row.Key != key {
		t.Fatalf("%s has no mirror row, want its newer observation", key)
	}
	issue := rig.issue(key)
	return record.ChildOpen(row, &issue)
}

func TestProspectiveCloseConsumesItsPhaseReading(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
	mirrorCloseReading(t, rig, reading)
	reads := 0
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		reads++
		if recorded.Phase != phase.Verifying || rig.issue(waitChild).Phase != phase.Verifying {
			t.Fatal("the source was not read before the committed close")
		}
		// A separate write can take the fact lock here: the source callback holds no read
		// transaction or fact lock. This is the ordinary Reader route, with no ReadTotals.
		seedRecord(t, rig.pool, func(tx pgx.Tx) error { return intake.SerializeFacts(ctx, tx) })
		return closeSourceOf(t, recorded, reading, events), nil
	}
	root := rig.issue(waitRoot)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closed := rig.issue(waitChild)
	if reads != 1 || closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq != reading.Seq ||
		closed.DispatchStatus != reading.Status || closed.Title != reading.Title || closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the checks close did not consume its phase source once: reads %d, child %+v", reads, closed)
	}
	rig.fact(intake.ControllerTick{})
	if reads != 1 || closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the consumed reading was read again or held the parent: reads %d", reads)
	}
	if after := rig.issue(waitRoot); after.Phase != root.Phase || after.Status != root.Status || after.Generation != root.Generation {
		t.Fatalf("consuming a child's phase source moved the parent: before %+v, after %+v", root, after)
	}
}

// DispatchIssuesOf reads, with a key's own mirror row, the row of each issue that row lists as a
// blocker. The closing child's row lists a blocker whose own row shows in_progress at a sequence
// past the child's reading. That row is the blocker's reading, not the child's, so the checks close
// still consumes the child's phase reading as TestProspectiveCloseConsumesItsPhaseReading requires,
// and logs no unprepared-close Warn.
func TestProspectiveCloseConsumesItsPhaseReadingBesideANewerBlockerRow(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
	const blocker = "LEGION-299"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := rig.engine.store.PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: blocker, Project: "LEGION", Seq: reading.Seq + 10,
			Status: record.Carry("in_progress")}); err != nil {
			return err
		}
		return rig.engine.store.PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: reading.Key, Project: "LEGION", Seq: reading.Seq,
			Status: record.Carry(reading.Status), Parent: record.Carry(reading.Parent), Blockers: record.Carry([]string{blocker})})
	})
	var logged testlog.Buffer
	rig.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
	reads := 0
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		reads++
		return closeSourceOf(t, recorded, reading, events), nil
	}
	root := rig.issue(waitRoot)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closed := rig.issue(waitChild)
	if reads != 1 || closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq != reading.Seq ||
		closed.DispatchStatus != reading.Status || closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the checks close took its blocker's newer row for the child's own and consumed nothing: reads %d, child %+v", reads, closed)
	}
	if line := logged.String(); strings.Contains(line, unpreparedCloseLine) {
		t.Fatalf("the close with a valid prepared source logged the unprepared-close Warn: %s", line)
	}
	if after := rig.issue(waitRoot); after.Phase != root.Phase || after.Status != root.Status || after.Generation != root.Generation {
		t.Fatalf("consuming a child's phase source moved the parent: before %+v, after %+v", root, after)
	}
}

func TestProspectiveCloseLeavesAPersonsNewerReadingOpen(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	reading, events := closeHistory(t, waitChild, "retro", "in_progress", dispatch.Actor{Kind: "user", ID: "the-person"}, nil)
	mirrorCloseReading(t, rig, reading)
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		return closeSourceOf(t, recorded, reading, events), nil
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closed := rig.issue(waitChild)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq >= reading.Seq || !closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the person's source was consumed or the independent checks close was lost: %+v", closed)
	}
	decoded, _, err := intake.DecodeDispatchEvent("LEGION", waitChild, events[1])
	if err != nil {
		t.Fatal(err)
	}
	rig.fact(decoded)
	if !closeReadingOpen(t, rig, waitChild) {
		t.Fatal("applying the person's actual status event stopped holding the parent")
	}
}

func TestProspectiveCloseReadsNoSourceThroughAnotherHold(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"an open defect", "a running check look", "an unrelated linked pull request"} {
		t.Run(hold, func(t *testing.T) {
			role := claim.Role("")
			if hold == "a running check look" {
				role = claim.RoleTester
			}
			rig := pendingCloseRig(t, role)
			reading, _ := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
			mirrorCloseReading(t, rig, reading)
			switch hold {
			case "an open defect":
				rig.seedDefect(waitChild, "the unrelated defect still holds")
			case "a running check look":
				rig.seedCheck(waitChild, waitGeneration, waitChildMerge, "")
			case "an unrelated linked pull request":
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return rig.engine.store.ReplacePullRequestLinks(t.Context(), tx, waitChild,
						[]record.PullRequestLink{{Issue: waitChild, Repo: deployLink.Repo, Number: deployLink.Number}})
				})
			}
			reads := 0
			rig.engine.cfg.ReadCloseSource = func(context.Context, record.Issue, *intake.DispatchIssue) (*intake.ReadingSource, error) {
				reads++
				t.Error("an unrelated hold did not prevent the source read")
				return nil, nil
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
			rig.fact(intake.ControllerTick{})
			rig.fact(intake.DaemonBooted{})
			if reads != 0 || rig.issue(waitChild).Status == record.DoneStatus {
				t.Fatalf("the unrelated hold was cleared: reads %d, child %+v", reads, rig.issue(waitChild))
			}
		})
	}
}

// closeRace applies a fact through its normal Reader and changes the competing state after all
// preparation, before ApplyFact opens the write transaction. It has no handler shortcut.
type closeRace struct {
	*Engine
	after func()
}

func (r closeRace) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	ctx = r.Engine.ReadFact(ctx, pool, fact)
	r.after()
	return ctx
}

func TestPreparedCloseRechecksGenerationMirrorAndLinkScope(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"generation", "mirror", "link scope"} {
		t.Run(race, func(t *testing.T) {
			rig := pendingCloseRig(t, "")
			var links []intake.PullRequestLink
			if race == "link scope" {
				links = []intake.PullRequestLink{deployLink}
				rig.seedChild("LEGION-210", phase.Verifying, "testing")
				// It is ready, but the closing fact does not judge it until taking a source's
				// newly displaced link. A race must not use the original empty affected set.
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					answer, err := json.Marshal(answerOf("LEGION-210", nil))
					if err != nil {
						return err
					}
					_, err = rig.engine.store.PutCheckRead(t.Context(), tx, record.CheckRead{Issue: "LEGION-210", Generation: waitGeneration,
						ReadAt: rig.now, RecordedAt: rig.now, Answer: answer})
					return err
				})
			}
			reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, links)
			mirrorCloseReading(t, rig, reading)
			rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
				return closeSourceOf(t, recorded, reading, events), nil
			}
			reader := closeRace{Engine: rig.engine, after: func() {
				switch race {
				case "generation":
					changed := rig.issue(waitChild)
					changed.Generation++
					seedRecord(t, rig.pool, func(tx pgx.Tx) error { return rig.engine.store.PutIssue(t.Context(), tx, changed) })
				case "mirror":
					newer := reading
					newer.Seq++
					mirrorCloseReading(t, rig, newer)
				case "link scope":
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						return rig.engine.store.ReplacePullRequestLinks(t.Context(), tx, "LEGION-210",
							[]record.PullRequestLink{{Issue: "LEGION-210", Repo: deployLink.Repo, Number: deployLink.Number}})
					})
				}
			}}
			answer := answerOf(waitChild, nil, passing("c-after", waitChildMerge))
			fact := intake.CloseChecksRead{Issue: waitChild, Generation: waitGeneration, ReadAt: rig.now.AddDate(0, 0, 1), Answer: &answer}
			if _, err := intake.ApplyFact(t.Context(), rig.pool, "api", "the-racing-close", fact, reader, admissionStub{}); err != nil {
				t.Fatal(err)
			}
			closed := rig.issue(waitChild)
			if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq >= reading.Seq || !closeReadingOpen(t, rig, waitChild) {
				t.Fatalf("%s invalidation consumed the reading or undid the real close: %+v", race, closed)
			}
		})
	}
}

// The real close waits for this process's boot (judgeCloseNoting, awaitsBoot), which it reads under
// the fact lock when the fact applies, after the fact's preparation. Here the boot's fact commits
// between the two: the preparation must still select the closing child and read its source, so
// the close the fact makes once the boot has applied consumes the child's phase reading.
func TestAClosePreparedBeforeTheBootCommitsConsumesItsPhaseReading(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
	mirrorCloseReading(t, rig, reading)
	const bootEvent = "the-boot-after-the-close-preparation"
	rig.engine.AwaitBoot("api", bootEvent)
	var logged testlog.Buffer
	rig.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
	reads := 0
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		reads++
		return closeSourceOf(t, recorded, reading, events), nil
	}
	root := rig.issue(waitRoot)
	reader := closeRace{Engine: rig.engine, after: func() {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			_, err := rig.engine.store.MarkProcessed(t.Context(), tx, "api", bootEvent)
			return err
		})
	}}
	answer := answerOf(waitChild, nil, passing("c-after", waitChildMerge))
	fact := intake.CloseChecksRead{Issue: waitChild, Generation: waitGeneration, ReadAt: rig.now.AddDate(0, 0, 1), Answer: &answer}
	if _, err := intake.ApplyFact(t.Context(), rig.pool, "api", "the-close-across-the-boot", fact, reader, admissionStub{}); err != nil {
		t.Fatal(err)
	}
	closed := rig.issue(waitChild)
	if reads != 1 || closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq != reading.Seq ||
		closed.DispatchStatus != reading.Status || closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the close prepared before the boot committed did not consume its phase source once: reads %d, child %+v", reads, closed)
	}
	if line := logged.String(); strings.Contains(line, unpreparedCloseLine) {
		t.Fatalf("the close prepared before the boot committed logged the unprepared-close Warn: %s", line)
	}
	if after := rig.issue(waitRoot); after.Phase != root.Phase || after.Status != root.Status || after.Generation != root.Generation {
		t.Fatalf("consuming a child's phase source moved the parent: before %+v, after %+v", root, after)
	}
}

func TestCloseSourceConsumptionClosesAnotherHolder(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	const holder = "LEGION-210"
	rig.seedChild(holder, phase.Verifying, "testing")
	// The holder last observed retro, as the closing child did, so its history's testing is a real
	// status change rather than a write of the status it already showed.
	held := rig.issue(holder)
	held.DispatchStatus = "retro"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return rig.engine.store.PutIssue(t.Context(), tx, held) })
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.ReplacePullRequestLinks(t.Context(), tx, holder,
			[]record.PullRequestLink{{Issue: holder, Repo: deployLink.Repo, Number: deployLink.Number}})
	})
	rig.read(holder, answerOf(holder, nil))
	readings := map[string]intake.DispatchIssue{}
	histories := map[string][]json.RawMessage{}
	for _, key := range []string{waitChild, holder} {
		var links []intake.PullRequestLink
		if key == waitChild {
			links = []intake.PullRequestLink{deployLink}
		}
		readings[key], histories[key] = closeHistory(t, key, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, links)
		mirrorCloseReading(t, rig, readings[key])
	}
	var read []string
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		read = append(read, recorded.Key)
		return closeSourceOf(t, recorded, readings[recorded.Key], histories[recorded.Key]), nil
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	for _, key := range []string{waitChild, holder} {
		issue := rig.issue(key)
		if issue.Phase != phase.Done || issue.Status != record.DoneStatus || issue.LastDispatchSeq != readings[key].Seq || closeReadingOpen(t, rig, key) {
			t.Fatalf("source consumption did not close and consume %s before the parent decision: %+v (reads %v)", key, issue, read)
		}
	}
	slices.Sort(read)
	if !slices.Equal(read, []string{waitChild, holder}) {
		t.Fatalf("the source-induced close read %v, want each affected member once", read)
	}
	if links := storedLinks(t, rig.pool, holder); len(links) != 0 {
		t.Fatalf("the closed holder still owns the transferred link: %+v", links)
	}
}

func TestAnUnprovedCloseKeepsItsCloseAndRecoversOnTheTick(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
	mirrorCloseReading(t, rig, reading)
	var logged testlog.Buffer
	rig.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
	reads := 0
	failure := errors.New("the from-zero history read failed")
	rig.engine.cfg.ReadCloseSource = func(context.Context, record.Issue, *intake.DispatchIssue) (*intake.ReadingSource, error) {
		reads++
		return nil, failure
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	if issue := rig.issue(waitChild); issue.Phase != phase.Done || issue.Status != record.DoneStatus ||
		issue.LastDispatchSeq >= reading.Seq || !closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the outage hid the real close or bypassed the parent's hold: %+v", issue)
	}
	if line := logged.String(); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "issue="+waitChild) ||
		!strings.Contains(line, unpreparedCloseLine) {
		t.Fatalf("the unproved close has no issue-named Warn: %s", line)
	}
	source := closeSourceOf(t, rig.issue(waitChild), reading, events)
	rig.fact(intake.ControllerTick{Observed: []intake.IssueStatus{{Key: waitChild, Status: reading.Status, Seq: reading.Seq,
		Parent: reading.Parent, Source: source}}})
	if issue := rig.issue(waitChild); issue.Phase != phase.Done || issue.Status != record.DoneStatus ||
		issue.LastDispatchSeq != reading.Seq || closeReadingOpen(t, rig, waitChild) || reads != 1 {
		t.Fatalf("the tick did not consume its recovered source, or an ordinary fact re-read it: %+v, reads %d", issue, reads)
	}
}

func TestADepartureInALingeringTreePreparesItsVerifyingAncestor(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	const grandchild = "LEGION-210"
	rig.seedChild(grandchild, phase.Implementing, "in_progress")
	departing := rig.issue(grandchild)
	departing.Parent = record.ParentOf(waitChild)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.PutIssue(t.Context(), tx, departing)
	})
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	root := rig.issue(waitRoot)
	until := rig.now.Add(rig.engine.cfg.Linger)
	root.Phase, root.Status, root.LingerUntil = phase.Done, record.DoneStatus, &until
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.PutIssue(t.Context(), tx, root)
	})
	reading, events := closeHistory(t, waitChild, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(waitChild)}, nil)
	mirrorCloseReading(t, rig, reading)
	var logged testlog.Buffer
	rig.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
	var read []string
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		read = append(read, recorded.Key)
		if recorded.Phase != phase.Verifying || rig.issue(waitChild).Phase != phase.Verifying {
			t.Fatal("the departure did not prepare its ancestor before the close")
		}
		return closeSourceOf(t, recorded, reading, events), nil
	}

	rig.fact(intake.DispatchIssue{Key: grandchild, Seq: 2, Type: "issue.updated", Status: "backlog",
		Title: grandchild, Parent: waitChild, Rank: "V", ResolvedRepo: waitRepo, PersonActor: "the-person", LinksKnown: true})

	closed := rig.issue(waitChild)
	if !slices.Equal(read, []string{waitChild}) || closed.Phase != phase.Done || closed.Status != record.DoneStatus ||
		closed.LastDispatchSeq != reading.Seq || closeReadingOpen(t, rig, waitChild) {
		t.Fatalf("the lingering tree's departure did not prepare and consume its ancestor's reading: reads %v, ancestor %+v", read, closed)
	}
	// This rig has no admission observer. Leave parks the phase without recording Dispatch's move.
	left := rig.issue(grandchild)
	if left.Phase != phase.Done || left.Status != departing.Status || left.DispatchStatus != departing.DispatchStatus ||
		left.LastDispatchSeq != departing.LastDispatchSeq {
		t.Fatalf("the engine-only departure changed more than its phase: before %+v, after %+v", departing, left)
	}
	if line := logged.String(); strings.Contains(line, unpreparedCloseLine) {
		t.Fatalf("the prepared ancestor close logged an unprepared-source Warn: %s", line)
	}
}

func TestALingeringChecksCloseConsumesItsSourceWithoutReadingItsAncestor(t *testing.T) {
	t.Parallel()
	rig := pendingCloseRig(t, "")
	const (
		member       = "LEGION-210"
		memberNumber = 44
		memberHead   = "7777777777777777777777777777777777777777"
		memberMerge  = waitLaterMerge
	)
	seedIssue(t, rig.pool, record.Issue{Key: member, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo,
		Tree: waitRoot, Project: "LEGION", Title: member, Parent: record.ParentOf(waitChild), Phase: phase.Merging,
		Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "V", LastDispatchSeq: 1})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: member, Role: claim.RoleMerger, Claim: "member-merger", HandoffCommit: memberHead})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: member, Repo: waitRepo, Number: memberNumber,
		Branch: "legion/" + member, Base: "main", HeadSHA: memberHead, Failing: []string{}})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: memberNumber, MergeSHA: memberMerge, HeadSHA: memberHead,
		Base: "main", MergedAt: rig.now})
	rig.stands(member, phase.Verifying, "testing")
	rig.read(waitChild, answerOf(waitChild, nil, passing("ancestor-after", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	before := rig.issue(waitChild)
	root := rig.issue(waitRoot)
	until := rig.now.Add(rig.engine.cfg.Linger)
	root.Phase, root.Status, root.LingerUntil = phase.Done, record.DoneStatus, &until
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.PutIssue(t.Context(), tx, root)
	})
	reading, events := closeHistory(t, member, "retro", "testing", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(member)}, nil)
	reading.Parent = waitChild
	// Keep the complete issue events under the member's recorded verifying ancestor.
	for i := range 2 {
		var event map[string]any
		if err := json.Unmarshal(events[i], &event); err != nil {
			t.Fatal(err)
		}
		event["payload"].(map[string]any)["parent"] = waitChild
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		events[i] = encoded
	}
	mirrorCloseReading(t, rig, reading)
	mirrorCloseReading(t, rig, intake.DispatchIssue{Key: waitChild, Parent: waitRoot, Status: "testing", Seq: reading.Seq})
	var logged testlog.Buffer
	rig.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
	var read []string
	rig.engine.cfg.ReadCloseSource = func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
		read = append(read, recorded.Key)
		return closeSourceOf(t, recorded, reading, events), nil
	}

	rig.read(member, answerOf(member, nil, passing("member-after", memberMerge)))

	if !slices.Equal(read, []string{member}) {
		t.Fatalf("the lingering checks close read sources %v, want only %s's", read, member)
	}
	closed := rig.issue(member)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq != reading.Seq ||
		closed.ClosedOnChecksAt == nil || closeReadingOpen(t, rig, member) {
		t.Fatalf("the lingering checks close did not consume its prepared source: %+v", closed)
	}
	ancestor := rig.issue(waitChild)
	if ancestor.Phase != before.Phase || ancestor.Status != before.Status || ancestor.Generation != before.Generation ||
		ancestor.DispatchStatus != before.DispatchStatus || ancestor.LastDispatchSeq != before.LastDispatchSeq ||
		ancestor.ClosedOnChecksAt != nil {
		t.Fatalf("a lingering checks close changed its ancestor despite having no leave: before %+v, after %+v", before, ancestor)
	}
	if line := logged.String(); strings.Contains(line, unpreparedCloseLine) {
		t.Fatalf("the lingering checks close lost prepared consumption coverage: %s", line)
	}
}
