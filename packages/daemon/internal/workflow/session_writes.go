package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// sessionStatusWrite takes a lifecycle status change written by a session whose write the workflow
// does not act on. A session holding a claim on an issue of the written issue's Dispatch chain —
// the issue and every issue above it up to its top, whichever of them holds its own gate — or on
// an issue of its gate root's tree (judgeSessionWrite, on the reading readWriteChains makes:
// record.Chains.Chain, record.Chains.GateTree, Store.SessionClaimsOf) is an agent of its tree,
// never a human move, since a phase ends only by its completion (the `legion` tool's
// `handoff_complete`) and a tree only by the architect's sign-off (R26 of dispatch://INFRA-3320).
// Any other session on a gate root that runs (record.TreeRuns) — one holding its admission slot,
// or one waiting on a person, whose tree stays live and which keeps its slot — another tree's
// agent, or one outside Legion that took the issue for its own, has no part in the tree it would
// end or park, so the tree's architect is told who wrote what. Either way the workflow does not
// react: the observation is recorded with the status kept (keepStatus), and the daemon re-asserts
// its own status through the outbox. A person's move and the daemon's own write carry no session
// (intake.DispatchIssue.ActorSession): they are the workflow's to act on. So is any write on an
// issue on whose Dispatch chain no issue carries the legion label (legionOnChain): its status is
// anyone's to write (R26 of dispatch://INFRA-3320). The same reading and the same rule judge a
// session's todo on a child the daemon does not record (sessionTodoOnChild).
//
// One write of a session is not set back: the done, backlog, icebox or triage of the architect of
// an issue above the written issue on its Dispatch chain (architectAbovesMove), whether or not the
// written issue is in Legion's work. The architect decides that the work of a child is done,
// folded into another issue or no longer needed, and the child's status in Dispatch is the one
// field that records that decision (dispatch://INFRA-3178), which Dispatch itself lets that
// architect write once R26's refusal is on. For that write the function answers that it did not
// handle it, so dispatchIssue takes the move as it takes a person's: it drops the status writes it
// queued for the child, and the child leaves Legion's work (leave), or stays out of it at the new
// status. Every other write of an agent of the tree is set back. That is a status that moves the
// workflow or todo, any status of a phase worker, a child's own architect's status on its own
// issue, a sibling's architect's, the status of an architect whose claim is suspended or failed,
// and any status on a root by its own architect.
//
// A write on an issue whose Dispatch chain is unknown (R16 of dispatch://INFRA-3320) is neither
// taken nor set back at its event, since who stands above the issue is not known: it is held
// (holdSessionWrite), and so is every later session write while any is held, and the first pass
// that knows the chain judges them in Dispatch's order (JudgeHeldStatusWrites, decision 24 of
// dispatch://INFRA-4730).
func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" {
		return false, nil
	}
	chains, err := e.readWriteChains(ctx, tx, issue.Project, issue.Key)
	if err != nil {
		return false, err
	}
	// Who stands above the issue, and so whether the legion label stands on its chain, is known
	// only once the chain is: a write on an unknown chain is held before either is read.
	write := record.HeldSessionWrite{Session: fact.ActorSession, Status: fact.Status, Seq: fact.Seq, At: fact.At}
	if !chains.Chain(issue.Key).Known() || len(issue.HeldSessionWrites) > 0 {
		return true, e.holdSessionWrite(ctx, tx, chains.Chains, issue, fact, write)
	}
	verdict, agent, err := e.judgeSessionWrite(ctx, tx, chains, issue, write)
	if err != nil || verdict == writeTaken {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a session wrote a lifecycle status; the daemon re-asserts its own", "issue", issue.Key,
		"session", fact.ActorSession, "claims_tree", agent, "wrote", fact.Status, "status", issue.Status)
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
		return false, err
	}
	// The owning architect's done on a child whose work merged is set back like any other
	// session's write, and the child's close is judged, since its checks decide it (D16, door 7).
	// The chains the write was judged on hold the child's chain still: the writes since are the
	// child's own record and its status row, and no link of its chain or record above it.
	if agent && write.Status == record.DoneStatus {
		byChecks, err := e.closesByChecks(ctx, tx, chains.Chains, issue)
		if err != nil {
			return false, err
		}
		if byChecks {
			return true, e.architectsDoneSetBack(ctx, tx, chains.Chains, issue.Key, fact.ActorSession)
		}
	}
	return true, e.tellSetBack(ctx, tx, issue, write, agent)
}

