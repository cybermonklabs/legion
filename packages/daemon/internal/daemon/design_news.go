package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Bound Dispatch reads so a failed comparison can be reported to the owner.
const designChangesAttempts = 3

// A comparison is between immutable approved versions. A failed history read is not
// evidence of a first approval; it stays separate so a later reconcile can retry it.
func (r *outbox) designChanges(ctx context.Context, row record.OutboxRow) error {
	if r.dispatch == nil {
		return errors.New("design_changes executor has no Dispatch client")
	}
	var root *record.Issue
	var owed record.TreeNews
	criteria := map[string]string{}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if root, err = r.records.Issue(ctx, tx, row.Issue); err != nil || root == nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, root.Tree)
		if err != nil {
			return err
		}
		clear(criteria)
		for _, source := range facts.Approvals {
			if source.Step == record.DesignStepCriteria {
				criteria[source.Artifact] = source.Issue
			}
		}
		owed = record.OwedNews(facts)
		return nil
	}); err != nil {
		return fmt.Errorf("read what the tree of %s owes of its approved design: %w", row.Issue, err)
	}
	if root == nil {
		r.log.Info("outbox design_changes of a tree the record does not hold; finished without acting", "row", row.ID, "issue", row.Issue)
		return nil
	}
	items := record.OwedNewsItems(owed, root.Tree)
	if len(owed.Members) == 0 && !owed.ArchitectOwed() {
		return nil
	}
	baselines, historyErr := r.resolveBaselines(ctx, row, items)
	// A tree that names no pair, such as one owed an opening alone, has no change set to read.
	var recorded map[record.VersionPair]record.DesignChanges
	if len(baselines.pairs) > 0 {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			recorded, err = r.records.DesignChangesOf(ctx, tx, baselines.pairs)
			return err
		}); err != nil {
			return fmt.Errorf("read the recorded change sets of the tree of %s: %w", root.Tree, err)
		}
	}
	read, readErr := r.readChangeSets(ctx, row, baselines.pairs, recorded, criteria)
	if len(read) > 0 || len(baselines.fills) > 0 || len(baselines.unread) > 0 {
		at := r.now().UTC()
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, changes := range read {
				if err := r.records.PutDesignChanges(ctx, tx, changes); err != nil {
					return err
				}
			}
			for key, versions := range baselines.fills {
				if err := r.records.FillTold(ctx, tx, key.Issue, key.Audience, key.Agent, versions, at); err != nil {
					return err
				}
			}
			for _, question := range baselines.answered {
				if err := r.records.ClearDesignHistoryUnread(ctx, tx, question); err != nil {
					return err
				}
			}
			for _, unread := range baselines.unread {
				if err := r.records.PutDesignHistoryUnread(ctx, tx, unread); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("record what the reconcile of the tree of %s read from Dispatch: %w", root.Tree, err)
		}
	}
	if err := errors.Join(historyErr, readErr); err != nil {
		return err
	}
	return r.settleNews(ctx, row, root.Tree)
}

// resolvedBaselines is what the second step's first half resolved (resolveBaselines): the version
// each told row is filled with, by row and step (fills); each question of the review history that
// answered (answered), whose unread row, where the record holds one, goes in the same write; each
// question the reconcile gave up on, to be recorded unread (unread); and every pair of versions the
// items name once their versions are known (pairs), each once.
type resolvedBaselines struct {
	fills    map[record.ToldKey]map[record.DesignStep]int
	answered []record.DesignHistoryQuestion
	unread   []record.DesignHistoryUnread
	pairs    []record.VersionPair
}

