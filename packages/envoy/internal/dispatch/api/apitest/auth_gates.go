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
	"core.queryProjectControllerMatch", "core.projectControllerMatches", "core.TaskRunAuthority",
	"core.(*Server).GoingSignInStands", "core.goingSignInCurrent", "core.(*Server).goingMembershipStands",
	"core.CurrentGoingMembership", "identity.(*Membership).ConfirmCurrent",
	"issues.closureBudget.Query", "graph.oneTripTx.SendBatchInOneTrip", "refs.(*nodeRead).send", "refs.resolveNodesWith", "refs.resolveNodes", "refs.resolveTargets", "refs.Node",
	"refs.taggedQueryer.Query", "refs.taggedQueryer.QueryRow", "core.HeldV2", "core.(*Server).RequireHeldV2", "core.(*Server).sendStage", "asks.(*Reads).Send", "asks.FactsUnchecked", "api.askFacts", "core.ProjectNamedPeople", "goingrun.Read",
	"identity.CookieIdentity.Principal", "graphstore.ScopeOf", "specresults.IsProjectsDefaultRepository", "issues.ProjectsNameRepository",
	"workflowstore.ReadRunLaunch", "core.ReadIssueActorRole", "core.seenIssueKeysOf",
	"github.(*Connections).Account", "github.(*Connections).AccessToken", "github.Authority",
	"events.RepositoryProjects", "refs.readIssueDescendantRows", "refs.IssueDescendantRows", "mergebotstore.(*Store).StagingMembers",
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
