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
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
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

// heldNews is news, the news a held task of c carries (supervise.Delivery.News), decoded: the one
// read of it every send of such a task makes before it renders or writes it again (designNews,
// workflowRuntime.narrowedNews, workflowRuntime.workingCopy), each of which encodes its own answer.
func heldNews(c supervise.Claim, news []byte) (record.DeliveryNews, error) {
	var carried record.DeliveryNews
	if err := json.Unmarshal(news, &carried); err != nil {
		return record.DeliveryNews{}, fmt.Errorf("decode the news the task held for %s carries: %w", c.Token, err)
	}
	return carried, nil
}

// renderedNews is a task of news as the one render says it (renderNews): its text, the news the
// delivery carries with it (nil for none), whether any of that news is worth a task of its own
// (newsAtSend.says), and the trees whose reconcile the caller queues (newsAtSend.dropped).
type renderedNews struct {
	task    string
	news    []byte
	says    bool
	dropped []string
}

// renderNews is the one render of a task that carries news of the approved design, and every
// builder of such a task goes through it: a start's task and a start queued for news alone
// (newsForStart), each send of a held task (designNews), and the narrowing of a root architect's
// held task (rootTask, through designNews). So the news a delivery carries is computed from the
// text it sends, by the function that renders that text, and nothing keeps a news field beside a
// text it did not render. It reads carried as the record stands in the caller's transaction, for
// the claim whose token is reader (readNewsAtSend), and answers the text — carried's own Task, a
// blank line, then the news — and exactly the news that text names: none where nothing stands;
// encoded, the bytes carried was decoded from, where it keeps carried as it was; and carried
// encoded again otherwise. A start has no bytes to keep, and passes nil. A narrowing passes the
// news it encoded again under the narrowed text (narrowedNews, through designNews), so news it
// keeps as it was is answered as those bytes, under that text.
//
// A task that ends with the daemon's sentences of a review round (workflow's namingTheReviewRound)
// says so by a fact (roundNamed: record.SuperviseRequest.RoundNamed at a start,
// supervise.Delivery.RoundNamed at a send): a reviewer's task its two, the commit its newest
// deciding review read and the entry of its round, and a task of a review step of a role of the
// deployment its one, the commit that step's newest run read. Those sentences stay the last of the
// text the worker is sent, which is where its prompt reads them: the text is carried's Task cut
// before them (reviewround.Split), a blank line and the news after the cut text where it leaves
// any, the news alone where it leaves none (a start queued for news alone), and then the
// sentences. A task that does not end with either form as reviewround writes it is rendered whole,
// as any other.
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

// newsAtSend is what a delivery's news says at its send: the text that follows the start's own
// (text), what of the news still stands (kept, which keeps the start's own text), whether any of
// it is worth a task of its own (says): an item that stands, or an opening owed while the gate
// stands open, whether it keeps the news otherwise than it was carried (rewritten: an item
// re-keyed to the version its told row holds now, marked with another run (inRun), or with its
// unread review history taken on or let go, carriedChange, or an opening the delivery did not
// carry, one it carried and no longer tells, one it carries under another opening number or
// another run, or one it now says is closed), and the tree of each item it dropped that a
// reconcile can still send (dropped), each once, whose reconcile the send queues: not the tree of
// an item dropped because the record does not hold its issue or its tree, or because it is to the
// architect of a lingering tree (readNewsAtSend).
type newsAtSend struct {
	text      string
	kept      record.DeliveryNews
	says      bool
	rewritten bool
	dropped   []string
}

// newsListener is one audience of one issue a delivery speaks to, for the holder audience the
// record of one agent (record.DeliveryNewsItem.Agent): the items it tells that record, by their
// place in the delivery's news, and the opening it carries it, nil for none.
type newsListener struct {
	issue    string
	audience record.DesignAudience
	agent    claim.Agent
	items    []int
	opening  *record.DeliveryOpening
}

// listenersOf is each record of each audience of each issue news speaks to, in the order the news
// first names it.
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
	facts  record.NewsFacts
	claims *record.NewsClaims
}