// resolveBaselines is the second step's first half (designChanges): for each item whose told row
// knows no version of its step, it asks Dispatch's review history which version a person approved
// before its To, once for each document and version, and at every reconcile, whatever an earlier
// one recorded of that question; and it names every pair of versions the items name once those
// are known. A read that answered fills the step, with 0 where no version was approved before. An
// item whose read failed names no pair and fills nothing. A failed read records its question
// unread, or is returned beside what was read, as giveUpReason answers, and a failure is never
// written as a version.
//
// Each approved review that is no person's which the read passed over
// is logged once, right after the read (intake.NotAPersonsApprovalLine), with read `design_news`,
// the question's document and the tree whose news it is (the row's issue, the tree's root), and no
// issue and no sequence: a question names only a document and a version, a review of Dispatch's
// list names neither an issue nor a sequence, and the told row's issue is the news's recipient, not
// the document's owner.
func (r *outbox) resolveBaselines(ctx context.Context, row record.OutboxRow, items []record.OwedNewsItem) (resolvedBaselines, error) {
	type answer struct {
		version int
		err     error
	}
	answers := map[record.DesignHistoryQuestion]answer{}
	resolved := resolvedBaselines{fills: map[record.ToldKey]map[record.DesignStep]int{}}
	at := r.now().UTC()
	var failed error
	for _, owed := range items {
		item := owed.Item
		pair, known := item.Pair()
		if !known {
			question := item.Question()
			got, asked := answers[question]
			if !asked {
				var passed []dispatch.Review
				got.version, passed, got.err = r.dispatch.ApprovedVersionBefore(ctx, question.ArtifactID, question.To)
				for _, review := range passed {
					r.log.Info(intake.NotAPersonsApprovalLine, append([]any{"read", "design_news", "artifact", question.ArtifactID, "tree", row.Issue},
						intake.ReviewAttrs(review)...)...)
				}
				answers[question] = got
				if got.err == nil {
					resolved.answered = append(resolved.answered, question)
				} else if reason, giveUp := r.giveUpReason(row, got.err, "the document's review history"); giveUp {
					resolved.unread = append(resolved.unread, record.DesignHistoryUnread{DesignHistoryQuestion: question, ReadAt: at,
						Reason: reason})
				} else {
					failed = errors.Join(failed, fmt.Errorf("read the version of %s approved before version %d: %w", question.ArtifactID, question.To, got.err))
				}
			}
			if got.err != nil {
				continue
			}
			if resolved.fills[owed.Told] == nil {
				resolved.fills[owed.Told] = map[record.DesignStep]int{}
			}
			resolved.fills[owed.Told][item.Step] = got.version
			pair = record.VersionPair{ArtifactID: item.ArtifactID, From: got.version, To: item.To}
		}
		if !slices.Contains(resolved.pairs, pair) {
			resolved.pairs = append(resolved.pairs, pair)
		}
	}
	return resolved, failed
}

// readChangeSets is the second step's second half (designChanges): the change set of each of
// pairs that recorded does not hold, as it is to be recorded. A pair from version 0, which only a
// told row or a review history that answered names, is recorded read with nothing listed, and
// Dispatch is not asked. A failed read records the pair unavailable, or is returned beside every
// set that was read, as giveUpReason answers.
func (r *outbox) readChangeSets(ctx context.Context, row record.OutboxRow, pairs []record.VersionPair,
	recorded map[record.VersionPair]record.DesignChanges, criteria map[string]string) ([]record.DesignChanges, error) {
	at := r.now().UTC()
	var read []record.DesignChanges
	var failed error
	for _, pair := range pairs {
		if _, known := recorded[pair]; known {
			continue
		}
		if pair.From == 0 {
			read = append(read, record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead, ReadAt: at})
			continue
		}
		answer, err := r.dispatch.ArtifactChanges(ctx, pair.ArtifactID, pair.From, pair.To)
		var changes record.DesignChanges
		if err == nil {
			changes = changesFromDispatch(pair, answer, at)
			if issue := criteria[pair.ArtifactID]; issue != "" {
				err = r.addOldAndNewCheckRequirementLinks(ctx, issue, &changes)
			}
		}
		if err == nil {
			read = append(read, changes)
		} else if reason, giveUp := r.giveUpReason(row, err, "it"); giveUp {
			read = append(read, record.DesignChanges{VersionPair: pair, State: record.DesignChangesUnavailable, Reason: reason, ReadAt: at})
		} else {
			failed = errors.Join(failed, fmt.Errorf("read what changed in %s from version %d to %d: %w", pair.ArtifactID, pair.From, pair.To, err))
		}
	}
	return read, failed
}

