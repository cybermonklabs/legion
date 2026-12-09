package raw

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// buildRecordedFacts adds only facts whose own input exists. The manifest's
// coverage is a claim about a collection, never a substitute for its files.
func buildRecordedFacts(name string, r *rawRepoData, wr *window.Repository, data *rawDirData, renames repoRenames) error {
	owner, _, _ := strings.Cut(name, "/")
	entries, auditHeld := data.audit[owner]
	manifest := data.manifest
	if len(r.pullFacts) == 0 && len(r.checkRuns) == 0 && len(r.statuses) == 0 && r.rules == nil && r.grants == nil &&
		!slices.ContainsFunc(manifest.Unread, func(unread window.UnreadableInput) bool { return window.IsFactKind(unread.Kind) }) {
		return nil
	}
	end := manifest.To.Add(time.Duration(manifest.After))
	available := func(kind string) bool {
		switch kind {
		case window.FactDraft, window.FactHead, window.FactBase, window.FactStack:
			return len(r.pullFacts) > 0
		case window.FactChecks:
			return len(r.checkRuns) > 0
		case window.FactStatuses:
			return len(r.statuses) > 0
		case window.FactRequiredChecks:
			return r.rules != nil && auditHeld
		case window.FactReviewerPermission:
			return r.grants != nil && auditHeld
		}
		return false
	}
	for _, record := range manifest.Recorded {
		if !window.IsFactKind(record.Kind) || !available(record.Kind) || !recordFor(record.Repo, record.Owner, name, owner, renames) {
			continue
		}
		to := record.To
		if record.Kind == window.FactRequiredChecks && r.rules.ReadAt.Before(to) {
			to = r.rules.ReadAt
		}
		if record.Kind == window.FactReviewerPermission && r.grants.ReadAt.Before(to) {
			to = r.grants.ReadAt
		}
		wr.RecordedFacts = append(wr.RecordedFacts, window.RecordedFact{Kind: record.Kind, From: record.From.UTC(), To: to.UTC()})
	}
	for i := range wr.PullRequests {
		pull := &wr.PullRequests[i]
		if facts, held := r.pullFacts[pull.Number]; held {
			buildPullFacts(pull, facts, wr, end)
		} else if len(r.pullFacts) > 0 {
			for _, kind := range window.PullFactKinds() {
				wr.UnreadSpans = append(wr.UnreadSpans, window.UnreadSpan{Kind: kind, Subject: "#" + strconv.Itoa(pull.Number), Why: "pull facts were not read"})
			}
		}
		seen := make(map[string]bool)
		for _, head := range pull.Heads {
			if seen[head.SHA] {
				continue
			}
			seen[head.SHA] = true
			if runs, held := r.checkRuns[head.SHA]; held {
				pull.CheckRuns = append(pull.CheckRuns, runs...)
			} else if len(r.checkRuns) > 0 {
				unreadHead(wr, pull, head.SHA, window.UnreadSpan{Kind: window.FactChecks, Why: "check runs of head " + head.SHA + " were not read"}, end)
			}
			if statuses, held := r.statuses[head.SHA]; held {
				pull.Statuses = append(pull.Statuses, statuses...)
			} else if len(r.statuses) > 0 {
				unreadHead(wr, pull, head.SHA, window.UnreadSpan{Kind: window.FactStatuses, Why: "statuses of head " + head.SHA + " were not read"}, end)
			}
		}
		slices.SortStableFunc(pull.CheckRuns, func(a, b window.HeadCheckRun) int {
			return cmp.Or(strings.Compare(a.Head, b.Head), cmp.Compare(a.ID, b.ID), strings.Compare(a.Name, b.Name))
		})
		slices.SortStableFunc(pull.Statuses, func(a, b window.HeadStatus) int {
			return cmp.Or(a.At.Compare(b.At), strings.Compare(a.Head, b.Head), strings.Compare(a.Context, b.Context), strings.Compare(a.State, b.State))
		})
	}
	if r.rules != nil && auditHeld {
		if err := buildRequiredFacts(name, owner, r.rules, wr, manifest, entries); err != nil {
			return err
		}
	}
	if r.grants != nil && auditHeld {
		if err := buildPermissionFacts(name, owner, r.grants, wr, manifest, entries); err != nil {
			return err
		}
	}
	for _, unread := range manifest.Unread {
		if !window.IsFactKind(unread.Kind) {
			continue
		}
		repo, failedOwner, subject := unreadScope(unread)
		if !recordFor(repo, failedOwner, name, owner, renames) {
			continue
		}
		why := unread.Reason
		if unread.Detail != "" {
			why += ": " + unread.Detail
		}
		if (unread.Kind == window.FactChecks || unread.Kind == window.FactStatuses || unread.Kind == window.FactHead) && IsCommitSHA(subject) {
			found := false
			for i := range wr.PullRequests {
				found = unreadHead(wr, &wr.PullRequests[i], subject, window.UnreadSpan{Kind: unread.Kind, Why: why, From: unread.From, To: unread.To}, end) || found
			}
			if !found {
				wr.UnreadSpans = append(wr.UnreadSpans, window.UnreadSpan{Kind: unread.Kind, From: unread.From, To: unread.To, Why: "unplaced head " + subject + ": " + why})
			}
		} else {
			wr.UnreadSpans = append(wr.UnreadSpans, window.UnreadSpan{Kind: unread.Kind, Subject: subject, From: unread.From, To: unread.To, Why: why})
		}
	}
	slices.SortFunc(wr.RecordedFacts, func(a, b window.RecordedFact) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), a.From.Compare(b.From), a.To.Compare(b.To))
	})
	wr.RecordedFacts = slices.Compact(wr.RecordedFacts)
	slices.SortFunc(wr.UnreadSpans, func(a, b window.UnreadSpan) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Subject, b.Subject), a.From.Compare(b.From), a.To.Compare(b.To), strings.Compare(a.Why, b.Why))
	})
	wr.UnreadSpans = slices.Compact(wr.UnreadSpans)
	return wr.CheckRecordedFacts()
}

