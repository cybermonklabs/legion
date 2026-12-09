package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// ReasonNoAdminGrant is why a collection read no rules, grants or audit log of an owner: it holds
// no admin read token of that owner, so it sent no such read. The manifest names each fact it
// could not read so.
const ReasonNoAdminGrant = "no admin grant"

// factsBatch is the most pull requests one GraphQL query reads, each under an alias of its own.
const factsBatch = 20

// The GraphQL selection of a pull request's facts: the timeline item types read, each node's
// fields by its type, and the paging every page carries. The selection is the one
// raw.ParsePullFacts reads, field for field.
const (
	timelineTypes = `itemTypes:[CONVERT_TO_DRAFT_EVENT,READY_FOR_REVIEW_EVENT,HEAD_REF_FORCE_PUSHED_EVENT,` +
		`BASE_REF_CHANGED_EVENT,ADDED_TO_STACK_EVENT,REMOVED_FROM_STACK_EVENT]`
	timelineSelection = `nodes{__typename ...on ConvertToDraftEvent{createdAt} ...on ReadyForReviewEvent{createdAt} ` +
		`...on HeadRefForcePushedEvent{createdAt beforeCommit{oid} afterCommit{oid}} ` +
		`...on BaseRefChangedEvent{createdAt previousRefName currentRefName} ` +
		`...on AddedToStackEvent{createdAt stackId stackNumber} ...on RemovedFromStackEvent{createdAt stackId stackNumber}} ` +
		`pageInfo{hasNextPage endCursor}`
	rateLimitSelection = `rateLimit{cost remaining resetAt limit}`
)

// The fact kinds the window records of a repository (raw.RawRecorded), and the audit kind of an
// owner.
const (
	kindDraft              = "draft"
	kindHead               = "head"
	kindBase               = "base"
	kindStack              = "stack"
	kindChecks             = "checks"
	kindStatuses           = "statuses"
	kindRequiredChecks     = "required-checks"
	kindReviewerPermission = "reviewer-permission"
	kindAudit              = "audit"
)

// pullFactKinds are the kinds a pull request's GraphQL facts give.
var pullFactKinds = []string{kindDraft, kindHead, kindBase, kindStack}

// readRecorded reads the recorded facts of the repository: each other pull request of the week
// with its timeline (readWeek), each pull request's GraphQL facts (readPullFacts), each head's
// check runs and statuses (readHeadResults), and, with its owner's admin read token, its rules and
// grants (readRules, readGrants); without that token the manifest names the facts those give as
// unread for want of the grant. A command that writes no raw directory (GitWants) reads none of
// them.
func (c *collection) readRecorded(ctx context.Context, r *repoReads) error {
	if c.out == "" {
		return nil
	}
	if err := c.readWeek(ctx, r); err != nil {
		return err
	}
	if err := c.readPullFacts(ctx, r); err != nil {
		return err
	}
	if err := c.readHeadResults(ctx, r); err != nil {
		return err
	}
	if _, held := c.github.admin[r.owner]; !held {
		for _, kind := range []string{kindRequiredChecks, kindReviewerPermission} {
			c.cannotReadIn(window.UnreadableInput{Repo: r.name, Kind: kind, Reason: ReasonNoAdminGrant, Detail: noAdminGrant(r.owner)})
		}
		return nil
	}
	if err := c.readRules(ctx, r); err != nil {
		return err
	}
	return c.readGrants(ctx, r)
}

// noAdminGrant is what a fact a collection read without an owner's admin read token lacks.
func noAdminGrant(owner string) string {
	return fmt.Sprintf("no admin read token of %s was given (--github-admin-token-env %s=<VARIABLE>)", owner, owner)
}

// record keeps a kind the collection read in full, which the manifest names (raw.RawRecorded).
func (c *collection) record(entry raw.RawRecorded) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recorded = append(c.recorded, entry)
}

// recordRepo keeps each of kinds as read in full for the repository over the window's span.
func (c *collection) recordRepo(r *repoReads, kinds ...string) {
	for _, kind := range kinds {
		c.record(raw.RawRecorded{Repo: r.name, Kind: kind, From: c.cfg.From.UTC(), To: c.cfg.To.UTC()})
	}
}