func (r *outbox) addOldAndNewCheckRequirementLinks(ctx context.Context, issue string, changes *record.DesignChanges) error {
	if !slices.ContainsFunc(changes.Blocks, func(block record.BlockChange) bool { return block.Type == record.CheckBlockType }) {
		return nil
	}
	for _, version := range [2]int{changes.From, changes.To} {
		doc, err := r.dispatch.PlanDocument(ctx, changes.ArtifactID, version)
		if err != nil {
			return fmt.Errorf("read requirement links of %s version %d: %w", changes.ArtifactID, version, err)
		}
		if doc.ArtifactID != changes.ArtifactID || doc.IssueKey != issue || doc.Version != version {
			return fmt.Errorf("the requirement links did not come from %s's document %s at version %d", issue, changes.ArtifactID, version)
		}
		for _, block := range doc.Blocks {
			if block.Type != record.CheckBlockType {
				continue
			}
			at := slices.IndexFunc(changes.Blocks, func(change record.BlockChange) bool {
				return change.Type == record.CheckBlockType && change.ID == block.ID
			})
			if at < 0 {
				continue
			}
			for word := range strings.FieldsSeq(block.Attributes["serves"]) {
				if ref, ok := stepplan.ParseRequirementRef(word); ok && !slices.Contains(changes.Blocks[at].Requirements, ref) {
					changes.Blocks[at].Requirements = append(changes.Blocks[at].Requirements, ref)
				}
			}
		}
	}
	return nil
}

// designReadErrorInFull is the message of the lines that carry, in parts, the whole error of a
// Dispatch read the reconcile gave up on (giveUpReason, storetext.LogWhole), where the reason the
// record keeps holds only its start.
const designReadErrorInFull = "outbox design_changes: the error of a Dispatch read given up on, in full; the recorded reason keeps its start"

// giveUpReason is the one rule for giving up on a Dispatch read of the design_changes row row
// that failed with err (resolveBaselines, readChangeSets): whether the reconcile gives up, and the
// reason it records, in which what names what was read. A document Dispatch no longer holds
// (dispatch.ErrDocumentNotFound) is given up on at once, with Dispatch's refusal as the reason,
// since a deleted document does not come back with a wait. Any other failure is given up on at the
// row's designChangesAttempts-th attempt, with the count and the last failure as the reason,
// since nothing else ends a read Dispatch keeps failing. A Dispatch build without the changes
// route (dispatch.ErrNoChangesRoute) is one such failure: while Dispatch rolls out, the next
// attempt can reach the build that has it. Before then giveUp is false, and the caller returns the
// failure for the row to retry on its backoff, whose settle logs it.
//
// Dispatch's error is a far side's text, so the reason holds it as the daemon keeps any far side's
// error text (storetext.FarSideError): valid UTF-8 with no NUL, no URL's credentials, and cut to
// its start. The record, the news and every task that carries the item then hold one text, which
// the store keeps as it is written. What the cut leaves out is in the log: the whole error is
// logged here, once for the read given up on (storetext.LogWhole).
func (r *outbox) giveUpReason(row record.OutboxRow, err error, what string) (reason string, giveUp bool) {
	switch {
	case errors.Is(err, dispatch.ErrDocumentNotFound):
		reason = storetext.FarSideError(err.Error())
	case row.Attempts+1 >= designChangesAttempts:
		reason = fmt.Sprintf("Dispatch failed %d reads of %s, the last with: %s", row.Attempts+1, what, storetext.FarSideError(err.Error()))
	default:
		return "", false
	}
	storetext.LogWhole(r.log, designReadErrorInFull, err.Error(), "row", row.ID, "kind", row.Kind, "issue", row.Issue)
	return reason, true
}

