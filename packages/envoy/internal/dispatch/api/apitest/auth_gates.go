//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

var AccessMark = regexp.MustCompile(regexp.QuoteMeta(access.Marker) + `|/\* visibility predicate: |\bvisibility = 'private'`)

var namedByTheirCaller = []string{
	"apitest.unnamedBatches.SendTxBatchUnnamed", "core.QueryProjectControllerMatch", "core.ProjectControllerMatches", "core.TaskRunAuthority", "sightkit.TaskRunAuthority",
	"going.(*Server).GoingSignInStands", "going.goingSignInCurrent", "going.(*Server).goingMembershipStands",
	"going.CurrentGoingMembership", "identity.(*Membership).ConfirmCurrent",
	"nodes.closureBudget.Query", "graph.oneTripTx.SendBatchInOneTrip", "refs.(*nodeRead).send", "refs.resolveNodesWith", "refs.resolveNodes", "refs.resolveTargets", "refs.Node",
	"refs.taggedQueryer.Query", "refs.taggedQueryer.QueryRow", "conversationkit.HeldV2", "conversationkit.(*Server).RequireHeldV2", "conversationkit.(*Server).sendStage", "asks.NewReads", "asks.(*Reads).OverSnapshot", "asks.(*Reads).Send", "asks.FactsUnchecked", "requestkit.AskFacts", "core.ProjectNamedPeople", "goingrun.Read",
	"identity.CookieIdentity.Principal", "graphstore.ScopeOf", "specresults.IsProjectsDefaultRepository", "issues.ProjectsNameRepository",
	"issues.ProjectOf", "issues.LockedProjectOf",
	"workflowstore.ReadRunLaunch", "legionkit.ReadIssueActorRole", "sightkit.seenIssueKeysOf", "searchkit.searchReads.send", "searchkit.searchReads.Query", "searchkit.searchReads.QueryRow", "core.(*Server).SendInOneTrip",
	"github.(*Connections).Account", "github.(*Connections).AccountOn", "github.(*Connections).AccessToken", "github.Authority",
	"events.RepositoryProjects", "refs.readIssueDescendantRows", "refs.IssueDescendantRows", "mergebotstore.Reader.stagingMembers", "mergebotstore.Reader.StagingMembers", "mergebotstore.Reader.DayStagingMembers", "mergebotstore.Reader.DayGroupRanks", "mergebotstore.Reader.DayJournalMembers",
}

var closureSuffix = regexp.MustCompile(`(\.func\d+|-range\d+|\.\d+|\[\.\.\.\])+$`)

func StatementSender() string {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		_, name, ours := strings.Cut(frame.Function, "/internal/dispatch/")
		if ours && !strings.HasPrefix(name, "store.") && !strings.HasPrefix(name, "store/") && !strings.HasPrefix(name, "asof.") && !strings.Contains(frame.File, "/auth_gates") {
			sender := closureSuffix.ReplaceAllString(name[strings.LastIndex(name, "/")+1:], "")
			if !slices.Contains(namedByTheirCaller, sender) {
				return sender
			}
		}
		if !more {
			return "an unknown sender"
		}
	}
}

type GateRow struct {
	What, Gate string
	Status     int
	Send       func() *httptest.ResponseRecorder
}