// recordFor says whether a manifest entry of repo, or of owner, is one of repository name's, whose
// owner is nameOwner, under the window's renames.
func recordFor(repo, owner, name, nameOwner string, renames repoRenames) bool {
	return (repo != "" && renames.key(repo) == strings.ToLower(name)) || (owner != "" && owner == nameOwner)
}

// unreadScope extracts an explicit scope or the repository prefix of an older
// subject. The caller interprets a head SHA according to the fact kind.
func unreadScope(unread window.UnreadableInput) (repo, owner, subject string) {
	repo, owner, subject = unread.Repo, unread.Owner, unread.Subject
	if repo != "" || owner != "" {
		return
	}
	prefix := subject
	index := strings.IndexAny(subject, "#:@")
	if index >= 0 {
		prefix = subject[:index]
	}
	if !IsRepositoryName(prefix) {
		return
	}
	repo = prefix
	if index < 0 {
		subject = ""
	} else if subject[index] == '#' {
		subject = subject[index:]
	} else {
		subject = subject[index+1:]
	}
	return
}

// unreadHead maps a failed head read onto each interval that head stood on.
func unreadHead(repo *window.Repository, pull *window.PullRequest, head string, failure window.UnreadSpan, end time.Time) (found bool) {
	for i, pushed := range pull.Heads {
		if pushed.SHA != head {
			continue
		}
		found = true
		from, to := pushed.At, end
		if i+1 < len(pull.Heads) && pull.Heads[i+1].At.Before(to) {
			to = pull.Heads[i+1].At
		}
		if !failure.From.IsZero() && failure.From.After(from) {
			from = failure.From
		}
		if !failure.To.IsZero() && failure.To.Before(to) {
			to = failure.To
		}
		if from.Before(to) {
			span := failure
			span.Subject, span.From, span.To = "#"+strconv.Itoa(pull.Number), from, to
			repo.UnreadSpans = append(repo.UnreadSpans, span)
		}
	}
	return found
}