// changesFromDispatch is Dispatch's answer for pair as the record keeps it, read at at: whether the
// ask blocks were the whole change, whether nothing changed, and each changed unit and block,
// a run of the text outside every section with the place Dispatch named it at.
func changesFromDispatch(pair record.VersionPair, answer dispatch.ArtifactChanges, at time.Time) record.DesignChanges {
	changes := record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead, DecisionOnly: answer.DecisionOnly,
		Unchanged: answer.Unchanged, ReadAt: at}
	for _, section := range answer.Sections {
		changes.Sections = append(changes.Sections, record.SectionChange{Heading: section.Heading, Occurrence: section.Occurrence,
			Change: section.Change, Place: section.Place, AfterHeading: section.AfterHeading, AfterOccurrence: section.AfterOccurrence})
	}
	for _, block := range answer.Blocks {
		changes.Blocks = append(changes.Blocks, record.BlockChange{ID: block.ID, Type: block.Type, Change: block.Change})
	}
	return changes
}

// newsSettlement is what the reconcile does for one told row owed news (settlementOf).
type newsSettlement int

const (
	// settleLater leaves the news owed: an item the record cannot tell yet, its pair's change set
	// not recorded, or its earlier version neither resolved nor recorded unread with no reconcile of
	// its tree pending (readNewsRecorded). A later approval, a later told version since the first
	// step, or a reconcile queued since causes it, and the row that queued it, or the sweep,
	// settles it then.
	settleLater newsSettlement = iota
	// settleRaise raises the told versions directly and sends nothing: no pair changed anything of
	// the work, each changing ask blocks alone or nothing at all, which tells nobody anything,
	// and no opening is owed. Each pair is raised over as a credit counted from its From
	// (record.Store.RaiseTold), so a raise read off a version an unfinal delivery's credit gave the
	// row reaches nothing once that credit is given back, and the news before it stays owed.
	settleRaise
	// settleSend sends the news, by a news-only start.
	settleSend
)

// An unread history is news for the owner, but it is not evidence that a particular task changed.
func settlementOf(items []record.NewsItem, recorded newsRecorded, openingOwed bool) newsSettlement {
	workUnchanged := true
	for _, item := range items {
		change, told := recorded.change(item)
		if !told {
			return settleLater
		}
		workUnchanged = workUnchanged && change.HistoryUnread == nil && change.Changes.WorkUnchanged()
	}
	if workUnchanged && !openingOwed {
		return settleRaise
	}
	return settleSend
}

// newsAsks is what of the record a set of owed items is told from, each once: the pair of versions
// each item names, and the question of the review history each item whose told row knows no
// version of its step asks (record.NewsItem.Question), with each tree whose item asks it.
type newsAsks struct {
	pairs     []record.VersionPair
	questions map[record.DesignHistoryQuestion][]string
}

// add adds what each of items, items of tree, is told from.
func (a *newsAsks) add(tree string, items ...record.NewsItem) {
	for _, item := range items {
		if pair, known := item.Pair(); known {
			if !slices.Contains(a.pairs, pair) {
				a.pairs = append(a.pairs, pair)
			}
			continue
		}
		if a.questions == nil {
			a.questions = map[record.DesignHistoryQuestion][]string{}
		}
		if question := item.Question(); !slices.Contains(a.questions[question], tree) {
			a.questions[question] = append(a.questions[question], tree)
		}
	}
}

// newsRecorded is what the record holds that owed news is told from: the change set of each pair
// recorded (record.Store.DesignChangesOf), and each question of the review history recorded unread
// (record.Store.DesignHistoryUnreadOf) that still stands (readNewsRecorded).
type newsRecorded struct {
	changes map[record.VersionPair]record.DesignChanges
	unread  map[record.DesignHistoryQuestion]record.DesignHistoryUnread
}