// recordedFacts is each kind the collection read in full, by its repository or owner and in the
// order of the kinds, as the manifest holds them.
func (c *collection) recordedFacts() []raw.RawRecorded {
	order := []string{kindDraft, kindHead, kindBase, kindStack, kindChecks, kindStatuses, kindRequiredChecks,
		kindReviewerPermission, kindAudit}
	recorded := slices.Clone(c.recorded)
	slices.SortStableFunc(recorded, func(a, b raw.RawRecorded) int {
		return cmp.Or(strings.Compare(cmp.Or(a.Repo, a.Owner), cmp.Or(b.Repo, b.Owner)),
			cmp.Compare(slices.Index(order, a.Kind), slices.Index(order, b.Kind)))
	})
	return slices.CompactFunc(recorded, func(a, b raw.RawRecorded) bool {
		return a.Repo == b.Repo && a.Owner == b.Owner && a.Kind == b.Kind && a.From.Equal(b.From) && a.To.Equal(b.To) &&
			slices.Equal(a.Families, b.Families)
	})
}

// readFailure says whether err is GitHub's refusal of one read, which the window names as an
// input it lacks, with the reason and the detail it names it by: a 404, or a refusal of any
// status but 401, which ends the collection's grant rather than one read, and but the rate
// limit's, which the reader waits out. Every other error, a stop of the budget or no answer at
// all among them, ends the collection, and a resume reads it again.
func readFailure(err error) (reason, detail string, failed bool) {
	var missing *notFound
	if errors.As(err, &missing) {
		return "http-404", cmp.Or(missing.body, "Not Found"), true
	}
	var refusal *serverRefusal
	if errors.As(err, &refusal) && refusal.status != http.StatusUnauthorized && !rateLimited(refusal) {
		return fmt.Sprintf("http-%d", refusal.status), refusal.body, true
	}
	var shape *unreadableAnswer
	if errors.As(err, &shape) {
		return "unreadable-answer", shape.what, true
	}
	return "", "", false
}

// unreadableAnswer is an answer GitHub gave whose shape is not the one its read takes: a failure
// of that one read, which the window names, as a refusal is.
type unreadableAnswer struct{ what string }

func (e *unreadableAnswer) Error() string { return e.what }

// refusalText is a refusal as a snapshot holds it: its status and what GitHub said.
func refusalText(reason, detail string) string {
	if reason == "unreadable-answer" {
		return detail
	}
	return strings.TrimPrefix(reason, "http-") + " " + detail
}

// pullsNamed names pull requests as a failure names them.
func pullsNamed(numbers []int) string {
	named := make([]string, 0, len(numbers))
	for _, number := range numbers {
		named = append(named, "#"+strconv.Itoa(number))
	}
	return strings.Join(named, ", ")
}

// factsPath is the file of a pull request's GraphQL facts.
func factsPath(repo string, number int) string {
	return rawPath(raw.RawPullFactsDir, raw.RepoDir(repo), strconv.Itoa(number)+".json")
}

// factsPage is one page of a pull request's GraphQL facts as GitHub answers it: the fields of the
// pull request on the first page, and on every page its timeline's nodes and paging.
type factsPage struct {
	IsDraft       *bool           `json:"isDraft"`
	HeadRefName   *string         `json:"headRefName"`
	BaseRefName   *string         `json:"baseRefName"`
	CreatedAt     time.Time       `json:"createdAt"`
	Stack         json.RawMessage `json:"stack"`
	TimelineItems *struct {
		Nodes      []raw.PullFactEvent `json:"nodes"`
		PageInfo   *raw.FactPageInfo   `json:"pageInfo"`
		TotalCount int                 `json:"totalCount"`
	} `json:"timelineItems"`
}

// factsRead is what the collection has read of one pull request's GraphQL facts: the first
// page, every node of the pages read, oldest first, the last page's paging and the pages read.
type factsRead struct {
	first    factsPage
	nodes    []raw.PullFactEvent
	pageInfo raw.FactPageInfo
	pages    int
}

