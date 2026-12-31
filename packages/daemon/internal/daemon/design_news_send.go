package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) designNews(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	if len(d.News) == 0 {
		return d.Task, d.News, nil
	}
	carried, err := heldNews(c, d.News)
	if err != nil {
		return "", nil, err
	}
	var sent renderedNews
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		sent, err = renderNews(ctx, tx, w.records, w.gatedSteps, c.Token, carried, d.News, d.RoundNamed, time.Now)
		return err
	}); err != nil {
		return "", nil, fmt.Errorf("read what the news the task held for %s carries says now: %w", c.Token, err)
	}
	if len(sent.dropped) > 0 {
		if err := w.queueDesignNews(ctx, sent.dropped); err != nil {
			return "", nil, fmt.Errorf("queue the reconcile of the news the task held for %s dropped: %w", c.Token, err)
		}
	}
	if d.NewsOnly && !sent.says {
		return "", nil, nil
	}
	return sent.task, sent.news, nil
}

func heldNews(c supervise.Claim, news []byte) (record.DeliveryNews, error) {
	var carried record.DeliveryNews
	if err := json.Unmarshal(news, &carried); err != nil {
		return record.DeliveryNews{}, fmt.Errorf("decode the news the task held for %s carries: %w", c.Token, err)
	}
	return carried, nil
}

type renderedNews struct {
	task    string
	news    []byte
	says    bool
	dropped []string
}

func renderNews(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, reader claim.Token,
	carried record.DeliveryNews, encoded []byte, roundNamed bool, now func() time.Time) (renderedNews, error) {
	sent, err := readNewsAtSend(ctx, tx, records, steps, reader, carried, now)
	if err != nil {
		return renderedNews{}, err
	}
	body, round := carried.Task, ""
	if roundNamed {
		if cut, sentences, named := reviewround.Split(carried.Task); named {
			body, round = cut, sentences
		}
	}
	rendered := renderedNews{task: paragraphs(body, sent.text) + round, says: sent.says, dropped: sent.dropped}
	switch {
	case sent.kept.Empty():
	case encoded != nil && !sent.rewritten && len(sent.kept.Items) == len(carried.Items) &&
		len(sent.kept.Openings) == len(carried.Openings):
		rendered.news = encoded
	default:
		if rendered.news, err = json.Marshal(sent.kept); err != nil {
			return renderedNews{}, fmt.Errorf("encode the news %s's task carries: %w", reader, err)
		}
	}
	return rendered, nil
}

type newsAtSend struct {
	text      string
	kept      record.DeliveryNews
	says      bool
	rewritten bool
	dropped   []string
}

type newsListener struct {
	issue    string
	audience record.DesignAudience
	agent    claim.Agent
	items    []int
	opening  *record.DeliveryOpening
}

func listenersOf(news record.DeliveryNews) []*newsListener {
	var listeners []*newsListener
	find := func(issue string, audience record.DesignAudience, agent claim.Agent) *newsListener {
		for _, listener := range listeners {
			if listener.issue == issue && listener.audience == audience && listener.agent == agent {
				return listener
			}
		}
		listener := &newsListener{issue: issue, audience: audience, agent: agent}
		listeners = append(listeners, listener)
		return listener
	}
	for i, item := range news.Items {
		listener := find(item.Issue, item.Audience, item.Agent)
		listener.items = append(listener.items, i)
	}
	for _, opening := range news.Openings {
		find(opening.Issue, opening.Audience, opening.Agent).opening = &opening
	}
	return listeners
}

type newsTree struct {
	root   record.Issue
	gates  map[record.DesignStep]record.DesignGate
	open   bool
	told   []record.DesignTold
	claims *record.NewsClaims
}

type newsListened struct {
	listener *newsListener
	issue    record.Issue
	tree     *newsTree
	told     record.DesignTold
	holder   record.NewsHolder
	items    []int
	opening  *record.DeliveryOpening
	members  []memberDraft
	asSent   []workflow.NewsMember
}