func buildPullFacts(pull *window.PullRequest, facts RawPullFacts, repo *window.Repository, end time.Time) {
	subject := "#" + strconv.Itoa(pull.Number)
	unread := func(kind, why string) {
		repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: kind, Subject: subject, Why: why})
	}
	if facts.Refusal != "" {
		for _, kind := range window.PullFactKinds() {
			unread(kind, facts.Refusal)
		}
		return
	}
	pull.HeadRef = *facts.HeadRefName
	if pull.Base == "" {
		pull.Base = *facts.BaseRefName
	}
	if pull.HeadRef == "" {
		unread(window.FactHead, "headRefName was not read")
	}
	if pull.Created.IsZero() {
		pull.Created = facts.CreatedAt.UTC()
	}
	if pull.Created.IsZero() || !*facts.Complete || *facts.TimelineItems.PageInfo.HasNextPage {
		why := "pull-facts timeline was not read in full"
		if pull.Created.IsZero() {
			why = "pull request creation time was not read"
		}
		for _, kind := range window.PullFactKinds() {
			unread(kind, why)
		}
		return
	}
	initialDraft, initialBase := *facts.IsDraft, *facts.BaseRefName
	var current StackRead
	if !isNull(facts.Stack) {
		_ = json.Unmarshal(facts.Stack, &current) // ParsePullFacts checked its shape
	}
	trunks := make(map[int]StackRead)
	for _, stack := range facts.Stacks {
		trunks[stack.Number] = stack
	}
	if current.Number > 0 {
		trunks[current.Number] = current
	}
	initialStack := current.Number
	draftFound, baseFound, stackFound := false, false, false
	for _, node := range facts.TimelineItems.Nodes {
		switch node.Type {
		case "ConvertToDraftEvent", "ReadyForReviewEvent":
			if !draftFound {
				initialDraft, draftFound = node.Type == "ReadyForReviewEvent", true
			}
		case "BaseRefChangedEvent":
			if !baseFound {
				initialBase, baseFound = node.PreviousRefName, true
			}
		case "AddedToStackEvent", "RemovedFromStackEvent":
			if !stackFound {
				initialStack, stackFound = 0, true
				if node.Type == "RemovedFromStackEvent" {
					initialStack = node.StackNumber
				}
			}
		}
	}
	pull.Drafts = []window.DraftAt{{At: pull.Created, Draft: initialDraft}}
	pull.Bases = []window.BaseAt{{At: pull.Created, Name: initialBase}}
	pull.Stacks = []window.StackAt{{At: pull.Created, Number: initialStack, Trunk: trunks[initialStack].BaseRefName}}
	if initialBase == "" {
		unread(window.FactBase, "baseRefName was not read")
	}
	for _, node := range facts.TimelineItems.Nodes {
		switch node.Type {
		case "ConvertToDraftEvent", "ReadyForReviewEvent":
			pull.Drafts = append(pull.Drafts, window.DraftAt{At: node.CreatedAt.UTC(), Draft: node.Type == "ConvertToDraftEvent"})
		case "BaseRefChangedEvent":
			pull.Bases = append(pull.Bases, window.BaseAt{At: node.CreatedAt.UTC(), Name: node.CurrentRefName})
			if !slices.ContainsFunc(pull.BaseChanges, node.CreatedAt.Equal) {
				pull.BaseChanges = append(pull.BaseChanges, node.CreatedAt.UTC())
			}
		case "AddedToStackEvent":
			pull.Stacks = append(pull.Stacks, window.StackAt{At: node.CreatedAt.UTC(), Number: node.StackNumber, Trunk: trunks[node.StackNumber].BaseRefName})
		case "RemovedFromStackEvent":
			pull.Stacks = append(pull.Stacks, window.StackAt{At: node.CreatedAt.UTC()})
		case "HeadRefForcePushedEvent":
			if node.BeforeCommit == nil || node.AfterCommit == nil {
				unread(window.FactHead, "force-push beforeCommit or afterCommit was not read")
			}
		}
	}
	for i, step := range pull.Stacks {
		if step.Number == 0 || step.Trunk != "" {
			continue
		}
		to := end
		if i+1 < len(pull.Stacks) {
			to = pull.Stacks[i+1].At
		}
		why := fmt.Sprintf("stack %d trunk was not read", step.Number)
		if refusal := trunks[step.Number].Refusal; refusal != "" {
			why += ": " + refusal
		}
		if step.At.Before(to) {
			repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: window.FactStack, Subject: subject, From: step.At, To: to, Why: why})
		}
	}
	buildForcePushes(pull, facts.TimelineItems.Nodes)
	if len(pull.Heads) == 0 {
		unread(window.FactHead, "no pushed head was read")
	} else if pull.Created.Before(pull.Heads[0].At) {
		repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: window.FactHead, Subject: subject,
			From: pull.Created, To: pull.Heads[0].At, Why: "no head was read before the first recorded push"})
	}
	slices.SortFunc(pull.BaseChanges, time.Time.Compare)
}

