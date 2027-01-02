package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const designChangesAttempts = 3

func (r *outbox) designChanges(ctx context.Context, row record.OutboxRow) error {
	if r.dispatch == nil {
		return errors.New("design_changes executor has no Dispatch client")
	}
	var root *record.Issue
	var owed record.TreeNews
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if root, err = r.records.Issue(ctx, tx, row.Issue); err != nil || root == nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, root.Tree)
		owed = record.OwedNews(facts)
		return err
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
	read, readErr := r.readChangeSets(ctx, row, baselines.pairs, recorded)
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

type resolvedBaselines struct {
	fills    map[record.ToldKey]map[record.DesignStep]int
	answered []record.DesignHistoryQuestion
	unread   []record.DesignHistoryUnread
	pairs    []record.VersionPair
}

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

func (r *outbox) readChangeSets(ctx context.Context, row record.OutboxRow, pairs []record.VersionPair,
	recorded map[record.VersionPair]record.DesignChanges) ([]record.DesignChanges, error) {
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
		if err == nil {
			read = append(read, changesFromDispatch(pair, answer, at))
		} else if reason, giveUp := r.giveUpReason(row, err, "it"); giveUp {
			read = append(read, record.DesignChanges{VersionPair: pair, State: record.DesignChangesUnavailable, Reason: reason, ReadAt: at})
		} else {
			failed = errors.Join(failed, fmt.Errorf("read what changed in %s from version %d to %d: %w", pair.ArtifactID, pair.From, pair.To, err))
		}
	}
	return read, failed
}

const designReadErrorInFull = "outbox design_changes: the error of a Dispatch read given up on, in full; the recorded reason keeps its start"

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

func changesFromDispatch(pair record.VersionPair, answer documents.ArtifactChanges, at time.Time) record.DesignChanges {
	changes := record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead, DecisionOnly: answer.DecisionOnly,
		Unchanged: answer.Unchanged, ReadAt: at}
	for _, section := range answer.Sections {
		changes.Sections = append(changes.Sections, record.SectionChange{Heading: section.Heading, Occurrence: section.Occurrence,
			Change: section.Change, Place: section.Place, AfterHeading: orZero(section.AfterHeading), AfterOccurrence: orZero(section.AfterOccurrence)})
	}
	for _, block := range answer.Blocks {
		changes.Blocks = append(changes.Blocks, record.BlockChange{ID: block.ID, Type: block.Type, Change: block.Change})
	}
	return changes
}

type newsSettlement int

const (
	settleLater newsSettlement = iota
	settleRaise
	settleSend
)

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

type newsAsks struct {
	pairs     []record.VersionPair
	questions map[record.DesignHistoryQuestion][]string
}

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

type newsRecorded struct {
	changes map[record.VersionPair]record.DesignChanges
	unread  map[record.DesignHistoryQuestion]record.DesignHistoryUnread
}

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

func (n newsRecorded) change(item record.NewsItem) (workflow.NewsChange, bool) {
	if pair, known := item.Pair(); known {
		changes, recorded := n.changes[pair]
		return workflow.NewsChange{Step: item.Step, Changes: changes}, recorded
	}
	unread, recorded := n.unread[item.Question()]
	if !recorded {
		return workflow.NewsChange{}, false
	}
	return workflow.NewsChange{Step: item.Step, HistoryUnread: &unread}, true
}

const (
	newsTaskOwnedLine   = "outbox design_changes queued no news-only start of a worker the task workflow owns"
	newsTaskOwnedReason = "the task path holds no launch of the claim; its news waits for the claim's next start"
)