// newsListened is one listener as the record stands at the send: its issue's record and tree, its
// told row, for a holder listener the claim that holds its agent's step (holder, the zero holder
// where reader holds none), the items of it that stand, the opening the send says to it (nil for
// none), and, for the tree root's architect, the members its summary names.
type newsListened struct {
	listener *newsListener
	issue    record.Issue
	tree     *newsTree
	told     record.DesignTold
	holder   record.NewsHolder
	items    []int
	opening  *record.DeliveryOpening
	members  []memberDraft
}

func (heard *newsListened) recipientPhase() phase.Phase {
	if heard.listener.audience == record.AudienceHolder {
		return heard.holder.Phase
	}
	return heard.issue.Phase
}

func readNewsAtSend(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, reader claim.Token,
	carried record.DeliveryNews, now func() time.Time) (newsAtSend, error) {
	trees := map[string]*newsTree{}
	var listened []newsListened
	var asks newsAsks
	// items is each carried item as this send reads it: re-keyed against its told row, then as the
	// delivery goes on carrying it once told (carriedChange).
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
		if tree.root.Lingers() {
			continue
		}
		heard := newsListened{listener: listener, issue: *issue, tree: tree,
			told: record.ToldRow(tree.facts.Told, listener.issue, listener.audience, listener.agent)}
		switch listener.audience {
		case record.AudienceHolder:
			if !record.InWorkflow(*issue) || tree.facts.Merged[issue.Key] {
				continue
			}
			holder, held, err := tree.claims.HoldsRecord(ctx, tx, records, *issue, tree.facts.Told, listener.agent, reader)
			if err != nil {
				return newsAtSend{}, err
			}
			if !held {
				listened = append(listened, heard)
				continue
			}
			heard.holder = holder
		case record.AudienceArchitect:
			holder, held := tree.claims.RootArchitect()
			if !held || holder.Token != reader || holder.Issue.Key != issue.Key {
				continue
			}
		default:
			continue
		}
		for _, i := range listener.items {
			item := carried.Items[i]
			if !approvedItemStands(item, tree.facts.Approvals, heard.told) {
				continue
			}
			generation, treeGeneration := newsRun(listener.audience, *issue, tree.root)
			items[i] = inRun(rekeyed(item, heard.told), generation, treeGeneration)
			heard.items = append(heard.items, i)
			// An item told by the unread history it carries asks the record nothing of it.
			if items[i].From != nil || items[i].HistoryUnread == nil {
				asks.add(issue.Tree, items[i].NewsItem())
			}
		}
		heard.opening = heard.openingAtSend()
		if listener.audience == record.AudienceArchitect && claim.IsTreeRoot(issue.Key, issue.Tree) {
			if heard.members, err = readTreeMembers(ctx, tx, records, tree.facts, tree.claims); err != nil {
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
	sent := newsAtSend{kept: record.DeliveryNews{Task: carried.Task}}
	keep := map[int]bool{}
	var texts []string
	for _, heard := range listened {
		news := workflow.News{Audience: heard.listener.audience, Tree: heard.issue.Tree, Issue: heard.issue.Key, Phase: heard.recipientPhase()}
		var sources []string
		bySource := map[string][]workflow.NewsChange{}
		for _, i := range heard.items {
			change, kept, ok := recorded.carriedChange(items[i])
			if !ok {
				continue
			}
			source := heard.tree.facts.Approvals[kept.Step]
			if news.Audience == record.AudienceHolder &&
				!heard.tree.facts.TaskAffected(heard.issue, heard.holder.Task, source, change.Changes) {
				continue
			}
			if news.Audience == record.AudienceArchitect && source.Issue != heard.issue.Key {
				continue
			}
			items[i] = kept
			keep[i] = true
			if _, seen := bySource[source.Issue]; !seen {
				sources = append(sources, source.Issue)
			}
			bySource[source.Issue] = append(bySource[source.Issue], change)
		}
		for _, member := range heard.members {
			news.Members = append(news.Members, member.told(recorded))
		}
		if heard.opening != nil {
			sent.kept.Openings = append(sent.kept.Openings, *heard.opening)
			texts = append(texts, fmt.Sprintf("Design approval opened work on %s.", heard.issue.Tree))
			sent.says = true
		}
		sent.rewritten = sent.rewritten || !sameOpening(heard.opening, heard.listener.opening)
		for _, source := range sources {
			news.Tree, news.Items = source, bySource[source]
			texts = append(texts, workflow.RenderNews(news))
			sent.says = true
		}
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
	if !heard.told.OpeningOwed {
		return nil
	}
	listener := heard.listener
	generation, treeGeneration := newsRun(listener.audience, heard.issue, heard.tree.root)
	return &record.DeliveryOpening{Issue: listener.issue, Audience: listener.audience, Agent: listener.agent, Seq: heard.told.Opening,
		Generation: generation, TreeGeneration: treeGeneration}
}

// sameOpening says whether two openings a delivery carries, each nil for none, are the same: the
// same audience told the same opening, opened or closed, so a send that says it as carried writes
// the news back unchanged.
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
	facts, err := record.TreeNewsFacts(ctx, records, tx, steps, root)
	if err != nil {
		return nil, err
	}
	trees[root] = &newsTree{root: *issue, facts: facts, claims: record.NewNewsClaims(*issue, &facts)}
	return trees[root], nil
}

func approvedItemStands(item record.DeliveryNewsItem, approvals map[record.DesignStep]record.NewsApproval, told record.DesignTold) bool {
	approval := approvals[item.Step]
	if approval.Version != item.To || approval.Artifact != item.Artifact || approval.Version <= 0 {
		return false
	}
	took, known := told.Took(item.Step)
	return !known || took < item.To
}

// rekeyed is a carried item as this send reads it against its audience's told row now: its earlier
// version (From) is the version the row holds of its step, whenever the two differ, so the send
// names the pair from what the audience took now. The row can have come to know a version since
// the item was rendered (a reconcile filled it from the review history), or another delivery's
// credit since can have told part of the news, or a credit the item was rendered against can have
// been given back, which leaves the row below the From it carried: told as carried, that item would
// leave the news of the pair before it untold, and its credit, counted from a version the row does
// not hold, would reach nothing (the SQL function design_news_known). An item whose re-keyed pair
// has no change set recorded yet is dropped and its tree's reconcile queued (carriedChange,
// readNewsAtSend). A row that knows no version of the step leaves the item with none, which is
// told as its unread review history says, or dropped until that history is recorded. An item whose
// From is already the row's is returned as carried, the same value under the same pointer, which is
// what says the send kept it unchanged.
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

// inRun is item marked with the run the send renders it in (newsRun): generation, the run of the
// item's audience on its issue, and treeGeneration, the run of the tree the issue stands in
// (record.DeliveryNewsItem.Generation and TreeGeneration), as the transaction reads them. The
// credit of the prompt that carries it counts only while the record still holds that run (the SQL
// function design_news_current), so a send after a clear of a generation marks the item with the
// next run, and tells that run what it is owed now.
func inRun(item record.DeliveryNewsItem, generation, treeGeneration uint64) record.DeliveryNewsItem {
	item.Generation, item.TreeGeneration = generation, treeGeneration
	return item
}

// newsRun is the run news told to audience on issue is rendered in, as design_news_current reads
// it back: the tree's generation of root for the tree's architect, told on its root, and the
// issue's own generation for every other audience and issue, beside the tree's generation of the
// root of the tree the issue stands in. A root's next change raises the root's own generation
// alone, so news its architect took counts on, and news its holders took of the run that ended
// counts nothing.
func newsRun(audience record.DesignAudience, issue, root record.Issue) (generation, treeGeneration uint64) {
	generation = issue.Generation
	if audience == record.AudienceArchitect && claim.IsTreeRoot(issue.Key, issue.Tree) {
		generation = issue.TreeRun()
	}
	return generation, root.TreeRun()
}

// carriedChange is what a send tells of item, a carried item as re-keyed against its told row
// (rekeyed), the item as the delivery goes on carrying it, and whether it stands. An item naming a
// pair whose change set is recorded is told with it, and lets go any unread history it carried.
// Otherwise an item carrying an unread review history is told by that history, as the start
// attached it, whatever the record has done since: readNewsRecorded's rule that a pending
// reconcile holds an unread row back is for what a start attaches, never for what a delivery
// already carries, whose re-send must not lose it. An item carrying neither is read as a start
// reads the record (change): one naming a pair not recorded does not stand, and one naming none
// stands only where its history stands unread, which it then takes on.
func (n newsRecorded) carriedChange(item record.DeliveryNewsItem) (workflow.NewsChange, record.DeliveryNewsItem, bool) {
	if pair, known := item.NewsItem().Pair(); known {
		if changes, recorded := n.changes[pair]; recorded {
			item.HistoryUnread = nil
			return workflow.NewsChange{Step: record.NewsSourceStep(item.Step), Changes: changes}, item, true
		}
	}
	if unread := item.Unread(); unread != nil {
		return workflow.NewsChange{Step: record.NewsSourceStep(item.Step), HistoryUnread: unread}, item, true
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
	source      string
	refs        []stepplan.RequirementRef
	approvals   map[record.DesignStep]record.NewsApproval
	openingOwed bool
}

// A summary must not say a worker was told a change that did not match its scope.
func (m memberDraft) told(recorded newsRecorded) workflow.NewsMember {
	standing := m.issue.Phase
	if m.phase != "" {
		standing = m.phase
	}
	member := workflow.NewsMember{Issue: m.issue.Key, Phase: standing, Role: m.role, State: m.state, Architect: m.architect}
	unchanged := len(m.owed) > 0
	for _, item := range m.owed {
		approval := m.approvals[item.Step]
		change, ok := recorded.change(item)
		unchanged = unchanged && ok && approval.Issue == m.source && change.Changes.WorkUnchanged()
		if ok && approval.Issue == m.source && approval.Affects(m.refs, change.Changes) {
			member.Items = append(member.Items, change)
		}
	}
	if len(m.owed) > 0 && len(member.Items) == 0 && !m.openingOwed {
		member.State = workflow.NewsNotConcerned
		if unchanged {
			member.State = workflow.NewsWorkUnchanged
		}
	}
	return member
}

func readTreeMembers(ctx context.Context, tx pgx.Tx, records record.Store, facts record.NewsFacts, claims *record.NewsClaims) ([]memberDraft, error) {
	members := slices.Clone(facts.Members)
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
			draft := memberDraft{memberTelling: told[key], issue: member, owed: news.Items, refs: news.Requirements,
				source: claims.Root().Key, approvals: facts.Approvals,
				openingOwed: record.ToldRow(facts.Told, member.Key, record.AudienceHolder, news.Agent).OpeningOwed}
			drafts = append(drafts, draft)
		}
	}
	return drafts, nil
}

// memberTelling is the claim's current state, not a prediction about a future prompt.
type memberTelling struct {
	state     workflow.NewsState
	architect string
	role      claim.Role
	phase     phase.Phase
}

// readMemberClaims is how each agent of a member owed news is told, by its told row, from the
// claim that holds its step as the reconcile names it (record.ReadOwedHolders): a member the root
// architect holds, in accepting, is answered by the root architect itself, and any other holder's
// claim is told as the reconcile treats it (holderTold), a child's architect that owns a member in
// accepting included, which is named with it. An agent whose holder cannot be named is told at its
// next start (record.NewsClaims.HolderOf).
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
			told[key] = memberTelling{state: workflow.NewsYouAnswer, phase: holder.Phase}
		case holder.Role == claim.RoleArchitect:
			told[key] = memberTelling{state: holderTold(holder.Run, holder.Role, holder.Entry), architect: holder.Issue.Key, phase: holder.Phase}
		default:
			told[key] = memberTelling{state: holderTold(holder.Run, holder.Role, holder.Entry), role: holder.Role, phase: holder.Phase}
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
	return workflow.NewsStopped
}

// boolOrder is 1 for true and 0 for false, to order by a predicate.
func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// paragraphs is each non-empty text in turn, a blank line between each two: the start's own text
// and the news after it, or the news of each audience a delivery speaks to.
func paragraphs(texts ...string) string {
	said := make([]string, 0, len(texts))
	for _, text := range texts {
		if text != "" {
			said = append(said, text)
		}
	}
	return strings.Join(said, "\n\n")
}