// buildForcePushes replaces the REST force-push estimate with GraphQL's exact
// event, keeping git's readings of the same commit and every repeated push.
func buildForcePushes(pull *window.PullRequest, nodes []PullFactEvent) {
	readings := make(map[string]window.PRHead)
	forced := make(map[string]bool)
	var pushes []PullFactEvent
	for _, node := range nodes {
		if node.Type == "HeadRefForcePushedEvent" && node.AfterCommit != nil {
			forced[node.AfterCommit.OID] = true
			pushes = append(pushes, node)
		}
	}
	if len(pushes) == 0 {
		return
	}
	kept := pull.Heads[:0]
	for _, head := range pull.Heads {
		readings[head.SHA] = head
		if !forced[head.SHA] || (head.From == GitHeadCommit && head.At.Before(pushes[0].CreatedAt)) {
			kept = append(kept, head)
		}
	}
	pull.Heads = kept
	for _, push := range pushes {
		head, held := readings[push.AfterCommit.OID]
		if !held {
			head = window.PRHead{SHA: push.AfterCommit.OID, PathSet: -1}
		}
		head.At, head.From, head.Before = push.CreatedAt.UTC(), GitHeadForcePush, ""
		if push.BeforeCommit != nil {
			head.Before = push.BeforeCommit.OID
		}
		pull.Heads = append(pull.Heads, head)
	}
	slices.SortStableFunc(pull.Heads, func(a, b window.PRHead) int { return a.At.Compare(b.At) })
}

// auditCoverage requires every family, not just one audit page or an interval
// ending before the grants snapshot. Adjacent completed reads may cover it.
func auditCoverage(manifest RawManifest, owner string, to time.Time, families ...string) string {
	for _, family := range families {
		var spans []window.Span
		for _, record := range manifest.Recorded {
			if record.Kind == "audit" && record.Owner == owner && slices.Contains(record.Families, family) {
				spans = append(spans, window.Span{From: record.From, To: record.To})
			}
		}
		slices.SortFunc(spans, func(a, b window.Span) int { return a.From.Compare(b.From) })
		end := manifest.From
		for _, span := range spans {
			if span.From.After(end) {
				break
			}
			if span.To.After(end) {
				end = span.To
			}
		}
		if end.Before(to) {
			return "audit family " + family + " was not read over the reconstruction interval"
		}
	}
	return ""
}

func auditThrough(entries []recon.AuditEntry, to time.Time) []recon.AuditEntry {
	return entries[:sort.Search(len(entries), func(i int) bool { return entries[i].At.After(to) })]
}