// readPullFacts reads each pull request's GraphQL facts, at most factsBatch pull requests a query,
// each under the alias p<number>, and every further page of each one's selected timeline by its
// cursor while GitHub says it has a next page (never by its totalCount, which counts every item
// of the timeline). A pull request GitHub's answer gives no selection of, or names an error of,
// is named unread for each kind its facts give, and no file of it is written. A file the
// collection before this one wrote whole is taken and read no more. The files are written once
// every query of the repository is answered: each one names the trunk of each stack its pull
// request stood in, which the pull requests of that stack now read give.
func (c *collection) readPullFacts(ctx context.Context, r *repoReads) error {
	var asked []int
	for _, number := range r.factPulls() {
		name := factsPath(r.name, number)
		body, reused, err := c.reuse(name)
		if err != nil {
			return err
		}
		if !reused {
			asked = append(asked, number)
			continue
		}
		facts, err := raw.ParsePullFacts(body)
		if err != nil {
			return fmt.Errorf("collect: %s of the collection before this one: %w", name, err)
		}
		r.facts[number] = facts
	}
	read := map[int]*factsRead{}
	for start := 0; start < len(asked); start += factsBatch {
		if err := c.readFactsBatch(ctx, r, asked[start:min(start+factsBatch, len(asked))], read); err != nil {
			return err
		}
	}
	trunks := map[int]string{}
	trunk := func(stack json.RawMessage) {
		var current raw.StackRead
		if len(stack) > 0 && string(stack) != "null" && json.Unmarshal(stack, &current) == nil && current.Number > 0 &&
			current.BaseRefName != "" {
			if _, held := trunks[current.Number]; !held {
				trunks[current.Number] = current.BaseRefName
			}
		}
	}
	for _, number := range slices.Sorted(maps.Keys(r.facts)) {
		trunk(r.facts[number].Stack)
	}
	for _, number := range asked {
		if got := read[number]; got != nil {
			trunk(got.first.Stack)
		}
	}
	for _, number := range asked {
		got := read[number]
		if got == nil {
			continue
		}
		facts := got.facts(trunks)
		content, err := json.Marshal(facts)
		if err != nil {
			return fmt.Errorf("collect: encode the facts of %s#%d: %w", r.name, number, err)
		}
		if _, err := raw.ParsePullFacts(content); err != nil {
			c.cannotReadPull(r, number, "unreadable-answer", "GitHub's GraphQL facts of it: "+err.Error())
			continue
		}
		if err := c.put(factsPath(r.name, number), content); err != nil {
			return err
		}
		r.facts[number] = facts
	}
	c.recordRepo(r, pullFactKinds...)
	return nil
}

// facts is the file of the pull request's facts: its first page's fields, every node, the last
// page's paging, complete, since a read with a page it could not read is no read, and the trunk
// of each stack its timeline names beside the one it stands in now, or why none was read.
func (f *factsRead) facts(trunks map[int]string) raw.RawPullFacts {
	complete := true
	current := 0
	var now raw.StackRead
	if string(f.first.Stack) != "null" && json.Unmarshal(f.first.Stack, &now) == nil {
		current = now.Number
	}
	var stacks []raw.StackRead
	for _, node := range f.nodes {
		if (node.Type != "AddedToStackEvent" && node.Type != "RemovedFromStackEvent") || node.StackNumber == current ||
			slices.ContainsFunc(stacks, func(held raw.StackRead) bool { return held.Number == node.StackNumber }) {
			continue
		}
		stack := raw.StackRead{Number: node.StackNumber, BaseRefName: trunks[node.StackNumber]}
		if stack.BaseRefName == "" {
			stack.Refusal = fmt.Sprintf("no pull request read stands in stack %d now, so its trunk was not read", node.StackNumber)
		}
		stacks = append(stacks, stack)
	}
	slices.SortFunc(stacks, func(a, b raw.StackRead) int { return cmp.Compare(a.Number, b.Number) })
	pageInfo := f.pageInfo
	return raw.RawPullFacts{
		IsDraft: f.first.IsDraft, HeadRefName: f.first.HeadRefName, BaseRefName: f.first.BaseRefName,
		CreatedAt: f.first.CreatedAt.UTC(), Stack: f.first.Stack,
		TimelineItems: &raw.PullFactTimeline{Nodes: orEmpty(f.nodes), PageInfo: &pageInfo, TotalCount: f.first.TimelineItems.TotalCount},
		Complete:      &complete, Stacks: stacks,
	}
}