// readNewsRecorded is what the record holds of asks, read in the caller's transaction, at the
// moment the clock now gives.
//
// A question's unread row stands only while no reconcile of a tree that asks it is pending
// (record.Store.DesignNewsPending: queued, backing off or retrying, under no live lease). A pending
// reconcile asks the history again, and what it reads replaces the row: a fill of the told row with
// the row cleared, or, on its last attempt, a fresh unread row. Telling the row before then would
// keep the failure it records, since the confirmation of a task that tells it credits the told
// version past the item: so until that reconcile has run, the item is not recorded, the reconcile
// leaves it owed, a merger waits for it, the summary names it by nothing, and a start attaches
// nothing of it. The rule is for what is built anew: an item a delivery already carries with its
// history unread is told by what it carries (carriedChange), so a re-send never loses it. The
// reconcile that runs holds a live lease on its own row, so the row it records on its last attempt
// stands for its own settle. Only a set that asks a question reads the clock and whether a
// reconcile is pending.
func readNewsRecorded(ctx context.Context, tx pgx.Tx, records record.Store, asks newsAsks, now func() time.Time) (newsRecorded, error) {
	changes, err := records.DesignChangesOf(ctx, tx, asks.pairs)
	if err != nil {
		return newsRecorded{}, err
	}
	var at time.Time
	var pending map[string]bool
	var standing []record.DesignHistoryQuestion
	for question, trees := range asks.questions {
		stands := true
		for _, tree := range trees {
			held, read := pending[tree]
			if !read {
				if at.IsZero() {
					at = now().UTC()
				}
				if held, err = records.DesignNewsPending(ctx, tx, tree, at); err != nil {
					return newsRecorded{}, err
				}
				if pending == nil {
					pending = map[string]bool{}
				}
				pending[tree] = held
			}
			stands = stands && !held
		}
		if stands {
			standing = append(standing, question)
		}
	}
	unread, err := records.DesignHistoryUnreadOf(ctx, tx, standing)
	if err != nil {
		return newsRecorded{}, err
	}
	return newsRecorded{changes: changes, unread: unread}, nil
}

// change is what news tells of item, and whether the record can tell it yet: the change set of
// its pair where its told row knows the version it took, and, where the row knows none, the review
// history that could not say which (workflow.NewsChange.HistoryUnread). An item whose change set
// is not recorded, or whose row knows no version and whose history has no unread row that stands
// (readNewsRecorded), cannot be told yet: the reconcile has not read it, or reads its history
// again.
func (n newsRecorded) change(item record.NewsItem) (workflow.NewsChange, bool) {
	if pair, known := item.Pair(); known {
		changes, recorded := n.changes[pair]
		return workflow.NewsChange{Step: record.NewsSourceStep(item.Step), Changes: changes}, recorded
	}
	unread, recorded := n.unread[item.Question()]
	if !recorded {
		return workflow.NewsChange{}, false
	}
	return workflow.NewsChange{Step: record.NewsSourceStep(item.Step), HistoryUnread: &unread}, true
}

