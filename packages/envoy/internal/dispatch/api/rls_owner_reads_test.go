package api

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// ownerReadRule is one rule of ownerReadRules: a read or write that must see what the request's
// caller cannot, so it reads through store.AsOwner on the request's own transaction, or through
// store.AsOwnerIn on what it is handed, or queues its writes in an owner section of the request's
// write phase (store.QueueAsOwner). functions are the functions ("<package directory under the
// module> <function>", a method as "<receiver type>.<name>") that may make the call for it; the
// rule holds where one of them does.
type ownerReadRule struct {
	rule      string
	functions []string
}

// ownerReadRules is the list of every caller of store.AsOwner, store.AsOwnerIn and
// store.QueueAsOwner.
var ownerReadRules = []ownerReadRule{
	{"the cycle and depth rules: the issue's ancestors", []string{"internal/dispatch/refs IssueAncestors"}},
	{"the cycle and depth rules: the issue's descendants", []string{"internal/dispatch/refs readIssueDescendantRows"}},
	{"the depth rule: the chain a parent link would make", []string{"internal/dispatch/api refuseParentTooDeep"}},
	{"the wait-path walk and writeBlockedBy's cycle walk", []string{"internal/dispatch/api assertNoWaitPath", "internal/dispatch/api writeBlockedBy"}},
	{"refuseOpenForeignChildren: the refusal reads every open foreign child", []string{"internal/dispatch/api refuseOpenForeignChildren"}},
	{"parentStatusConflictOf", []string{"internal/dispatch/api parentStatusConflictOf"}},
	{"openChildrenOfAClose", []string{"internal/dispatch/api openChildrenOfAClose"}},
	{"the status change's cascade filter", []string{"internal/dispatch/api server.planStatusChangeUnderLocks"}},
	{"the projectOf* resolvers of withinProjectScope, which answer a hidden target as a missing one", []string{
		"internal/dispatch/api server.projectOfIssue", "internal/dispatch/api issueProject", "internal/dispatch/api server.projectOfProject",
		"internal/dispatch/api server.projectOfArtifact", "internal/dispatch/api server.projectOfAsk", "internal/dispatch/api server.projectOfComment",
		"internal/dispatch/api server.projectOfMessage", "internal/dispatch/api server.projectOfCheckResult", "internal/dispatch/api checkIssueProject",
		"internal/dispatch/api projectVisibility", "internal/dispatch/api ownerProject",
	}},
	{"the session ties written inside a request", []string{"internal/dispatch/access TieSession"}},
	{"the private-projects bucket's values (envoy_private_projects) computed on an access write, settle or reconcile: each closing or private project's value and limited-members are read from every project, access list and person, hidden ones included, so a request's transaction running as dispatch_app under its caller's viewer still names every person who sees each closing or private project and every project each limited member sees", []string{
		"internal/dispatch/access BucketWrite.rewrite",
		"internal/dispatch/access Bucket.settle",
		"internal/dispatch/access ReconcilePrivateBucket",
	}},
	{"the shared Slack channel refusal: reads every closing or private project's Slack channels as the owner so a channel listed by a project the caller's viewer hides is still refused, naming that project only where the caller's viewer sees it", []string{
		"internal/dispatch/access refuseSharedSlackChannel",
	}},
	{"the reached projects written inside a request", []string{"internal/dispatch/store RecordReachedProjects"}},
	{"a group write's sweep of every access list that names the group, hidden lists included", []string{"internal/dispatch/api server.writeAccessGroup"}},
	{"a member kind change's read of every project the target member can lose", []string{"internal/dispatch/api server.putMember"}},
	{"the project a proven session acted in, recorded by the append of its event (session_projects): an event can carry a proven session other than the request's own (a restored plan version's carried plan review), whose rows the writer may not see, so the not-exists read and the insert run as the owner inside the write phase; the statement returns no row the request reads", []string{"internal/dispatch/events queueSessionProject"}},
	{"the document mark's lock discovery and revalidation: after the document passes request sight, reads only the owners of all block/approval dependents keyed by that document, acquires them with its owner in canonical lock-key order, and releases a stale attempt's locks before retrying; no dependent content or key is returned to the caller and all repair state is read fresh under the acquired owners", []string{
		"internal/dispatch/api documentMarkOwners",
	}},
	{"the delete/restore repair of the block and approval links the request role could not read: only for a viewer that does not read every row, reads the asks naming the visible document that the request-role read left out, holds their owners, and queues their rows, derived graph facts and events on their own owners in the same transaction as the request-role mark; every ask the request role reads keeps main's path, and a hidden repair never enters the handler's answer, the visible document log or the direct publish", []string{
		"internal/dispatch/docs Ledger.AsOwner", "internal/dispatch/docs Ledger.Queue", "internal/dispatch/docs write",
	}},
	{"a child's event on a parent the caller does not see (child.status on its parent, child.removed on its old parent; a hidden new parent is refused as a missing key, so child.added never reaches one): the hidden parent's bookkeeping of the caller's own write, appended as the owner, answered and published nowhere", []string{"internal/dispatch/api server.queueParentEvent", "internal/dispatch/api server.appendAsOwnerAfterWrites"}},
	{"the priority inheritance's descent: every issue under a written issue that takes its priority from it, in any project, so a write that moves what the issue passes down reaches each of them, seen or not", []string{"internal/dispatch/refs readIssueDescendantRows"}},
	{"the issue.updated a priority move appends on each issue under the written one that takes its priority from it: each such issue read as the owner, keyed by the descent from the written issue, since its payload is the record of the write (server.ownerIssueRead), with one read under the viewer of which of them it sees; and the event of a descendant the caller does not see appended as the owner, the hidden issue's bookkeeping of the caller's own write, answered and published nowhere", []string{"internal/dispatch/api server.queueInheritedPriorityEvents", "internal/dispatch/api server.appendAsOwnerAfterWrites"}},
	{"the record of an issue write: " +
		"the request's transaction reads its issue by key as the owner before and after the write. " +
		"It also counts the issue's changed edges and its new spec's reference changes as the owner. " +
		"The spec's source comes from the pending document of the issue this transaction creates. " +
		"The event log stores these reads for issue.created, issue.updated and issue.closed. " +
		"Each reader's feed masks its copy, and the write's answer keeps the writer's read. " +
		"An open viewer with no private project reuses its own reads and adds no statement", []string{
		"internal/dispatch/api server.ownerIssueRead", "internal/dispatch/api issueEdgeChanges", "internal/dispatch/docs countVersionChanges",
	}},
	{"the p0 checks' read of the priority an issue resolves to: the walk reads the chain whole, as the walks that decide whether a write makes work P0 do, so a new child under a public child of a private P0 root still needs p0; a key whose project the caller does not see answers as a missing one, and a refusal names no more than it names on main", []string{"internal/dispatch/api readIssuePriorityStanding"}},
	{"a session's sight of an issue's project, judged in a message's transaction where the session is known only there, a person's reply inheriting its thread's session target: the session's ties and the listener record, read as the server and never under the writer's row security (403 SESSION_OUTSIDE_PROJECT)", []string{"internal/dispatch/api server.refuseSessionOutsideProjectIn"}},
	{"the graph node of a session the caller's own write names (a follower, a message's or a mention's recipient), which the caller may not see while a project is private: bookkeeping of the caller's write, answered and published nowhere", []string{
		"internal/dispatch/asks Follow",
		"internal/dispatch/api server.appendEventStating",
	}},
	{"the reference rows a write derives from its own text - its citations' insert and delete, their stamp with its event, their excerpts recorded by the record rule with the document's excerpt freshness (reference_excerpt_freshness) the record reads and moves and the document's owed row (reference_excerpt_owed) the record deletes, the owe of the document's excerpts whole (its owed row, with its pg_notify where the document holds a mention row), and their excerpt clear (the lock of the document's mention rows in key order, then their owe with its pg_notify) - written as the owner inside the request's transaction, since refs' policy passes a row only where the viewer sees both ends: a write never fails because of what its text cites, and a citation edited out leaves no row behind for the cited object's viewers; no row a statement returns is read, and the writer reads its references, the document's freshness and its owed row (refs.ExcerptsMoved) through the policies", []string{
		"internal/dispatch/refs Replacement.queue", "internal/dispatch/refs queueStamp", "internal/dispatch/refs QueueRecordExcerpts", "internal/dispatch/refs OweExcerpts", "internal/dispatch/refs ClearExcerpts",
	}},
	{"the bare-key existence read of a write's text (refs.Reader.Issues -> resolveIssueExistenceAsOwner): read as the owner on every path so a bare issue key derives the same reference rows on a request transaction as on ReindexOwed and RebuildAll, matching the dispatch:// form; CountedChanges stays under the request role and refs' policy hides any row whose far end the viewer cannot see, so the write's answer and later reads are identical for a hidden key and a nonexistent key", []string{"internal/dispatch/refs resolveIssueExistenceAsOwner"}},
	{"the tuples of a block's mentions and pointers a write derives from its own text (graphstore.UncausedTuple.Cited), asserted or retracted, appended as the owner in a statement of their own inside the request's write phase, the write's other facts staying under the request role, since graph_tuples' policy refuses a tuple to a node the writer does not see or no row holds; and the retraction of a stale document's links its version no longer holds (graphstore.UnheldLinks), which reads them itself in the statement that retracts them; neither returns a row the request reads", []string{"internal/dispatch/graphstore queueAppend"}},
	{"a graph node's insert or project fill locks its existing dependent item blocks and repairs only the copied projects of its existing tuples and item-block nodes as the owner even on the all-public fast path: a far end or orphaned item block may be hidden from the node's writer, and no row or count reaches the request", []string{
		"internal/dispatch/graphstore queueScopedGraphNodesLock", "internal/dispatch/graphstore queueTupleProjectRepair", "internal/dispatch/graphstore FillScopes",
	}},
	{"the facts a write states of the party it is made in the name of (graphstore.UncausedTuple.ToActor), written as the owner inside the request's write phase, the write's other facts and its rows staying under the request role: the person who answered an ask a settle writes, that person's node, written, stated and moved onto the settle's cause, and the answered_by and decided_by tuples to them, asserted or retracted, since an answer is given in its person's name, who need not be the writer - the approval carry answers an open approval request in its approver's name inside the upload of whoever restored the approved text; and the session the route's actor check accepted, which a shared-token request names in its body and no viewer but its own sees while a project is private (access.SessionClause): its node and its owner's where a credential proved one, the authored_by and alias_of of what its write makes (graphstore.PlanAuthored, graphstore.QueueAuthored), and its follow of an ask it writes in, its node and its followed_by, asserted or retracted (asks' followsAsActor); a typed block's recorded session author, proved by docs.blockAuthors, has only its exact session/person nodes and authored_by, decided_by and alias_of facts marked by refs' typed plans, including the session node of a retained decision that appends no new decided_by tuple; graph_nodes' and graph_tuples' policies refuse a party the writer does not see; the ends are the row the same transaction writes and its accepted actor, trusted recorded block author or the person of the answer the settle writes or of the one its node holds, and no statement returns a row the request reads", []string{
		"internal/dispatch/graphstore QueueNodes", "internal/dispatch/graphstore queueAppend", "internal/dispatch/graphstore QueueAuthored",
		"internal/dispatch/asks queueActorFollowerNode", "internal/dispatch/asks queueFollowedBy",
	}},
	{"the record of the session a delivery attempt's stored row names, written as the owner inside the request's write phase, as a fact of the party a write is made in the name of is (graphstore.UncausedTuple.ToActor): the node of the session a settle of the caller's own send reached (graphstore.QueueReached), and, for an answer that flips an attempt to sent, the node of the session that attempt names and the delivered_to from the item it carried to that session (api's queueAnsweredDelivery); the session is the one the stored attempt names, never one the caller's body names; while a project is private a session nothing ties to a project is seen by no viewer but its own (access.SessionClause), so graph_nodes' policy refused its node to the request that reached it and to its own answer under the shared token, and graph_tuples' policy the delivered_to; neither statement returns a row the request reads", []string{
		"internal/dispatch/graphstore QueueSessionRecorded", "internal/dispatch/api queueAnsweredDelivery",
	}},
	{"the stored title of the one session the listener says a role publish reached (server.storedSessionTitle), keyed by sendOutcome.reached rather than any session the caller's body names: session_titles' policy may hide it from the writer, but the attempt's stored message.delivery receipt records the actual reached session's title; every reader's event feed or live socket masks a hidden session's id and title through hiddenDeliverySessions and deliverymask.MaskPayload, while all viewer-only title reads stay under the request role", []string{
		"internal/dispatch/api server.storedSessionTitle",
	}},
	{"the membership of a session group of the session the route's actor check accepted, which puts itself in a group or takes itself out (delivery's insertMembers and deleteMembers): its own record of its own write, whose ends are that session and the group the same transaction writes, written as the owner, since delivery_session_group_members' policy refuses a session no viewer but its own sees while a project is private (access.SessionClause); every other member the request names is written under the request role and refused where the caller does not see it; a session group belongs to no project, so no group is hidden from the writer; the groups a request reads are unchanged, and neither statement returns a row the request reads", []string{
		"internal/dispatch/delivery insertMembers", "internal/dispatch/delivery deleteMembers",
	}},
	{"the read of that one membership where a group write decides on it (delivery's holdsActor and refuseHeldSessions): whether the group the write edits holds the session the route's actor check accepted, which says what a removal takes out, whether the edit leaves the group empty and what an add changes, and whether another group holds that session, which refuses its add 409 SESSION_IN_GROUP before the members' primary key would; the policy hides that membership from its own request while a project is private, so without the read a session could not take itself out of a group or rename a group that holds only itself, and its add to a second group answered 500; it reads rows of the actor's own session alone, every other member is read under the request role, and the group the write answers is read under the request role", []string{
		"internal/dispatch/delivery holdsActor", "internal/dispatch/delivery refuseHeldSessions",
	}},
	{"the title of the session the route's actor check accepted, where a group write's title rule decides on it (delivery's actorTitle): the rule refuses a group name that is the title of a session the population names outside the group, and session_titles' policy hides that session's own title from its own request while a project is private (access.SessionClause), so without the read the session could take itself out of a group named its title, or name a group it is not in by its title, and answer 2xx where every project public answers 409 SESSION_GROUP_NAME_IS_SESSION_TITLE; it reads that one session's row, keyed by the actor's id alone, and the population and every other session's title are read under the request role", []string{
		"internal/dispatch/delivery actorTitle",
	}},
	{"the one test an owner section keyed on a session the request only claims takes before it runs (store.ClaimedSessionHidden over store.ClaimedSessionHiddenSQL, the text events_session_title's body holds too): whether a session_projects pair of the session the route's actor check accepted, which a shared-token or personal-token request names in its body, names a project the viewer does not see (dispatch_sees_project); session_projects' policy hides those very pairs from the request role, and where the test holds a group write that adds, removes or tests that session as a member, or whose title rule reads its title, answers 404 and reads none of its rows (delivery.ErrSessionHidden); it reads that one session's pairs and returns one boolean, the viewer's own session (a broker token's) is never hidden, and a write of an open viewer while no project is private sends nothing", []string{
		"internal/dispatch/store ClaimedSessionHidden",
	}},
	{"the new project's delivery-rank setting and project.created event (createProjectFrom): the request's viewer was resolved before that project existed and does not name it, so a limited member's new setting and event would fail their project policies; the create inserts that one project_rank_orders row and appends that one event as owner, in the create's transaction, after the project's row passed projects' own-owner policy; the answer reads the inserted setting and every other statement stays under the request role", []string{
		"internal/dispatch/api server.createProjectFrom",
	}},
	{"the search records route's reader rule (searchRecordSeenSQL): the page of search_records, the check of its after and the opened hits of the page's records, whose rule reads the projects the reader does not see - a private project a record's filters name, and every project of the deployment for a record whose search named more projects than it keeps - which the policy of projects hides from the request role, while the policy of search_records passes a record to the request role only for the viewer who made it; each statement binds the request's viewer and returns only the records that rule passes for it, and the opened hits only of those records", []string{
		"internal/dispatch/api server.searchRecordsReach", "internal/dispatch/api server.pageOfSearchRecords", "internal/dispatch/api server.readSearchRecordItems",
	}},
	{"the merge window's read an issue write owes for each pull request whose link it changes (delivery.Attributor.QueueLinkedReads, linkedReadsOwed): a row of pull_request_link_reads that holds only the repository and number of a link the caller wrote, inserted or renewed as the owner, last in the write's transaction; the link may name a repository and a head row the caller does not see, which the table's policy, by its repository or by its pull request, would refuse the caller's own write for, and the statement reads the head rows as with every project public, so a merged head the caller does not see owes no read; it returns no row the request reads, and the request role reads the table through its policy", []string{
		"internal/dispatch/delivery Attributor.QueueLinkedReads",
	}},
	{"the unpark of the merge window's parked read of the pull request a results read's head write stores under its caller's viewer (delivery's unparkLinkedRead, in writeHeadAttributionAndLinkRead): the row of pull_request_link_reads of that pull request alone is keyed by its repository in lower case, while the rule of its pull request finds the head row by the repository as GitHub spells it, so the policy hides the row from a viewer who reads the head by its issue alone and the read would stay parked where every project public makes it due; it returns no row the request reads", []string{
		"internal/dispatch/delivery writeHeadAttributionAndLinkRead",
	}},
	{"the merge window's read a results read's head write owes for an attribution the links overtook (delivery's oweWindowReads): a row of pull_request_link_reads that holds only the repository and number of the pull request the write stores under its caller's viewer, keyed by the repository in lower case, while the rule of its pull request finds the head row by the repository as GitHub spells it, so the policy refuses the row to a viewer who reads the head by its issue alone, and the head write with it; the head row and its mark stay under the request role, and the statement returns no row the request reads", []string{
		"internal/dispatch/delivery Attributor.oweWindowReads",
	}},
	{"the mark an issue write leaves after its commit on the head rows of the pull requests whose links it changed (delivery.Attributor.LeaveLinkedHeadsUnread, through api's leaveRelinkedHeadsUnread): it sets checked_at to null on the open or merged head row of each of those pull requests, in a transaction of its own as the owner, so the delivery reconcile reads again a head row the caller does not see, as with every project public; it marks only the rows of the links the caller wrote and returns no row the request reads", []string{
		"internal/dispatch/delivery Attributor.LeaveLinkedHeadsUnread",
	}},
	{"a stop's record of the stopped session's withdrawal of a message the stopper does not read (server.recordWithdrawals): the session is the authority on its own queue, so its withdrawal is stored as it made it - the owner locks of the issues of every message it named that has an attempt to the session and the locks of those messages' rows, then, for each named message the stopper does not read, the latest attempt to the session read and marked withdrawn, and that message's message.withdrawn appended in its own project with the stop's actor naming no session, so it records no session of the stopper's as one that acted there - since the policies hide those rows from the stopper's own transaction and his stop would leave the attempt delivered; every statement is keyed only by the ids the session named and the session the caller may stop, which a session the caller does not see never reaches (createAgentInterrupt answers it 409 first, hiddenDeliverySessions); the stop's answer names and counts none of those messages, and the events policy judges every read of their receipts", []string{
		"internal/dispatch/api server.recordWithdrawals",
	}},
	{"the keyed definition side-question reply: read one definition as owner to find its source, intended writer and deadline; judge that source under the caller's own viewer (definitionSourceSeen), and write only that writer's first answer with source admission repeated in the owner update; keyed replay checks the source and reauthorizes the intended writer through requireActor, since request keys can be shared by sessions of one person, while person-owned definition reads stay under the request role", []string{
		"internal/dispatch/api server.answerDefinitionFrame", "internal/dispatch/api server.replayDefinitionAnswer",
	}},
}