func buildPermissionFacts(name, owner string, facts *GrantsFacts, repo *window.Repository, manifest RawManifest, entries []recon.AuditEntry) error {
	in := facts.Input
	in.Repository, in.From, in.To = name, manifest.From.UTC(), facts.ReadAt.UTC()
	in.Audit = auditThrough(entries, in.To)
	for _, pull := range repo.PullRequests {
		for _, review := range pull.Reviews {
			if review.Actor != "" {
				in.Logins = append(in.Logins, review.Actor)
			}
		}
	}
	slices.Sort(in.Logins)
	in.Logins = slices.Compact(in.Logins)
	coverage := auditCoverage(manifest, owner, in.To, "repo", "team", "org", "integration_installation")
	humanRefusal := permissionRefusal(facts.Unread, "")
	botRefusal := permissionRefusal(facts.Unread, "[bot]")
	var readable []string
	for _, login := range in.Logins {
		why := humanRefusal
		if strings.HasSuffix(login, "[bot]") {
			why = botRefusal
		}
		why = cmp.Or(coverage, why)
		if why != "" {
			repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: window.FactReviewerPermission, Subject: login, From: in.From, To: in.To, Why: why})
		} else {
			readable = append(readable, login)
		}
	}
	in.Logins = readable
	result, err := recon.Permission(in)
	if err != nil {
		return fmt.Errorf("grants/%s.json: %w", RepoDir(name), err)
	}
	for _, span := range result.Spans {
		repo.Permissions = append(repo.Permissions, window.PermissionSpan{Login: span.Login, From: span.From, To: span.To, Level: span.Level})
	}
	appendReconUnread(repo, window.FactReviewerPermission, result.Unread)
	return nil
}

func buildRequiredFacts(name, owner string, facts *RulesFacts, repo *window.Repository, manifest RawManifest, entries []recon.AuditEntry) error {
	branches := make(map[string]bool)
	for _, pull := range repo.PullRequests {
		if pull.Base != "" {
			branches[pull.Base] = true
		}
		for _, step := range pull.Bases {
			if step.Name != "" {
				branches[step.Name] = true
			}
		}
	}
	for _, group := range repo.MergeGroups {
		if group.Base != "" {
			branches[group.Base] = true
		}
	}
	coverage := auditCoverage(manifest, owner, facts.ReadAt, "repository_ruleset", "protected_branch")
	for _, branch := range slices.Sorted(maps.Keys(branches)) {
		contexts, held := facts.Contexts[branch]
		why := cmp.Or(coverage, facts.RulesetsRefusal, facts.OrganizationRulesetsRefusal, facts.Unread[branch])
		if !held && why == "" {
			why = "classic protection was not read"
		}
		if why != "" {
			repo.RequiredChecks = append(repo.RequiredChecks, window.RequiredChecksAt{Branch: branch, From: manifest.From})
			repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: window.FactRequiredChecks, Subject: branch, From: manifest.From, To: facts.ReadAt, Why: why})
			continue
		}
		result, err := recon.RequiredChecks(recon.RequiredChecksInput{Repository: name, RepositoryID: facts.RepositoryID, Branch: branch,
			DefaultBranch: facts.DefaultBranch, From: manifest.From, To: facts.ReadAt, Rulesets: facts.Sets,
			ClassicContexts: contexts, Audit: auditThrough(entries, facts.ReadAt)})
		if err != nil {
			return fmt.Errorf("rules/%s.json branch %s: %w", RepoDir(name), branch, err)
		}
		for _, step := range result.Steps {
			repo.RequiredChecks = append(repo.RequiredChecks, window.RequiredChecksAt{Branch: branch, From: step.From, Contexts: step.Contexts, Read: step.Read})
		}
		appendReconUnread(repo, window.FactRequiredChecks, result.Unread)
	}
	return nil
}

func appendReconUnread(repo *window.Repository, kind string, spans []recon.UnreadSpan) {
	for _, span := range spans {
		repo.UnreadSpans = append(repo.UnreadSpans, window.UnreadSpan{Kind: kind, Subject: span.Subject, From: span.From, To: span.To, Why: span.Why})
	}
}