// readFactsBatch reads the first page of each of numbers' facts in one query, then each further
// page of the timelines that have one, all of them in one query a round, into read.
func (c *collection) readFactsBatch(ctx context.Context, r *repoReads, numbers []int, read map[int]*factsRead) error {
	owner, name, _ := strings.Cut(r.name, "/")
	var aliases strings.Builder
	for _, number := range numbers {
		fmt.Fprintf(&aliases, ` p%d:pullRequest(number:%d){isDraft headRefName baseRefName createdAt stack{number baseRefName} `+
			`timelineItems(first:%d,%s){%s totalCount}}`, number, number, pageSize, timelineTypes, timelineSelection)
	}
	document := `query($owner:String!,$name:String!){` + rateLimitSelection + ` repository(owner:$owner,name:$name){` +
		aliases.String() + `}}`
	answered, err := c.queryPulls(ctx, r, document, map[string]any{"owner": owner, "name": name}, numbers)
	if err != nil {
		return err
	}
	pending := map[int]string{}
	for _, number := range numbers {
		selection, held := answered[number]
		if !held {
			continue
		}
		var page factsPage
		if err := json.Unmarshal(selection, &page); err != nil || page.IsDraft == nil || page.HeadRefName == nil ||
			page.BaseRefName == nil || page.Stack == nil || page.TimelineItems == nil || page.TimelineItems.Nodes == nil ||
			page.TimelineItems.PageInfo == nil || page.TimelineItems.PageInfo.HasNextPage == nil {
			c.cannotReadPull(r, number, "unreadable-answer", "GitHub's GraphQL answer lacks a field its selection names")
			continue
		}
		got := &factsRead{first: page, nodes: page.TimelineItems.Nodes, pageInfo: *page.TimelineItems.PageInfo, pages: 1}
		read[number] = got
		if *got.pageInfo.HasNextPage {
			pending[number] = got.pageInfo.EndCursor
		}
	}
	for len(pending) > 0 {
		rounds := slices.Sorted(maps.Keys(pending))
		variables := map[string]any{"owner": owner, "name": name}
		var declared, selected strings.Builder
		for _, number := range rounds {
			if read[number].pages == pageLimit {
				delete(pending, number)
				delete(read, number)
				c.cannotReadPull(r, number, "page-limit", fmt.Sprintf("its timeline runs past %d pages", pageLimit))
				continue
			}
			variables["c"+strconv.Itoa(number)] = pending[number]
			fmt.Fprintf(&declared, `,$c%d:String!`, number)
			fmt.Fprintf(&selected, ` p%d:pullRequest(number:%d){timelineItems(first:%d,after:$c%d,%s){%s}}`,
				number, number, pageSize, number, timelineTypes, timelineSelection)
		}
		if len(pending) == 0 {
			break
		}
		rounds = slices.Sorted(maps.Keys(pending))
		document := `query($owner:String!,$name:String!` + declared.String() + `){` + rateLimitSelection +
			` repository(owner:$owner,name:$name){` + selected.String() + `}}`
		answered, err := c.queryPulls(ctx, r, document, variables, rounds)
		if err != nil {
			return err
		}
		for _, number := range rounds {
			delete(pending, number)
			selection, held := answered[number]
			if !held {
				delete(read, number)
				continue
			}
			var page factsPage
			if err := json.Unmarshal(selection, &page); err != nil || page.TimelineItems == nil || page.TimelineItems.Nodes == nil ||
				page.TimelineItems.PageInfo == nil || page.TimelineItems.PageInfo.HasNextPage == nil {
				delete(read, number)
				c.cannotReadPull(r, number, "unreadable-answer", "GitHub's GraphQL answer lacks a field its selection names")
				continue
			}
			got := read[number]
			got.nodes = append(got.nodes, page.TimelineItems.Nodes...)
			got.pageInfo, got.pages = *page.TimelineItems.PageInfo, got.pages+1
			if *got.pageInfo.HasNextPage {
				pending[number] = got.pageInfo.EndCursor
			}
		}
	}
	return nil
}