// sessionVerdict is what the repair makes of one session's status write (judgeSessionWrite).
type sessionVerdict int

const (
	// writeTaken is a write the workflow takes as it takes a person's move: the move of the
	// architect of an issue above, or an outside session's write where no tree runs.
	writeTaken sessionVerdict = iota
	// writeSetBack is a write the daemon sets back to its own status.
	writeSetBack
)

// writeChains is the reading of the Dispatch chains a session's status write is judged on
// (judgeSessionWrite), and only readWriteChains makes one, so a write on an issue the daemon
// records (sessionStatusWrite, judgeHeld) and a todo on a child it does not record
// (recordChildUnderParentAtWork, sessionTodoOnChild) are judged on one reading and cannot take the
// same session differently (the architect's rulings,
// dispatch://INFRA-4730/comment/ada915ba-c94a-4876-8d6e-6cc1a1423f32 and
// dispatch://INFRA-4730/comment/317d3111-94a2-4777-81e9-ea15937a8c78). Its caller asks what else
// it decides of the written issue on the same reading.
type writeChains struct{ *record.Chains }

// readWriteChains reads the chains a session's status write of key is judged on: the whole
// project's reading with key named (record.ReadChains), in its three queries whatever the number
// of issues and links (k47, R16 of dispatch://INFRA-3320). judgeSessionWrite counts as agents the
// claims on key, on the issues above it on its chain, and on every issue of its gate root's tree
// (record.Chains.GateTree), which is each issue in Legion's work whose gate root that is, key's
// siblings and their children among them. Only a walk from those issues reaches them: a read of
// key's own chain (record.ReadChainsOf) holds that chain and key's own children alone, so it
// would take a sibling's session for a person.
func (e *Engine) readWriteChains(ctx context.Context, tx pgx.Tx, project, key string) (writeChains, error) {
	chains, err := record.ReadChains(ctx, tx, e.store, project, []string{key})
	return writeChains{chains}, err
}

// judgeSessionWrite is the repair's rule for write, a session's status write of issue, over
// chains, the reading readWriteChains made of issue's chain and its gate root's tree
// (sessionStatusWrite says the rule), and whether the session is an agent of the issue's tree,
// which hears of its own set-back from no one. Its first clause is the label's: a write on an
// issue on whose Dispatch chain no issue carries the legion label (legionOnChain) is taken, and
// logged. It writes nothing.
func (e *Engine) judgeSessionWrite(ctx context.Context, tx pgx.Tx, chains writeChains, issue record.Issue, write record.HeldSessionWrite) (sessionVerdict, bool, error) {
	if !legionOnChain(chains.Chains, issue.Key) {
		e.logOnCommit(ctx, "workflow: a session wrote the status of an issue on whose chain no issue carries the legion label; the daemon re-asserts nothing",
			"issue", issue.Key, "session", write.Session, "wrote", write.Status)
		return writeTaken, false, nil
	}
	if stands, err := e.architectAbovesMove(ctx, tx, chains.Chains, issue, write); err != nil || stands {
		return writeTaken, false, err
	}
	gateRoot := chains.GateRoot(issue.Key)
	// The claims of the issue itself and of every issue above it on its chain count, up to its top
	// and whichever gate holder stands between (R26), and so do those of its gate root's tree: one
	// gate tree alone takes a session of an issue above a gate holder for a person.
	links := chains.Chain(issue.Key).Links
	var tree []string
	if gateRoot != "" {
		tree = chains.GateTree(gateRoot)
	}
	claimed := slices.Concat([]string{issue.Key}, links, tree)
	agent, err := e.store.SessionClaimsOf(ctx, tx, claimed, write.Session)
	if err != nil {
		return writeTaken, false, err
	}
	if !agent {
		// Whether the write lands on the root of a tree that is running now, by the one rule every
		// reader of that question asks (record.TreeRuns, R4 of dispatch://INFRA-3320): it is in
		// Legion's work, its own gate root on chains, and not itself waiting in the line for a
		// slot it does not hold, its first or the one its returned work needs. A root waiting for
		// its slot runs nothing: where no tree runs, an outside session's write is a person's move,
		// which is the whole of the question.
		waiting := gateRoot == issue.Key && issue.AwaitingPerson()
		if runs, err := e.gateRootRuns(ctx, tx, chains.Chains, issue, gateRoot); err != nil || !runs && !waiting {
			return writeTaken, false, err
		}
	}
	return writeSetBack, agent, nil
}