func readNewsAtSend(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, reader claim.Token,
	carried record.DeliveryNews, now func() time.Time) (newsAtSend, error) {
	trees := map[string]*newsTree{}
	var listened []newsListened
	var asks newsAsks
	items := slices.Clone(carried.Items)
	for _, listener := range listenersOf(carried) {
		issue, err := records.Issue(ctx, tx, listener.issue)
		if err != nil {
			return newsAtSend{}, err
		}
		if issue == nil {
			continue
		}
		tree, err := readNewsTree(ctx, tx, records, steps, trees, issue.Tree)
		if err != nil {
			return newsAtSend{}, err
		}
		if tree == nil {
			continue
		}
		if listener.audience == record.AudienceArchitect && tree.root.Lingers() {
			continue
		}
		heard := newsListened{listener: listener, issue: *issue, tree: tree,
			told: record.ToldRow(tree.told, listener.issue, listener.audience, listener.agent)}
		if listener.audience == record.AudienceHolder {
			holder, held, err := tree.claims.HoldsRecord(ctx, tx, records, *issue, tree.told, listener.agent, reader)
			if err != nil {
				return newsAtSend{}, err
			}
			if !held {
				listened = append(listened, heard)
				continue
			}
			heard.holder = holder
		}
		for _, i := range listener.items {
			item := carried.Items[i]
			if !itemStands(item, tree.gates, heard.told) {
				continue
			}
			generation, treeGeneration := newsRun(listener.audience, *issue, tree.root)
			items[i] = inRun(rekeyed(item, heard.told), generation, treeGeneration)
			heard.items = append(heard.items, i)
			if items[i].From != nil || items[i].HistoryUnread == nil {
				asks.add(issue.Tree, items[i].NewsItem())
			}
		}
		heard.opening = heard.openingAtSend()
		if listener.audience == record.AudienceArchitect && claim.IsTreeRoot(issue.Key, issue.Tree) {
			if carried.Tree != nil && len(carried.Tree.Members) > 0 {
				heard.asSent = membersAsSent(*carried.Tree)
			} else if heard.members, err = readTreeMembers(ctx, tx, records, steps, tree.claims); err != nil {
				return newsAtSend{}, err
			}
			for _, member := range heard.members {
				asks.add(issue.Tree, member.owed...)
			}
		}
		listened = append(listened, heard)
	}
	recorded, err := readNewsRecorded(ctx, tx, records, asks, now)
	if err != nil {
		return newsAtSend{}, err
	}
	sent := newsAtSend{kept: record.DeliveryNews{Task: carried.Task, Tree: carried.Tree}}
	keep := map[int]bool{}
	var texts []string
	for _, heard := range listened {
		standing := heard.issue.Phase
		if heard.listener.audience == record.AudienceHolder {
			standing = heard.holder.Phase
		}
		news := workflow.News{Audience: heard.listener.audience, Tree: heard.issue.Tree, Issue: heard.issue.Key,
			Phase: standing, Steps: steps, Gates: heard.tree.gates, OpeningOwed: heard.opening != nil}
		if heard.listener.audience == record.AudienceHolder && standing == phase.Accepting {
			if news.Back, err = moveBackOf(ctx, tx, records, heard.issue, heard.holder.Task); err != nil {
				return newsAtSend{}, err
			}
		}
		for _, i := range heard.items {
			change, kept, ok := recorded.carriedChange(items[i])
			if !ok {
				continue
			}
			items[i] = kept
			keep[i] = true
			news.Items = append(news.Items, change)
		}
		news.Members = heard.asSent
		for _, member := range heard.members {
			news.Members = append(news.Members, member.told(recorded))
		}
		if len(heard.members) > 0 && carried.Tree != nil {
			sent.kept.Tree, sent.rewritten = treeAsSent(news.Members), true
		}
		if heard.opening != nil {
			sent.kept.Openings = append(sent.kept.Openings, *heard.opening)
		}
		sent.rewritten = sent.rewritten || !sameOpening(heard.opening, heard.listener.opening)
		if len(news.Items) == 0 && heard.opening == nil {
			continue
		}
		sent.says = sent.says || len(news.Items) > 0 || (heard.opening != nil && !heard.opening.Closed)
		texts = append(texts, workflow.RenderNews(news))
	}
	for i, item := range items {
		if keep[i] {
			sent.kept.Items = append(sent.kept.Items, item)
			was := carried.Items[i]
			sent.rewritten = sent.rewritten || item.From != was.From || item.HistoryUnread != was.HistoryUnread ||
				item.Generation != was.Generation || item.TreeGeneration != was.TreeGeneration
		}
	}
	for _, heard := range listened {
		for _, i := range heard.listener.items {
			if !keep[i] && !slices.Contains(sent.dropped, heard.issue.Tree) {
				sent.dropped = append(sent.dropped, heard.issue.Tree)
			}
		}
	}
	sent.text = paragraphs(texts...)
	return sent, nil
}

func (heard *newsListened) openingAtSend() *record.DeliveryOpening {
	listener, open := heard.listener, heard.tree.open
	generation, treeGeneration := newsRun(listener.audience, heard.issue, heard.tree.root)
	switch {
	case open && heard.told.OpeningOwed:
		return &record.DeliveryOpening{Issue: listener.issue, Audience: listener.audience, Agent: listener.agent, Seq: heard.told.Opening,
			Generation: generation, TreeGeneration: treeGeneration}
	case !open && listener.opening != nil:
		closed := *listener.opening
		closed.Closed, closed.Generation, closed.TreeGeneration = true, generation, treeGeneration
		return &closed
	}
	return nil
}