// TestOwnerReadsAreTheListedRules: every call of store.AsOwner, store.AsOwnerIn or
// store.QueueAsOwner in the module's non-test Go files is made by a function a rule of
// ownerReadRules names, and every rule of the list has one of its functions make it. A caller the
// list does not name fails, since a read or write as the owner the list does not hold is one
// nobody judged; so does a rule none of whose functions calls it, since the rule would run under
// the request role and miss the hidden rows it judges.
func TestOwnerReadsAreTheListedRules(t *testing.T) {
	t.Parallel()
	callers := asOwnerCallers(t, sourcetest.ModuleRoot)
	named := map[string]bool{}
	for _, rule := range ownerReadRules {
		for _, function := range rule.functions {
			named[function] = true
		}
	}
	for _, caller := range slices.Sorted(maps.Keys(callers)) {
		if !named[caller] {
			t.Errorf("%s calls store.AsOwner, store.AsOwnerIn or store.QueueAsOwner (%s), and no rule of ownerReadRules names it", caller, strings.Join(callers[caller], ", "))
		}
	}
	for _, rule := range ownerReadRules {
		if !slices.ContainsFunc(rule.functions, func(function string) bool { return len(callers[function]) > 0 }) {
			t.Errorf("%s: none of %s calls store.AsOwner, store.AsOwnerIn or store.QueueAsOwner", rule.rule, strings.Join(rule.functions, ", "))
		}
	}
	t.Logf("%d functions of the module call store.AsOwner, store.AsOwnerIn or store.QueueAsOwner", len(callers))
}