// taskClaimHeldTx reports whether the task path holds a launch of the claim (store.TaskClaimHeld).
func taskClaimHeldTx(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches where claim_token = $1)`, token).Scan(&held)
	return held, err
}

const taskApprovalForPhase = `from task_agent_launches l join claims c on c.token = l.claim_token
	where l.issue = $1 and l.claim_token = $2 and l.session = c.session and l.session <> ''`

const liveTaskApprovalForPhase = `l.ended_at is null and l.execution_ended_at is null and l.scope_end is null`

func taskApprovalOwnsPhaseNews(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error) {
	var owned bool
	err := tx.QueryRow(ctx, `select exists (select 1 `+taskApprovalForPhase+` and `+liveTaskApprovalForPhase+`)`, issue, token).Scan(&owned)
	return owned, err
}

func filterTaskPhaseNews(ctx context.Context, tx pgx.Tx, facts record.NewsFacts, issue record.Issue, token claim.Token,
	news *record.DeliveryNews) (bool, error) {
	type binding struct {
		session  string
		live     bool
		received map[string]int
		offer    *record.WorkerApprovalOffer
	}
	rows, err := tx.Query(ctx, `select l.session, (`+liveTaskApprovalForPhase+`), l.design_received_versions, l.design_notice `+
		taskApprovalForPhase, issue.Key, token)
	if err != nil {
		return false, err
	}
	bindings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (binding, error) {
		var b binding
		err := row.Scan(&b.session, &b.live, &b.received, &b.offer)
		return b, err
	})
	if err != nil || len(bindings) == 0 {
		return false, err
	}

	var active, preparing bool
	var offers []*record.WorkerApprovalOffer
	received := make(map[string]int)
	for _, b := range bindings {
		active = active || b.live
		preparing = preparing || b.live && b.offer == nil
		if b.offer != nil && (!b.offer.Failed || b.offer.ExpiredMessageID != "") {
			offers = append(offers, b.offer)
		}
		for document, version := range b.received {
			received[document] = max(received[document], version)
		}
	}
	isHolder := func(key string, audience record.DesignAudience) bool {
		return key == issue.Key && audience == record.AudienceHolder
	}
	var prospective []record.WorkerApproval
	if preparing && len(news.Openings) != 0 {
		prospective, err = record.OwedWorkerApprovals(ctx, tx, issue.Tree, facts)
		if err != nil {
			return false, err
		}
	}
	news.Openings = slices.DeleteFunc(news.Openings, func(opening record.DeliveryOpening) bool {
		if !isHolder(opening.Issue, opening.Audience) {
			return false
		}
		session := bindings[0].session
		told := record.ToldRow(facts.Told, opening.Issue, opening.Audience, opening.Agent)
		if told.Session != "" && told.Session != session {
			return false
		}
		for _, offer := range offers {
			if offer.PhaseNews != nil && slices.ContainsFunc(offer.PhaseNews.Openings, func(saved record.DeliveryOpening) bool {
				return !saved.Closed && saved.Issue == opening.Issue && saved.Audience == opening.Audience &&
					saved.Agent == opening.Agent && saved.Seq == opening.Seq
			}) {
				return true
			}
		}
		return slices.ContainsFunc(prospective, func(worker record.WorkerApproval) bool {
			if !worker.Open || worker.Issue != issue.Key || worker.Claim != token || worker.Session != session || worker.Offer != nil || len(worker.Items) == 0 {
				return false
			}
			return !slices.ContainsFunc(news.Items, func(item record.DeliveryNewsItem) bool {
				return isHolder(item.Issue, item.Audience) && !approvalIncludes(worker.Items, item)
			})
		})
	})
	news.Items = slices.DeleteFunc(news.Items, func(item record.DeliveryNewsItem) bool {
		if !isHolder(item.Issue, item.Audience) {
			return false
		}
		return active || received[string(item.Step)+":"+item.Artifact] >= item.To ||
			slices.ContainsFunc(offers, func(offer *record.WorkerApprovalOffer) bool { return approvalIncludes(offer.Items, item) })
	})
	return active, nil
}

func approvalIncludes(items []record.NewsItem, item record.DeliveryNewsItem) bool {
	return slices.ContainsFunc(items, func(approval record.NewsItem) bool {
		return approval.Step == item.Step && approval.ArtifactID == item.Artifact && item.To <= approval.To
	})
}

func (r *outbox) settleNews(ctx context.Context, row record.OutboxRow, tree string) error {
	now := r.now().UTC()
	if err := store.TransactScoped(ctx, r.pool, "write a settlement", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
		var keys []record.ToldKey
		itemsByKey := make(map[record.ToldKey][]record.NewsItem, len(owed.Members)+1)
		for _, news := range owed.Members {
			key := record.ToldKey{Issue: news.Issue, Audience: record.AudienceHolder, Agent: news.Agent}
			keys = append(keys, key)
			itemsByKey[key] = news.Items
		}
		if owed.ArchitectOwed() {
			key := record.ToldKey{Issue: root.Key, Audience: record.AudienceArchitect}
			keys = append(keys, key)
			itemsByKey[key] = owed.Architect
		}
		holders, err := record.ReadOwedHolders(ctx, tx, r.records, record.NewNewsClaims(*root, &facts), keys)
		if err != nil {
			return err
		}
		type workerNews struct {
			holder  record.OwedHolder
			carried record.DeliveryNews
			active  bool
		}
		workers := map[claim.Token]*workerNews{}
		for _, key := range keys {
			holder, held := holders[key]
			if !held || holder.Role == claim.RoleArchitect {
				continue
			}
			worker := workers[holder.Token]
			if worker == nil {
				worker = &workerNews{holder: holder}
				workers[holder.Token] = worker
			}
			told := record.ToldRow(facts.Told, key.Issue, key.Audience, key.Agent)
			addPhaseDelivery(&worker.carried, told, itemsByKey[key], told.OpeningOwed)
		}
		for token, worker := range workers {
			worker.active, err = filterTaskPhaseNews(ctx, tx, facts, worker.holder.Issue, token, &worker.carried)
			if err != nil {
				return err
			}
		}
		var starts []record.OwedHolder
		owners := map[claim.Token]record.OwedHolder{}
		for _, key := range keys {
			holder, held := holders[key]
			told := record.ToldRow(facts.Told, key.Issue, key.Audience, key.Agent)
			items, opening := itemsByKey[key], told.OpeningOwed
			if worker := workers[holder.Token]; worker != nil {
				items = nil
				for _, item := range worker.carried.Items {
					if item.Issue == key.Issue && item.Agent == told.Agent {
						items = append(items, item.NewsItem())
					}
				}
				opening = slices.ContainsFunc(worker.carried.Openings, func(opening record.DeliveryOpening) bool {
					return opening.Issue == key.Issue && opening.Agent == told.Agent
				})
			}
			if len(items) == 0 && !opening {
				continue
			}
			switch settlementOf(items, recorded, opening) {
			case settleLater:
				continue
			case settleRaise:
				if err := r.records.RaiseTold(ctx, tx, key.Issue, key.Audience, key.Agent, items, now); err != nil {
					return err
				}
				raised++
				continue
			}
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
		var owned []record.OwedHolder
		for _, start := range starts {
			held, byCommand, waits := start.Run.Claim, r.takesTasksByCommand(start), false
			worker := workers[start.Token]
			openingOnly := worker != nil && worker.active
			if byCommand || openingOnly {
				var written bool
				if waits, written, err = waitingStarts(ctx, tx, start.Issue.Key, start.Token, 0); err != nil {
					return err
				}
				waits = waits || openingOnly && written
			}
			// A start of news would lift the stop of its agent, and reaches none whose claim ended, so there the news
			// waits as a message for the agent's next session. Of the others, only an agent at rest needs a start beside
			// a message that waits.
			message := openingOnly || byCommand && held.GivenEntryOf(start.Role) == start.Entry && (held.StopHolds() || record.ClaimEnded(held.State))
			if openingOnly && (held == nil || held.Session == "" || held.Launch == 0 || !supervise.SaidReady(held.State)) ||
				waits && (message || !supervise.RunsNothingState(held.State)) || record.NewsStartWaits(start.Run) || !message &&
				(!byCommand && record.HoldsUntakenTask(held) || !record.RecordedClaimTakesNews(held, start.Role, start.Entry)) {
				continue
			}
			if start.Role != claim.RoleArchitect && !openingOnly {
				held, err := taskClaimHeldTx(ctx, tx, start.Token)
				if err != nil {
					return err
				}
				if !held {
					// The task workflow owns the worker's step, and the task path holds no launch of
					// this claim: it is a session an earlier release left. A legacy start would serve a
					// step the task workflow does not stand at, so the news waits for the claim's next start.
					owned = append(owned, start)
					continue
				}
			}
			request := record.SuperviseRequest{Op: "start", Tree: start.Issue.Tree, Role: start.Role,
				Generation: start.Issue.GenerationOf("start", start.Role), News: true}
			if start.Role != claim.RoleArchitect {
				request.Phase, request.PlanTask = start.Phase, start.PlanTask
			}
			named, err := record.SuperviseClaimNamed(r.project, start.Issue.Key, start.Role, start.Token)
			if err != nil {
				return err
			}
			request.Claim = named
			var queue record.OutboxRow
			if openingOnly {
				queue, err = r.phaseOpeningMessage(start.Issue.Key, request, start.Token, held)
			} else {
				queue, err = workflow.StartRow(ctx, tx, r.records, start.Issue.Key, request, now)
				if err == nil && message {
					queue, err = r.startMessage(start.Issue.Key, request, start.Token)
				}
			}
			if err != nil {
				return err
			}
			if err := r.records.Enqueue(ctx, tx, queue); err != nil {
				return err
			}
			if !message {
				queued = append(queued, start)
			}
		}
		pg.OnCommit(ctx, func() {
			for _, start := range queued {
				r.log.Info("outbox design_changes queued a news-only start", "row", row.ID, "tree", tree, "issue", start.Issue.Key,
					"role", start.Role)
			}
			for _, start := range owned {
				r.log.Info(newsTaskOwnedLine, "row", row.ID, "tree", tree, "issue", start.Issue.Key, "role", start.Role,
					"claim", start.Token, "reason", newsTaskOwnedReason)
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

type startNews struct {
	task       string
	news       []byte
	says       bool
	roundNamed bool
	left       bool // to the message of the start
}

func (r *outbox) newsForStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, token claim.Token) (news startNews, err error) {
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		news, err = r.newsOfStart(ctx, tx, issue, payload, token)
		return err
	}); err != nil {
		return startNews{}, fmt.Errorf("read the news the start of %s's %s carries: %w", issue.Key, payload.Role, err)
	}
	return news, nil
}

func (r *outbox) newsOfStart(ctx context.Context, tx pgx.Tx, issue record.Issue, payload record.SuperviseRequest, token claim.Token) (startNews, error) {
	carried := record.DeliveryNews{Task: payload.Task}
	roundNamed := payload.RoundNamed
	facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, issue.Tree)
	if err != nil {
		return startNews{}, err
	}
	if carried.Items, carried.Openings, err = r.owedToClaim(ctx, tx, facts, issue, payload.Role, token); err != nil {
		return startNews{}, err
	}
	byTask := false
	if !carried.Empty() && !claim.IsTreeArchitect(payload.Role, issue.Key, issue.Tree) {
		if byTask, err = filterTaskPhaseNews(ctx, tx, facts, issue, token, &carried); err != nil {
			return startNews{}, err
		}
	}
	openingOnly := payload.Op == tellPhaseOpening || payload.News && byTask
	if openingOnly {
		carried.Task, carried.Items, roundNamed = "", nil, false
	}
	if carried.Empty() {
		return startNews{task: carried.Task, roundNamed: roundNamed}, nil
	}
	if payload.News && !openingOnly && workflow.NamesTheRound(payload.Role) && !roundNamed {
		if carried.Task, err = workflow.RoundTask(ctx, tx, r.records, issue.Key, &payload); err != nil {
			return startNews{}, err
		}
		roundNamed = true
	}
	sent, err := renderNews(ctx, tx, r.records, r.gatedSteps, token, carried, nil, roundNamed, r.now)
	return startNews{task: sent.task, news: sent.news, says: sent.says, roundNamed: roundNamed}, err
}

func (r *outbox) owedToClaim(ctx context.Context, tx pgx.Tx, facts record.NewsFacts, issue record.Issue, role claim.Role,
	token claim.Token) ([]record.DeliveryNewsItem, []record.DeliveryOpening, error) {
	owed := record.OwedNews(facts)
	open := record.TreeGate{Steps: facts.Steps, Rows: facts.Gates}.Open()
	var carried record.DeliveryNews
	tell := func(key record.ToldKey, items []record.NewsItem) {
		told := record.ToldRow(facts.Told, key.Issue, key.Audience, key.Agent)
		addPhaseDelivery(&carried, told, items, open && told.OpeningOwed)
	}
	rootAt := slices.IndexFunc(facts.Members, func(member record.Issue) bool { return claim.IsTreeRoot(member.Key, member.Tree) })
	if rootAt < 0 {
		return nil, nil, nil
	}
	root := facts.Members[rootAt]
	claims := record.NewNewsClaims(root, &facts).WithOwnerRuns(r.liveOwnerRuns)
	if holder, held := claims.RootArchitect(); held && holder.Token == token && owed.ArchitectOwed() {
		tell(record.ToldKey{Issue: root.Key, Audience: record.AudienceArchitect}, owed.Architect)
	}
	for _, news := range owed.Members {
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
	return carried.Items, carried.Openings, nil
}

func addPhaseDelivery(carried *record.DeliveryNews, told record.DesignTold, items []record.NewsItem, opening bool) {
	for _, item := range items {
		carried.Items = append(carried.Items, record.DeliveryNewsItem{Issue: told.Issue, Audience: told.Audience, Agent: told.Agent,
			Step: item.Step, Artifact: item.ArtifactID, From: item.From, To: item.To})
	}
	if opening {
		carried.Openings = append(carried.Openings, record.DeliveryOpening{Issue: told.Issue, Audience: told.Audience,
			Agent: told.Agent, Seq: told.Opening})
	}
}

func (r *outbox) mergerNewsUnrecorded(ctx context.Context, issue record.Issue) (bool, error) {
	var unrecorded bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, issue.Tree)
		if err != nil {
			return err
		}
		var asks newsAsks
		var members []record.MemberNews
		for _, member := range record.OwedNews(facts).Members {
			if member.Issue != issue.Key {
				continue
			}
			members = append(members, member)
			asks.add(issue.Tree, member.Items...)
		}
		if len(members) == 0 {
			return nil
		}
		recorded, err := readNewsRecorded(ctx, tx, r.records, asks, r.now)
		if err != nil {
			return err
		}
		for _, member := range members {
			if settlementOf(member.Items, recorded, false) == settleLater {
				unrecorded = true
				break
			}
		}
		return nil
	}); err != nil {
		return false, fmt.Errorf("read whether the merger of %s is owed news no start can carry yet: %w", issue.Key, err)
	}
	return unrecorded, nil
}

func (w *workflowRuntime) reconcileDesignNewsAtBoot(ctx context.Context, budget time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := store.FillLaunchDesign(bounded, w.pool, w.dispatchProject); err != nil {
		return err
	}
	return w.queueOwedDesignNews(bounded)
}

func (w *workflowRuntime) queueOwedDesignNews(ctx context.Context) error {
	var owed []string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		pause, found, err := store.OpenOrLastPauseTx(ctx, tx, w.dispatchProject)
		if err != nil || (found && !pause.Ended()) {
			return err
		}
		roots, err := w.records.GatedIssues(ctx, tx, w.dispatchProject)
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
				continue
			}
			workers, err := record.OwedWorkerApprovals(ctx, tx, root, facts)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(workers, func(worker record.WorkerApproval) bool {
				return worker.Offer != nil && !worker.Offer.Failed || prepareWorkerApproval(worker)
			}) {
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

func (w *workflowRuntime) queueDesignNews(ctx context.Context, trees []string) error {
	now := time.Now().UTC()
	if err := store.TransactScoped(ctx, w.pool, "queue design news", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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

// queueNewsAgain queues the look at the news of a tree in the transaction of a write that lets one of its agents take
// news again (store.QueueNewsLooks). A tree with no design gate has no news.
func (w *workflowRuntime) queueNewsAgain(ctx context.Context, tx pgx.Tx, tree string) error {
	gates, err := w.records.GatesOf(ctx, tx, tree)
	if err != nil || len(gates) == 0 {
		return err
	}
	return record.QueueDesignNews(ctx, w.records, tx, tree, time.Now().UTC())
}

// queueStoppedStep queues again the step of a root's architect that a stop cancelled, in the write that lifts the stop
// (store.QueueStoppedSteps). Once that write is stored, the issue's workflow is read again: a wait of the architect that
// ended under the stop has its word queued by that read (reconcilePersonWaits).
func (w *workflowRuntime) queueStoppedStep(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) error {
	sent, err := w.engine.ArchitectStoppedEntry(ctx, tx, issue, token)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		w.readIssueAgain(issue)
		if sent {
			w.log.Info("workflow: the step that a stop cancelled before the architect was given it is queued again, as its stop is lifted",
				"issue", issue, "claim", token)
		}
	})
	return nil
}