// Prepare starts for the claims that still hold affected work. A queued or untaken task
// keeps its turn; the pending news stays with its recipient's record.
func (r *outbox) settleNews(ctx context.Context, row record.OutboxRow, tree string) error {
	now := r.now().UTC()
	if err := r.settleUnderFacts(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var queued []record.OwedHolder
		raised := 0
		root, err := r.records.Issue(ctx, tx, tree)
		if err != nil || root == nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, root.Tree)
		if err != nil {
			return err
		}
		owed := record.OwedNews(facts)
		var asks newsAsks
		for _, item := range record.OwedNewsItems(owed, root.Tree) {
			asks.add(root.Tree, item.Item)
		}
		recorded, err := readNewsRecorded(ctx, tx, r.records, asks, r.now)
		if err != nil {
			return err
		}
		// sendTo is each told row whose news goes by a news-only start, in the order the rows are
		// settled. A row raised or left for later queues no start, so its holder is never read.
		var sendTo []record.ToldKey
		for _, news := range owed.Members {
			opening := record.ToldRow(facts.Told, news.Issue, record.AudienceHolder, news.Agent).OpeningOwed
			send := opening
			var skipped []record.NewsItem
			for _, item := range news.Items {
				change, ready := recorded.change(item)
				if !ready || change.HistoryUnread != nil {
					continue
				}
				if facts.Approvals[item.Step].Affects(news.Requirements, change.Changes) {
					send = true
				} else {
					skipped = append(skipped, item)
				}
			}
			if len(skipped) > 0 {
				if err := r.records.RaiseTold(ctx, tx, news.Issue, record.AudienceHolder, news.Agent, skipped, now); err != nil {
					return err
				}
				raised++
			}
			if send {
				sendTo = append(sendTo, record.ToldKey{Issue: news.Issue, Audience: record.AudienceHolder, Agent: news.Agent})
			}
		}
		if owed.ArchitectOwed() {
			switch settlementOf(owed.Architect, recorded, record.ToldRow(facts.Told, root.Key, record.AudienceArchitect, "").OpeningOwed) {
			case settleRaise:
				if err := r.records.RaiseTold(ctx, tx, root.Key, record.AudienceArchitect, "", owed.Architect, now); err != nil {
					return err
				}
				raised++
			case settleSend:
				sendTo = append(sendTo, record.ToldKey{Issue: root.Key, Audience: record.AudienceArchitect})
			}
		}
		holders, err := record.ReadOwedHolders(ctx, tx, r.records, record.NewNewsClaims(*root, &facts), sendTo)
		if err != nil {
			return err
		}
		var starts []record.OwedHolder
		owners := map[claim.Token]record.OwedHolder{}
		for _, key := range sendTo {
			holder, held := holders[key]
			switch {
			case !held:
				r.log.Warn("outbox design_changes cannot name the claim that holds a told row owed news; it is told at its next start",
					"row", row.ID, "issue", key.Issue, "audience", key.Audience, "agent", key.Agent)
			case holder.Role == claim.RoleArchitect:
				owners[holder.Token] = holder
			case !slices.ContainsFunc(starts, func(start record.OwedHolder) bool { return start.Token == holder.Token }):
				starts = append(starts, holder)
			}
		}
		for _, owner := range slices.Sorted(maps.Keys(owners)) {
			starts = append(starts, owners[owner])
		}
		for _, start := range starts {
			if record.NewsStartQueued(start.Run) || record.HoldsUntakenTask(start.Run.Claim) || !record.RecordedClaimTakesNews(start.Run.Claim, start.Role, start.Entry) {
				continue
			}
			request := record.SuperviseRequest{Op: "start", Tree: start.Issue.Tree, Role: start.Role,
				Generation: start.Issue.GenerationOf("start", start.Role), News: true}
			if start.Role != claim.RoleArchitect {
				request.Phase, request.PlanTask = start.Phase, start.PlanTask
			}
			// The start names the holder's claim where it is not its role's own token, since a row
			// naming none reaches that token (record.SuperviseRequest.ClaimOf).
			named, err := record.SuperviseClaimNamed(r.project, start.Issue.Key, start.Role, start.Token)
			if err != nil {
				return err
			}
			request.Claim = named
			queue, err := workflow.StartRow(ctx, tx, r.records, start.Issue.Key, request, now)
			if err != nil {
				return err
			}
			if err := r.records.Enqueue(ctx, tx, queue); err != nil {
				return err
			}
			queued = append(queued, start)
		}
		pg.OnCommit(ctx, func() {
			for _, start := range queued {
				r.log.Info("outbox design_changes queued a news-only start", "row", row.ID, "tree", tree, "issue", start.Issue.Key,
					"role", start.Role)
			}
			if raised > 0 || len(queued) > 0 {
				r.log.Info("outbox design_changes settled the news its tree is owed", "row", row.ID, "tree", tree, "raised", raised, "starts", len(queued))
			}
		})
		return nil
	}); err != nil {
		return fmt.Errorf("settle the news the tree of %s is owed: %w", tree, err)
	}
	return nil
}