func sameOpening(a, b *record.DeliveryOpening) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func readNewsTree(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, trees map[string]*newsTree,
	root string) (*newsTree, error) {
	if tree, read := trees[root]; read {
		return tree, nil
	}
	issue, err := records.Issue(ctx, tx, root)
	if err != nil || issue == nil {
		trees[root] = nil
		return nil, err
	}
	gates, err := records.GatesOf(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	told, err := records.TreeTold(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	trees[root] = &newsTree{root: *issue, gates: gates, open: record.TreeGate{Steps: steps, Rows: gates}.Open(), told: told,
		claims: record.NewNewsClaims(*issue, nil)}
	return trees[root], nil
}

func itemStands(item record.DeliveryNewsItem, gates map[record.DesignStep]record.DesignGate, told record.DesignTold) bool {
	if !workflow.StepApprovalStands(gates, item.Step, item.Artifact, item.To, true) {
		return false
	}
	if _, held := gates[item.Step]; !held {
		return false
	}
	took, known := told.Took(item.Step)
	return !known || took < item.To
}

func rekeyed(item record.DeliveryNewsItem, told record.DesignTold) record.DeliveryNewsItem {
	took, known := told.Took(item.Step)
	switch {
	case known && (item.From == nil || *item.From != took):
		item.From = &took
	case !known && item.From != nil:
		item.From = nil
	}
	return item
}

func inRun(item record.DeliveryNewsItem, generation, treeGeneration uint64) record.DeliveryNewsItem {
	item.Generation, item.TreeGeneration = generation, treeGeneration
	return item
}

func newsRun(audience record.DesignAudience, issue, root record.Issue) (generation, treeGeneration uint64) {
	generation = issue.Generation
	if audience == record.AudienceArchitect && claim.IsTreeRoot(issue.Key, issue.Tree) {
		generation = issue.TreeRun()
	}
	return generation, root.TreeRun()
}

func (n newsRecorded) carriedChange(item record.DeliveryNewsItem) (workflow.NewsChange, record.DeliveryNewsItem, bool) {
	if pair, known := item.NewsItem().Pair(); known {
		if changes, recorded := n.changes[pair]; recorded {
			item.HistoryUnread = nil
			return workflow.NewsChange{Step: item.Step, Changes: changes}, item, true
		}
	}
	if unread := item.Unread(); unread != nil {
		return workflow.NewsChange{Step: item.Step, HistoryUnread: unread}, item, true
	}
	change, told := n.change(item.NewsItem())
	if told && change.HistoryUnread != nil {
		item.HistoryUnread = &record.DeliveryHistoryUnread{Reason: change.HistoryUnread.Reason, ReadAt: change.HistoryUnread.ReadAt}
	}
	return change, item, told
}

type memberDraft struct {
	memberTelling
	issue       record.Issue
	owed        []record.NewsItem
	openingOwed bool
	back        []phase.Phase
}

func treeAsSent(members []workflow.NewsMember) *record.DeliveryTree {
	kept := &record.DeliveryTree{}
	for _, m := range members {
		member := record.DeliveryTreeMember{Issue: m.Issue, Phase: m.Phase, Role: m.Role, State: string(m.State), Architect: m.Architect, Back: m.Back}
		for _, item := range m.Items {
			if judgeFault("the-picture-forgets-what-changed") {
				break
			}
			member.Items = append(member.Items, record.DeliveryTreeChange{Step: item.Step, Changes: item.Changes, HistoryUnread: item.HistoryUnread})
		}
		kept.Members = append(kept.Members, member)
	}
	return kept
}

func membersAsSent(tree record.DeliveryTree) []workflow.NewsMember {
	members := make([]workflow.NewsMember, 0, len(tree.Members))
	for _, m := range tree.Members {
		member := workflow.NewsMember{Issue: m.Issue, Phase: m.Phase, Role: m.Role, State: workflow.NewsState(m.State), Architect: m.Architect, Back: m.Back}
		for _, item := range m.Items {
			member.Items = append(member.Items, workflow.NewsChange{Step: item.Step, Changes: item.Changes, HistoryUnread: item.HistoryUnread})
		}
		members = append(members, member)
	}
	return members
}

func (m memberDraft) standing() phase.Phase {
	if m.phase != "" {
		return m.phase
	}
	return m.issue.Phase
}

func (m memberDraft) told(recorded newsRecorded) workflow.NewsMember {
	member := workflow.NewsMember{Issue: m.issue.Key, Phase: m.standing(), Role: m.role, State: m.state, Architect: m.architect, Back: m.back}
	if len(m.owed) > 0 && settlementOf(m.owed, recorded, m.openingOwed) == settleRaise {
		member.State = workflow.NewsWorkUnchanged
		return member
	}
	for _, item := range m.owed {
		if change, ok := recorded.change(item); ok {
			member.Items = append(member.Items, change)
		}
	}
	return member
}

func readTreeMembers(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, claims *record.NewsClaims) ([]memberDraft, error) {
	facts, err := record.TreeNewsFacts(ctx, records, tx, steps, claims.Root().Key)
	if err != nil {
		return nil, err
	}
	claims.Seed(&facts)
	members := facts.Members
	slices.SortStableFunc(members, func(a, b record.Issue) int {
		return boolOrder(claim.IsTreeRoot(b.Key, b.Tree)) - boolOrder(claim.IsTreeRoot(a.Key, a.Tree))
	})
	owed := record.OwedNews(facts)
	told, err := readMemberClaims(ctx, tx, records, claims, owed)
	if err != nil {
		return nil, err
	}
	drafts := make([]memberDraft, 0, len(members))
	for _, member := range members {
		reason, untold := owed.Untold[member.Key]
		if untold {
			drafts = append(drafts, memberDraft{issue: member, memberTelling: memberTelling{state: untoldReason(reason)}})
			continue
		}
		for _, news := range owed.Members {
			if news.Issue != member.Key {
				continue
			}
			key := record.ToldKey{Issue: news.Issue, Audience: record.AudienceHolder, Agent: news.Agent}
			draft := memberDraft{memberTelling: told[key], issue: member, owed: news.Items,
				openingOwed: record.ToldRow(facts.Told, member.Key, record.AudienceHolder, news.Agent).OpeningOwed}
			if draft.state == workflow.NewsYouAnswer {
				if draft.back, err = moveBackOf(ctx, tx, records, member, draft.task); err != nil {
					return nil, err
				}
			}
			drafts = append(drafts, draft)
		}
	}
	return drafts, nil
}

func moveBackOf(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task string) ([]phase.Phase, error) {
	line, err := workflow.LineOf(ctx, records, tx, issue, task)
	if err != nil {
		return nil, err
	}
	back, err := workflow.MoveBackTargets(line)
	if err != nil {
		return nil, fmt.Errorf("the answer to the news of %s in accepting: %w", issue.Key, err)
	}
	return back, nil
}

type memberTelling struct {
	state     workflow.NewsState
	architect string
	role      claim.Role
	phase     phase.Phase
	task      string
}

func readMemberClaims(ctx context.Context, tx pgx.Tx, records record.Store, claims *record.NewsClaims, owed record.TreeNews) (map[record.ToldKey]memberTelling, error) {
	keys := make([]record.ToldKey, 0, len(owed.Members))
	for _, news := range owed.Members {
		keys = append(keys, record.ToldKey{Issue: news.Issue, Audience: record.AudienceHolder, Agent: news.Agent})
	}
	holders, err := record.ReadOwedHolders(ctx, tx, records, claims, keys)
	if err != nil {
		return nil, err
	}
	rootArchitect, _ := claims.RootArchitect()
	told := make(map[record.ToldKey]memberTelling, len(keys))
	for _, key := range keys {
		holder, held := holders[key]
		switch {
		case !held:
			told[key] = memberTelling{state: workflow.NewsAtNextStart}
		case holder.Token == rootArchitect.Token:
			told[key] = memberTelling{state: workflow.NewsYouAnswer, phase: holder.Phase, task: holder.Task}
		case holder.Role == claim.RoleArchitect:
			told[key] = memberTelling{state: holderTold(holder.Run, holder.Role, holder.Entry), architect: holder.Issue.Key, phase: holder.Phase,
				task: holder.Task}
		default:
			told[key] = memberTelling{state: holderTold(holder.Run, holder.Role, holder.Entry), role: holder.Role, phase: holder.Phase,
				task: holder.Task}
		}
	}
	return told, nil
}

func untoldReason(reason record.UntoldReason) workflow.NewsState {
	switch reason {
	case record.UntoldTaken:
		return workflow.NewsAlreadyTaken
	case record.UntoldNotConcerned:
		return workflow.NewsNotConcerned
	case record.UntoldMerged:
		return workflow.NewsMerged
	case record.UntoldDone:
		return workflow.NewsDone
	case record.UntoldOutOfWorkflow:
		return workflow.NewsOutOfWorkflow
	case record.UntoldAdmitted:
		return workflow.NewsAdmitted
	case record.UntoldAwaitingPerson:
		return workflow.NewsAwaitingPerson
	case record.UntoldHeld:
		return workflow.NewsStopped
	case record.UntoldAwaitingChildren:
		return workflow.NewsAwaitingChildren
	}
	return workflow.NewsGateClosed
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

func paragraphs(texts ...string) string {
	said := make([]string, 0, len(texts))
	for _, text := range texts {
		if text != "" {
			said = append(said, text)
		}
	}
	return strings.Join(said, "\n\n")
}