// gateRootRuns says whether issue, whose gate root on chains is gateRoot, is a gate root whose tree
// runs now (record.TreeRuns): in Legion's work, its own gate root, and holding the slot its
// standing needs. It reads issue's design gate and the slot rows, and asks chains whether a todo
// on it is a handover (record.HandedToLegion).
func (e *Engine) gateRootRuns(ctx context.Context, tx pgx.Tx, chains *record.Chains, issue record.Issue, gateRoot string) (bool, error) {
	if !record.InLegionsWork(issue) || gateRoot != issue.Key {
		return false, nil
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	holds := slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key })
	return record.TreeRuns(chains, issue, record.TreeGate{Steps: e.cfg.Steps, Rows: gates}, holds), nil
}

// tellSetBack tells the architect of issue's tree that the daemon set back write, unless the
// writer is an agent of that tree.
func (e *Engine) tellSetBack(ctx context.Context, tx pgx.Tx, issue record.Issue, write record.HeldSessionWrite, agent bool) error {
	if agent {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "status-reasserted", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s to %s, and the daemon set it back to %s", write.Session, issue.Key, write.Status, issue.Status)})
}

// architectAbovesMove says whether write, a session's status write, is the move of issue out of
// the workflow by the architect of an issue above it, which sessionStatusWrite does not set back.
// Two conditions make it one, read from chains, the Dispatch chain the write is judged on, and from
// the claims the daemon publishes, and none from the tree an issue's record stores (R15 and R18 of
// dispatch://INFRA-3320; decision 24 of dispatch://INFRA-4730):
//   - The status is done, backlog, icebox or triage (record.OutOfWorkflow).
//   - The session held a claim the daemon published to Dispatch as a role holder (one whose state
//     and suspension source hold its role, supervise.HoldsRole, its session held) when Dispatch
//     recorded the write (write.At), as the architect of an issue on issue's chain above it, the
//     parent and the grandparent alike, whether those issues or issue itself are in Legion's work
//     or not. It is the rule Dispatch applies to the same write once R26's refusal is on, over the
//     holders the daemon had published then, so a write made before a failure or a suspension
//     ended the claim's role stands though the consumer applies it after, and the idle release's
//     suspension, a pause's stop and the launch that resumes their session end no role
//     (record.RoleHolderAt.PublishedAt, which names the rule's limits). A claim no crossing has
//     stamped since this release began is judged against the project's conversion
//     (record.TreeConversion.ConvertedAt), before which the release before published it. A write
//     that carries no time is judged by the claims as they stand.
//
// The issue's own architect is no issue above it, and a claim failed, or suspended by any source
// but the idle release or a pause's stop, when the write was made held no published role, so those
// writes are set back with every other. A done of an issue whose current generation's work merged
// does not stand either: a merged issue closes by its checks or a person (closesByChecks), so the
// architect's done is set back, and it is told why (sessionStatusWrite). A move that stands writes
// its own log line, which names the architect's issue, and so does a judgment within a second of a
// crossing of the claim, where the skew between Dispatch's clock and the database's can place the
// write on the wrong side of it.
func (e *Engine) architectAbovesMove(ctx context.Context, tx pgx.Tx, chains *record.Chains, issue record.Issue, write record.HeldSessionWrite) (bool, error) {
	if !record.OutOfWorkflow(write.Status) {
		return false, nil
	}
	if write.Status == record.DoneStatus {
		byChecks, err := e.closesByChecks(ctx, tx, chains, issue)
		if err != nil || byChecks {
			return false, err
		}
	}
	// The conversion's time decides a claim whose crossings are both unstamped
	// (record.RoleHolderAt.PublishedAt), read once for the write that needs it.
	var conversion *record.TreeConversion
	for _, above := range chains.Chain(issue.Key).Links {
		holders, err := e.store.RoleHoldersAt(ctx, tx, above)
		if err != nil {
			return false, err
		}
		for _, holder := range holders {
			if holder.Role != claim.RoleArchitect || holder.Session != write.Session {
				continue
			}
			published := supervise.HoldsRole(holder.State, holder.SuspendedBy)
			if write.At.IsZero() {
				e.logOnCommit(ctx, "workflow: a session's status write carries no Dispatch time; its claim is judged as it stands", "issue", issue.Key,
					"session", write.Session, "architect", above, "state", holder.State, "published", published)
			} else {
				if conversion == nil {
					read, err := record.ReadTreeConversion(ctx, tx, e.cfg.Project)
					if err != nil {
						return false, err
					}
					conversion = &read
				}
				published = holder.PublishedAt(write.At, conversion.ConvertedAt)
				if crossing, near := holder.NearCrossing(write.At, time.Second); near {
					e.logOnCommit(ctx, "workflow: a session's status write is judged within a second of a crossing of its claim's published states", "issue", issue.Key,
						"session", write.Session, "architect", above, "written_at", write.At, "crossing", crossing, "published", published)
				}
			}
			if !published {
				continue
			}
			e.logOnCommit(ctx, "workflow: the status of the architect of an issue above stands", "issue", issue.Key,
				"session", write.Session, "architect", above, "status", write.Status)
			return true, nil
		}
	}
	return false, nil
}

// recordChildUnderParentAtWork records an issue the daemon does not record yet that Dispatch shows
// todo under a parent in Legion's work, whatever its label (R19 of dispatch://INFRA-3320): written
// todo by the release_children of an architect above it or by a person, it starts as a child of
// a live tree does, waiting at admitted for the gate of each issue above it in Legion's work that
// holds its own gate and for each gate step it holds itself (record.Waiting). It runs first in
// intake.ApplyFact, before admission, which records an unrecorded issue only where its chain makes
// it a root (admit's putNewRoot).
//
// The chains are the copy's, which hold this event's own reading of the issue (the mirror, which
// runs before this handler), and every decision here asks one reading of them. A todo a session
// wrote is judged, and decided, on the reading a session's write of the issue is judged on
// (readWriteChains: the whole project's, with the issue named), as a session's write of a recorded
// issue is. Every other todo, one a person or the daemon wrote and one whose writer nothing proved,
// judges no session, so it is decided on the child's own chain with its parent named
// (record.ReadChainsOf), which answers what is asked of it here as the whole project's reading
// does wherever the child's chain is known — that chain, the gate root on it and the records of
// its links and of the parent the fact names — and costs that chain's length rather than the
// project's; the two are never both read. An issue on an unknown chain is recorded by nothing
// (R16): admission notes its key for the daemon to read Dispatch again. An issue whose parent is
// not in Legion's work is recorded by nothing here either: with an issue above that parent in
// Legion's work it is held `ancestry` (record.HeldReasonOf), and with none it is a root,
// admission's to take on a person's handover.
//
// A todo that a session of the child's tree wrote, a claim on its chain or in its gate root's tree,
// is neither R19's release nor a person's, so it starts nothing (sessionTodoOnChild). Nor does one
// whose writer nothing proved (intake.DispatchIssue.StatusWriter): where the preparation read no
// log or the log names no writer, no write is known to undo, so it queues nothing and logs one
// line.
func (e *Engine) recordChildUnderParentAtWork(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	if !fact.ChildTodo() {
		return intake.Result{}, nil
	}
	written, proved := fact.StatusWriter()
	bySession := proved && written.Session != ""
	var judged writeChains
	var chains *record.Chains
	var err error
	if bySession {
		judged, err = e.readWriteChains(ctx, tx, e.cfg.Project, fact.Key)
		chains = judged.Chains
	} else {
		chains, err = record.ReadChainsOf(ctx, tx, e.store, e.cfg.Project, []string{fact.Key, fact.Parent})
	}
	if err != nil {
		return intake.Result{}, err
	}
	if !chains.Chain(fact.Key).Known() {
		return intake.Result{}, nil
	}
	parent, recorded := chains.Record(fact.Parent)
	if !recorded || !record.InLegionsWork(parent) {
		return intake.Result{}, nil
	}
	root, recorded := chains.Record(chains.GateRoot(fact.Key))
	if !recorded {
		return intake.Result{}, nil
	}
	if !proved {
		e.logOnCommit(ctx, "workflow: Dispatch's event log proves no writer of the todo on a child the daemon does not record; it starts nothing",
			"issue", fact.Key, "parent", fact.Parent, "seq", fact.Seq)
		return intake.Result{}, nil
	}
	if bySession {
		if setBack, err := e.sessionTodoOnChild(ctx, tx, judged, fact, written); err != nil || setBack {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.recordChild(ctx, tx, chains, root, fact)
}

// sessionTodoOnChild judges the todo fact shows on an issue the daemon does not record under a
// parent in Legion's work, which written, a session, wrote, on chains, the reading
// recordChildUnderParentAtWork made of the child's known chain and its gate root's tree
// (readWriteChains), and says whether it starts nothing. written is the todo's writer, the actual
// status transition that left the child todo (intake.DispatchIssue.StatusWriter), and never the
// actor of the fact's own event where the preparation read that transition: a comment, a rename or
// a re-read after an agent's todo leaves the agent its writer, and a later move of anyone's
// replaces it.
//
// A session's todo is judged as sessionStatusWrite judges a session's status write on a recorded
// issue (judgeSessionWrite), on the same reading. The todo of a session that holds a claim on an
// issue of the child's chain or of its gate root's tree, a sibling's under the same gate root as
// well as the parent's and the root's, is an agent's, which starts nothing, since only
// the release_children and rerun_child of an architect above it, which the daemon writes, and a
// person start such a child (R19 of dispatch://INFRA-3320; the architect's rulings,
// dispatch://INFRA-4730/comment/ada915ba-c94a-4876-8d6e-6cc1a1423f32 and
// dispatch://INFRA-4730/comment/317d3111-94a2-4777-81e9-ea15937a8c78). Until the release that
// removes the repair (dispatch://INFRA-4733) the daemon sets that write back to the status Dispatch
// showed before it (intake.StatusTransition.StatusBefore), fenced at the transition's own
// sequence, so the set-back still writes over a later edit and stands aside for a later move (the
// daemon's setBackOwed), and records nothing for the child. A later reading of the same todo, the
// next event's view, the chain re-read or a listing, queues no second set-back while one of that
// transition waits in the outbox, and logs nothing again (setBackQueued). Where Dispatch's log holds
// no status before the write, the issue having been created at todo, there is nothing to set it
// back to: no row is queued, and the child stays todo in Dispatch and out of Legion's work. Either
// way it logs one line. Any other session's todo is taken as a person's, as it is on a recorded
// issue under no running root. A sibling's across a gate holder is one: its claim is on neither
// the child's chain nor the gate holder's tree, and judgeSessionWrite takes that session for a
// person on a recorded issue too (ruling 2 of
// dispatch://INFRA-4730/comment/317d3111-94a2-4777-81e9-ea15937a8c78).
func (e *Engine) sessionTodoOnChild(ctx context.Context, tx pgx.Tx, chains writeChains, fact intake.DispatchIssue, written intake.StatusTransition) (bool, error) {
	write := record.HeldSessionWrite{Session: written.Session, Status: fact.Status, Seq: written.Seq, At: written.At}
	verdict, _, err := e.judgeSessionWrite(ctx, tx, chains, record.Issue{Key: fact.Key, Project: e.cfg.Project}, write)
	if err != nil || verdict == writeTaken {
		return false, err
	}
	if written.StatusBefore == "" {
		e.logOnCommit(ctx, "workflow: a session of the tree wrote todo on a child the daemon does not record; it starts nothing, and Dispatch shows no status before it to set it back to",
			"issue", fact.Key, "parent", fact.Parent, "session", written.Session, "seq", written.Seq)
		return true, nil
	}
	setBack := record.ReassertStatusWrite(written.StatusBefore, fact.Status, written.Seq)
	if queued, err := e.setBackQueued(ctx, tx, fact.Key, setBack); err != nil || queued {
		return true, err
	}
	e.logOnCommit(ctx, "workflow: a session of the tree wrote todo on a child the daemon does not record; it starts nothing, and the daemon sets it back",
		"issue", fact.Key, "parent", fact.Parent, "session", written.Session, "seq", written.Seq, "status", written.StatusBefore)
	return true, e.enqueue(ctx, tx, fact.Key, setBack)
}

// setBackQueued says whether the outbox still holds setBack for key: a status row of its kind that
// undoes the same write (record.StatusWrite.ObservedSeq) to the same status. A row that does not
// decode is the outbox's to refuse, and no set-back of this write.
func (e *Engine) setBackQueued(ctx context.Context, tx pgx.Tx, key string, setBack record.StatusWrite) (bool, error) {
	rows, err := e.store.PendingStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Issue != key {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		if queued, ok := payload.(record.StatusWrite); ok && queued.Kind == setBack.Kind && queued.ObservedSeq == setBack.ObservedSeq && queued.Status == setBack.Status {
			return true, nil
		}
	}
	return false, nil
}

// judgeHeld judges issue's held session writes in Dispatch's order by the repair's rule
// (judgeSessionWrite), each as if it came now, on the chain as it stands, and clears them. A write
// taken moves the record as a person's move of that status does (applyStatus): it leaves the
// workflow, or comes back to it, over every status write the daemon queued. A write set back
// leaves the record at the status the writes before it left it, and an outside session's set-back
// is told as at its event (tellSetBack). An agent's done on a child whose work merged is set back
// as at its event too (sessionStatusWrite): its writer is told and the child's close is judged
// (architectsDoneSetBack), after the one status write the list queues, as the event's set-back
// queues its own status write first, so the close the judgement may queue comes after it. A write
// taken later supersedes that set-back, as it does every status write the daemon queued. A write
// of the status the record already holds moves nothing, as its event would not. On a chain no
// issue of which carries the legion label every write is anyone's to make, so judgeSessionWrite
// takes each.
//
// Dispatch shows the last write, or the daemon's own echo after it, which the record holds
// (DispatchStatus), so the daemon queues at most one write for the whole list: the record's final
// status, where it differs from what Dispatch shows, at the last held write's sequence, which
// Dispatch refuses where the issue has moved since, so the row reads the issue again
// (record.ReassertStatusWrite). So an architect above's done followed by the write of a session the
// repair sets back ends at done.
func (e *Engine) judgeHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	writes, shown := issue.HeldSessionWrites, issue.DispatchStatus
	current := issue
	current.HeldSessionWrites = nil
	if err := e.store.PutIssue(ctx, tx, current); err != nil {
		return err
	}
	// The reading a write is judged on (readWriteChains) is made once and again only after a write
	// is taken, which moves records (applyStatus); a set-back writes none, so the next write reads
	// what it read.
	var chains writeChains
	// doneSetBack is the session of each agent's done on a merged child set back since the last
	// write taken, whose set-back is told and judged once the list's status write is queued, on the
	// reading it was judged on: the writes since are the issue's own record and its status row.
	var doneSetBack []string
	for _, write := range writes {
		if write.Status == current.Status {
			continue
		}
		if chains.Chains == nil {
			read, err := e.readWriteChains(ctx, tx, current.Project, current.Key)
			if err != nil {
				return err
			}
			chains = read
		}
		verdict, agent, err := e.judgeSessionWrite(ctx, tx, chains, current, write)
		if err != nil {
			return err
		}
		if verdict == writeSetBack {
			e.logOnCommit(ctx, "workflow: a held session write is set back", "issue", current.Key,
				"session", write.Session, "claims_tree", agent, "wrote", write.Status, "status", current.Status)
			if agent && write.Status == record.DoneStatus {
				byChecks, err := e.closesByChecks(ctx, tx, chains.Chains, current)
				if err != nil {
					return err
				}
				if byChecks {
					doneSetBack = append(doneSetBack, write.Session)
					continue
				}
			}
			if err := e.tellSetBack(ctx, tx, current, write, agent); err != nil {
				return err
			}
			continue
		}
		e.logOnCommit(ctx, "workflow: a held session write is taken", "issue", current.Key,
			"session", write.Session, "wrote", write.Status)
		if err := e.applyStatus(ctx, tx, current, heldWriteFact(current, write)); err != nil {
			return err
		}
		moved, err := e.store.Issue(ctx, tx, current.Key)
		if err != nil {
			return err
		}
		current, chains, doneSetBack = *moved, writeChains{}, nil
	}
	// A move in work reads the held write as Dispatch's latest status (observedIssue); the record
	// keeps what Dispatch shows now.
	if current.DispatchStatus != shown {
		current.DispatchStatus = shown
		if err := e.store.PutIssue(ctx, tx, current); err != nil {
			return err
		}
	}
	if current.Status != shown {
		if err := e.enqueue(ctx, tx, current.Key, record.ReassertStatusWrite(current.Status, shown, writes[len(writes)-1].Seq)); err != nil {
			return err
		}
	}
	for _, session := range doneSetBack {
		if err := e.architectsDoneSetBack(ctx, tx, chains.Chains, current.Key, session); err != nil {
			return err
		}
	}
	return nil
}

// legionOnChain says whether an issue on key's Dispatch chain as chains hold it carries the
// legion label: key itself or one of its links, as the daemon's copy of Dispatch's issues holds
// their labels. The status of an issue on whose chain none does is anyone's to write (R26 of
// dispatch://INFRA-3320), so the daemon neither repairs it (correctStatuses) nor re-asserts its
// own over a session's write of it (judgeSessionWrite).
func legionOnChain(chains *record.Chains, key string) bool {
	if dispatch.CarriesLegionLabel(chains.Labels(key)) {
		return true
	}
	for _, link := range chains.Chain(key).Links {
		if dispatch.CarriesLegionLabel(chains.Labels(link)) {
			return true
		}
	}
	return false
}