// startNews is what a start carries of news of the approved design (newsForStart): the task it
// delivers — the start's own text, a blank line, then the news, and the daemon's sentences of a
// review round last where the task ends with them (renderNews) — the news itself as the delivery
// carries it (record.DeliveryNews, encoded; nil where nothing is attached), whether the news says
// anything a task of its own is worth (newsAtSend.says), and whether the task is named with those
// sentences as the workflow names it (roundNamed, which the delivery carries as
// supervise.RequestDeliver.RoundNamed).
type startNews struct {
	task       string
	news       []byte
	says       bool
	roundNamed bool
}

// A phase start can carry recorded news, but it never waits for Dispatch to resolve it.
func (r *outbox) newsForStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, token claim.Token) (startNews, error) {
	carried := record.DeliveryNews{Task: payload.Task}
	sent := renderedNews{task: payload.Task}
	roundNamed := payload.RoundNamed
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, issue.Tree)
		if err != nil {
			return err
		}
		if carried.Items, carried.Openings, err = r.owedToClaim(ctx, tx, facts, issue, payload.Role, token); err != nil {
			return err
		}
		if carried.Empty() {
			return nil
		}
		if payload.News && workflow.NamesTheRound(payload.Role) && !roundNamed {
			if carried.Task, err = workflow.RoundTask(ctx, tx, r.records, issue.Key, &payload); err != nil {
				return err
			}
			roundNamed = true
		}
		sent, err = renderNews(ctx, tx, r.records, r.gatedSteps, token, carried, nil, roundNamed, r.now)
		return err
	}); err != nil {
		return startNews{}, fmt.Errorf("read the news the start of %s's %s carries: %w", issue.Key, payload.Role, err)
	}
	return startNews{task: sent.task, news: sent.news, says: sent.says, roundNamed: roundNamed}, nil
}

// owedToClaim is what facts owe the claim token, of role on issue, speaks for, as a delivery
// carries it: each told row owed news whose holder is that claim (record.NewsClaims.HolderOf, and
// RootArchitect for the tree root's architect row). For a phase worker that is the record of the
// agent of each of its member's running steps whose claim is token, each item and opening naming
// that record (record.ToldRow's Agent, record.DeliveryNewsItem.Agent, record.DeliveryOpening.Agent:
// the agent's own, or the issue's own where the agent has none), so the delivery's credit raises
// that record alone; for an architect, its own summary when issue is the tree
// root and its row is owed, and the holder form of each member in accepting it owns, naming the
// agent of that member's accepting step. Which architect owns such a member is the owner walk over
// the machine's live view (record.NewsClaims.WithLiveView, the outbox's holdsItsRole), as the
// outbox routes a notice of the member, so a start carries a member's news to no architect a
// decision in flight is stopping. Each told row it speaks for carries the opening too, where the
// row owes it and the standing gate is open. An architect is never handed a worker's news, and a
// worker never an architect's. Where the tree's root is not among its issues, nothing is carried,
// since every holder is named over the root's record (record.NewsClaims).
func (r *outbox) owedToClaim(ctx context.Context, tx pgx.Tx, facts record.NewsFacts, issue record.Issue, role claim.Role,
	token claim.Token) ([]record.DeliveryNewsItem, []record.DeliveryOpening, error) {
	owed := record.OwedNews(facts)
	var items []record.DeliveryNewsItem
	var openings []record.DeliveryOpening
	tell := func(key record.ToldKey, news []record.NewsItem) {
		told := record.ToldRow(facts.Told, key.Issue, key.Audience, key.Agent)
		for _, item := range news {
			items = append(items, record.DeliveryNewsItem{Issue: key.Issue, Audience: key.Audience, Agent: told.Agent, Step: item.Step,
				Artifact: item.ArtifactID, From: item.From, To: item.To})
		}
		if told.OpeningOwed {
			openings = append(openings, record.DeliveryOpening{Issue: key.Issue, Audience: key.Audience, Agent: told.Agent, Seq: told.Opening})
		}
	}
	rootAt := slices.IndexFunc(facts.Members, func(member record.Issue) bool { return claim.IsTreeRoot(member.Key, member.Tree) })
	if rootAt < 0 {
		return nil, nil, nil
	}
	root := facts.Members[rootAt]
	claims := record.NewNewsClaims(root, &facts).WithLiveView(r.holdsItsRole)
	if holder, held := claims.RootArchitect(); held && holder.Token == token && owed.ArchitectOwed() {
		tell(record.ToldKey{Issue: root.Key, Audience: record.AudienceArchitect}, owed.Architect)
	}
	for _, news := range owed.Members {
		// A worker's claim holds steps of its own issue alone, so no other member's holder is read
		// for it.
		if role != claim.RoleArchitect && news.Issue != issue.Key {
			continue
		}
		member, err := claims.Member(ctx, tx, r.records, news.Issue)
		if err != nil {
			return nil, nil, err
		}
		holder, held, err := claims.HolderOf(ctx, tx, r.records, member, news.Agent)
		if err != nil {
			return nil, nil, err
		}
		if held && holder.Token == token {
			tell(record.ToldKey{Issue: news.Issue, Audience: record.AudienceHolder, Agent: news.Agent}, news.Items)
		}
	}
	return items, openings, nil
}