// queryPulls sends one query of the repository's pull requests numbers, each under its alias
// p<number>, and answers the selection GitHub gave of each. A pull request the answer gives no
// selection of is named unread with the error the answer names of its alias; an answer with an
// error it names of no alias, or with no data, names every pull request of the query unread, so
// that no part of a failed answer stands as a read.
func (c *collection) queryPulls(ctx context.Context, r *repoReads, document string, variables map[string]any, numbers []int) (
	map[int]json.RawMessage, error,
) {
	for _, number := range numbers {
		c.triedPull(r, number)
	}
	answer, err := c.github.query(ctx, r.owner, document, variables)
	if reason, detail, failed := readFailure(err); failed {
		for _, number := range numbers {
			c.cannotReadPull(r, number, reason, detail)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("collect: the GraphQL facts of %s: %w", r.name, err)
	}
	aliases := map[string]int{}
	for _, number := range numbers {
		aliases["p"+strconv.Itoa(number)] = number
	}
	placed := map[int][]string{}
	var whole []string
	if answer.HasErrors && len(answer.Errors) == 0 {
		whole = append(whole, "the answer holds an errors member without a named alias failure")
	}
	for _, failed := range answer.Errors {
		alias, named := failed.alias()
		selectionIsNull := false
		if answer.Data != nil {
			selection, present := answer.Data.Repository[alias]
			selectionIsNull = present && (selection == nil || string(*selection) == "null")
		}
		if number, ours := aliases[alias]; named && ours && selectionIsNull {
			placed[number] = append(placed[number], failed.String())
		} else {
			whole = append(whole, failed.String())
		}
	}
	if answer.Data == nil || answer.Data.Repository == nil {
		whole = append(whole, "the answer holds no data of the repository")
	}
	if len(whole) > 0 {
		for _, number := range numbers {
			c.cannotReadPull(r, number, "graphql-error", "GitHub's GraphQL answer: "+strings.Join(whole, "; "))
		}
		return nil, nil
	}
	answered := map[int]json.RawMessage{}
	for _, number := range numbers {
		selection := answer.Data.Repository["p"+strconv.Itoa(number)]
		switch {
		case len(placed[number]) > 0:
			c.cannotReadPull(r, number, "graphql-error", "GitHub's GraphQL answer: "+strings.Join(placed[number], "; "))
		case selection == nil || string(*selection) == "null":
			c.cannotReadPull(r, number, "graphql-error", "GitHub's GraphQL answer gives no selection of it")
		default:
			answered[number] = *selection
		}
	}
	return answered, nil
}

// cannotReadPull names each kind a pull request's GraphQL facts give unread, for the reason.
func (c *collection) cannotReadPull(r *repoReads, number int, reason, detail string) {
	for _, kind := range pullFactKinds {
		c.cannotReadIn(window.UnreadableInput{Repo: r.name, Kind: kind, Subject: "#" + strconv.Itoa(number), Reason: reason,
			Detail: detail})
	}
}

// triedPull is tried of each kind a pull request's GraphQL facts give.
func (c *collection) triedPull(r *repoReads, number int) {
	for _, kind := range pullFactKinds {
		c.triedIn(window.UnreadableInput{Repo: r.name, Kind: kind, Subject: "#" + strconv.Itoa(number)})
	}
}

// readHeadResults reads the check runs and the commit statuses of each head of the repository's
// pull requests (headsOf), every page, into checks/<owner>__<repo>/<sha>.jsonl and
// statuses/<owner>__<repo>/<sha>.jsonl, one page a line: an empty list is a read. A head GitHub
// refuses is named unread with its repository, the pull requests it is a head of and its sha, and
// the other heads are read on; a file the collection before this one wrote whole is taken.
func (c *collection) readHeadResults(ctx context.Context, r *repoReads) error {
	heads := c.headsOf(r)
	for _, sha := range slices.Sorted(maps.Keys(heads)) {
		for _, kind := range []string{kindChecks, kindStatuses} {
			if err := c.readHeadResult(ctx, r, sha, heads[sha], kind); err != nil {
				return err
			}
		}
	}
	c.recordRepo(r, kindChecks, kindStatuses)
	return nil
}

// headsOf is each head of the repository's pull requests, with the pull requests it is a head of:
// each commit and force push of a pull request's timeline, the commit each force push of its
// GraphQL facts leaves it on, the head it stands on now, and each head a read of its merge state
// names.
func (c *collection) headsOf(r *repoReads) map[string][]int {
	heads := map[string][]int{}
	add := func(sha string, number int) {
		if raw.IsCommitSHA(sha) && !slices.Contains(heads[sha], number) {
			heads[sha] = append(heads[sha], number)
		}
	}
	for _, number := range r.factPulls() {
		for _, event := range r.timelines[number] {
			if event.Kind == raw.EventCommitted || event.Kind == raw.EventForcePushed {
				add(event.Commit, number)
			}
		}
		add(r.pulls[number].HeadSHA, number)
		if facts, held := r.facts[number]; held && facts.TimelineItems != nil {
			for _, node := range facts.TimelineItems.Nodes {
				if node.Type == "HeadRefForcePushedEvent" && node.AfterCommit != nil {
					add(node.AfterCommit.OID, number)
				}
			}
		}
		for _, read := range r.reads {
			if read.number == number {
				add(read.headSHA, number)
				add(read.recordedHead, number)
			}
		}
	}
	return heads
}

// readHeadResult reads one head's check runs or statuses, every page, and writes the file of them.
func (c *collection) readHeadResult(ctx context.Context, r *repoReads, sha string, pulls []int, kind string) error {
	dir, route := raw.RawChecksDir, "check-runs"
	query := url.Values{"per_page": {strconv.Itoa(pageSize)}}
	if kind == kindStatuses {
		dir, route = raw.RawStatusesDir, "statuses"
	} else {
		// GitHub's listing gives the latest run of each name alone unless asked for all of them,
		// and a run a later attempt replaced is history the window holds.
		query.Set("filter", "all")
	}
	name := rawPath(dir, raw.RepoDir(r.name), sha+".jsonl")
	if _, reused, err := c.reuseLines(name); err != nil || reused {
		return err
	}
	first := c.repository(r.name).JoinPath("commits", sha, route)
	first.RawQuery = query.Encode()
	scope := window.UnreadableInput{Repo: r.name, Kind: kind, Subject: sha}
	c.triedIn(scope)
	pages, err := c.github.pages(ctx, r.owner, first)
	if reason, detail, failed := readFailure(err); failed {
		scope.Reason, scope.Detail = reason, "the head of "+pullsNamed(pulls)+": "+detail
		c.cannotReadIn(scope)
		return nil
	}
	if err != nil {
		return fmt.Errorf("collect: the %s of %s %s: %w", route, r.name, sha, err)
	}
	lines := make([]json.RawMessage, 0, len(pages))
	for _, page := range pages {
		line, err := keptHeadPage(kind, page)
		if err != nil {
			scope.Reason, scope.Detail = "unreadable-answer", "the head of "+pullsNamed(pulls)+": "+err.Error()
			c.cannotReadIn(scope)
			return nil
		}
		lines = append(lines, line)
	}
	return c.putLines(name, lines, true)
}

// keptHeadPage is one page of a head's check runs or statuses with the members the window reads
// and no others, each null GitHub gave kept null: of a check run its id, name, App id and slug,
// head, status, conclusion, start and completion, and of a status its context, state and
// creation. It refuses a page its parser refuses.
func keptHeadPage(kind string, page []byte) (json.RawMessage, error) {
	if kind == kindStatuses {
		var listed []struct {
			Context string          `json:"context"`
			State   string          `json:"state"`
			Created json.RawMessage `json:"created_at"`
		}
		if err := json.Unmarshal(page, &listed); err != nil || listed == nil {
			return nil, errors.New("a page of its statuses is no JSON array")
		}
		kept, err := json.Marshal(listed)
		if err != nil {
			return nil, err
		}
		if _, err := raw.ParseStatuses(kept); err != nil {
			return nil, err
		}
		return kept, nil
	}
	var listed struct {
		Total *int `json:"total_count"`
		Runs  []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			App  *struct {
				ID   int64  `json:"id"`
				Slug string `json:"slug"`
			} `json:"app"`
			Head       string          `json:"head_sha"`
			Status     string          `json:"status"`
			Conclusion json.RawMessage `json:"conclusion"`
			Started    json.RawMessage `json:"started_at"`
			Completed  json.RawMessage `json:"completed_at"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(page, &listed); err != nil {
		return nil, fmt.Errorf("a page of its check runs is no JSON object: %w", err)
	}
	kept, err := json.Marshal(listed)
	if err != nil {
		return nil, err
	}
	if _, err := raw.ParseCheckRuns(kept); err != nil {
		return nil, err
	}
	return kept, nil
}