// asOwnerCallers is every function of the module under root whose body calls store.AsOwner,
// store.AsOwnerIn or store.QueueAsOwner (or one of the bare names, inside package store), keyed
// "<package directory under root> <function>", with the file and line of each call. AsOwnerIn
// itself, which runs a rule it is handed through AsOwner, is the helper and no caller. It reads the
// non-test files go/build's default context selects.
func asOwnerCallers(t *testing.T, root string) map[string][]string {
	t.Helper()
	dirs := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(content, []byte("AsOwner(")) || bytes.Contains(content, []byte("AsOwnerIn(")) || bytes.Contains(content, []byte("QueueSwitchedToOwner(")) {
			dirs[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the module: %v", err)
	}
	callers := map[string][]string{}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		pkg, err := build.Default.ImportDir(dir, 0)
		if err != nil {
			t.Fatalf("read the package in %s: %v", dir, err)
		}
		relative, err := filepath.Rel(root, dir)
		if err != nil {
			t.Fatalf("name %s under the module: %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, name := range pkg.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", filepath.Join(relative, name), err)
			}
			for _, decl := range file.Decls {
				for _, unit := range declarationUnits(decl) {
					ast.Inspect(unit.node, func(node ast.Node) bool {
						call, ok := node.(*ast.CallExpr)
						if !ok || !callsAsOwner(call.Fun, pkg.Name) || (pkg.Name == "store" && unit.name == "AsOwnerIn") {
							return true
						}
						key := filepath.ToSlash(relative) + " " + unit.name
						callers[key] = append(callers[key], filepath.ToSlash(filepath.Join(relative, name))+":"+strconv.Itoa(fset.Position(call.Pos()).Line))
						return true
					})
				}
			}
		}
	}
	return callers
}

// callsAsOwner reports whether fun, the function a call names, is store.AsOwner, store.AsOwnerIn
// or store.QueueAsOwner: the selector, or the bare name inside package store.
func callsAsOwner(fun ast.Expr, pkg string) bool {
	owner := func(name string) bool {
		return name == "AsOwner" || name == "AsOwnerIn" || name == "QueueAsOwner" || name == "QueueSwitchedToOwner"
	}
	switch fun := fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := fun.X.(*ast.Ident)
		return ok && ident.Name == "store" && owner(fun.Sel.Name)
	case *ast.Ident:
		return pkg == "store" && owner(fun.Name)
	}
	return false
}