// The sweep recovers owed news independently of intake, including credit a delivery gave back.
//
// While the project is paused it queues nothing, as the entry sweep's gate answers no then
// (admit's OwesEntryWork, decision 11 of dispatch://INFRA-3759). The pause holds every start a
// reconcile queues (record's pauseHolds), so a tree owed news stays owed until the resume, and
// the backstop would queue a reconcile of each such tree at every tick of the pause, each of
// which asks Dispatch again what an earlier one could not read, to send nothing. A reconcile a
// fact queues still runs while the project is paused: it records what changed, and its news-only
// starts wait with the other held rows. The first tick after the resume asks again. The pause is
// read in the same read transaction (store.OpenOrLastPauseTx), the table and the key the
// outbox's own hold reads (record's outboxPauseFree), as admit's readStallFloor reads it.
func (w *workflowRuntime) queueOwedDesignNews(ctx context.Context) error {
	var owed []string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		pause, found, err := store.OpenOrLastPauseTx(ctx, tx, w.dispatchProject)
		if err != nil || (found && !pause.Ended()) {
			return err
		}
		roots, err := record.ApprovedNewsTrees(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		for _, root := range roots {
			facts, err := record.TreeNewsFacts(ctx, w.records, tx, w.gatedSteps, root)
			if err != nil {
				return err
			}
			if news := record.OwedNews(facts); len(news.Members) > 0 || news.ArchitectOwed() {
				owed = append(owed, root)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read which trees of %s are owed news of their approved design: %w", w.dispatchProject, err)
	}
	if len(owed) == 0 {
		return nil
	}
	return w.queueDesignNews(ctx, owed)
}

// queueDesignNews queues the reconcile of each of trees' news (record.QueueDesignNews), in one
// transaction serialized with every fact (intake.SerializeFacts), which every writer of that row
// takes so that none queues a second beside one still to run. The lanes are woken as it commits.
func (w *workflowRuntime) queueDesignNews(ctx context.Context, trees []string) error {
	now := time.Now().UTC()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the queue with every fact: %w", err)
		}
		for _, tree := range trees {
			if err := record.QueueDesignNews(ctx, w.records, tx, tree, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue the reconcile of the news of %v: %w", trees, err)
	}
	return nil
}
