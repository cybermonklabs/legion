package bus

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The census of the families the bus carries, each read for its project by a row of
// contracts.SubjectProject. Every subject the stream carries (StreamCarriedSubjects), and every
// role lane, which it does not (roleLaneSubjects), is named here with the families its
// publishers put under it. A subject the stream gains fails until it is named here, and a family
// named here fails until contracts.SubjectProject has a row for it, so a family added to the bus
// later cannot reach the listener's scope check unclassified: SubjectProject would read it as no
// project, which a reader of a private project's message must never be left to.
var subjectProjectCensus = map[string][]string{
	// Each session's own messages: Dispatch's routes, mentions, follower and author copies, and
	// every send, in either form (contracts.AgentSubject, contracts.LegacyAgentSubject).
	"notifications.agent.>": {"notifications.agent.>"},
	// Dispatch's outbox: an issue's, a document's and a project's events, the Legion records of a
	// run of an issue (contracts.DispatchRecordSubject), Dispatch's start, and Dispatch's form of a
	// session's own subject (native.DispatchAgentSubject).
	"notifications.dispatch.>": {
		"notifications.dispatch.issue.>",
		"notifications.dispatch.document.>",
		"notifications.dispatch.project.>",
		"notifications.dispatch.record.>",
		"notifications.dispatch.server.>",
		"notifications.dispatch.agent.>",
	},
	// A repository's webhook events, the CI settlements derived from them and a session's
	// merge-state copies (native.MergeStateSubject).
	"notifications.github.>": {"notifications.github.>"},
	"notifications.slack.>":  {"notifications.slack.>"},
	// The Legion daemon's controller and issue notices, and the listener's wake lane.
	"notifications.legion.>":     {"notifications.legion.>"},
	"notifications.ghostwispr.>": {"notifications.ghostwispr.>"},
	"notifications.whatsapp.>":   {"notifications.whatsapp.>"},
	"notifications.team.>":       {"notifications.team.>"},
	// A failed delivery's report on an agent subject and on a team topic.
	"notifications.envoy.exceptions.notifications.agent.>": {"notifications.envoy.exceptions.notifications.agent.>"},
	"notifications.envoy.exceptions.notifications.team.>":  {"notifications.envoy.exceptions.notifications.team.>"},
	// The listener's own lanes: kept role messages, their cursors and the expiry notices of the
	// copies Dispatch's outbox kept there (KeptExpiredSubject), resume floors, the roles a session
	// took from another, and the receipts of direct sends.
	KeptTopicPrefix + ">": {
		KeptRoleSubjectPrefix + ">",
		KeptTopicPrefix + "cursor.>",
		KeptRoleForPrefix + ">",
		KeptExpiredSubjectPrefix + ">",
	},
	SessionResumeSubjectPrefix + ">": {SessionResumeSubjectPrefix + ">"},
	TakeoverSubjectPrefix + ">":      {TakeoverSubjectPrefix + ">"},
	DirectSendReceiptPrefix + ">":    {DirectSendReceiptPrefix + ">"},
	// Each program's GitHub API use (contracts.GithubRateSubject), which names no project.
	contracts.GithubRateTopicPrefix + ">": {contracts.GithubRateTopicPrefix + ">"},
	// The role lanes and their exception twin, which travel over core NATS (roleLaneSubjects).
	contracts.RoleTopicPrefix + ">":                        {contracts.RoleTopicPrefix + ">"},
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">": {ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"},
}

func TestEveryFamilyTheBusCarriesHasASubjectProjectRow(t *testing.T) {
	t.Parallel()
	carried := slices.Concat(StreamCarriedSubjects(), roleLaneSubjects)
	if len(carried) < 14 {
		t.Fatalf("the bus carries %d subjects, want at least 14: a census over a handful covers nothing", len(carried))
	}
	for _, subject := range carried {
		if _, named := subjectProjectCensus[subject]; !named {
			t.Errorf("the bus carries %q, which the census does not name: name the families its publishers put under it", subject)
		}
	}
	for subject := range subjectProjectCensus {
		if !slices.Contains(carried, subject) {
			t.Errorf("the census names %q, which the bus does not carry", subject)
		}
	}
	rows := contracts.SubjectProjectFamilies()
	for subject, families := range subjectProjectCensus {
		for _, family := range families {
			if !SubjectContains(subject, family) {
				t.Errorf("the census puts family %q under %q, which does not contain it", family, subject)
			}
			if !slices.ContainsFunc(rows, func(row string) bool { return SubjectContains(row, family) }) {
				t.Errorf("family %q has no contracts.SubjectProject row, so every name of it reads as no project", family)
			}
		}
	}
}

func declaredDispatchFamilies(t *testing.T) []string {
	t.Helper()
	var families []string
	for _, row := range contracts.SubjectProjectFamilies() {
		rest, under := strings.CutPrefix(row, DispatchTopicPrefix)
		token, wildcard := strings.CutSuffix(rest, ".>")
		if under && wildcard && !strings.Contains(token, ".") {
			families = append(families, token)
		}
	}
	if len(families) < 6 {
		t.Fatalf("the contracts rows declare the Dispatch families %q, want at least issue, document, project, record, agent and server", families)
	}
	return families
}

func splitCandidates(t *testing.T, tails []string) map[string][]string {
	t.Helper()
	candidates := map[string][]string{}
	for _, captured := range StreamSubjects() {
		prefix, ok := strings.CutSuffix(captured, ">")
		if !ok {
			t.Fatalf("the stream captures %q, which is no literal prefix and `>`", captured)
		}
		if captured == DispatchTopicPrefix+">" {
			for _, family := range declaredDispatchFamilies(t) {
				for _, tail := range tails {
					candidates[DispatchTopicPrefix+family+".>"] = append(candidates[DispatchTopicPrefix+family+".>"], prefix+family+"."+tail)
				}
			}
			continue
		}
		for _, tail := range tails {
			candidates[captured] = append(candidates[captured], prefix+tail)
		}
	}
	return candidates
}

func TestTheSplitCoversEveryCapturedSubjectAndDispatchFamily(t *testing.T) {
	t.Parallel()
	const session = "ses_split"
	lanes := splitAll(theFourFormLanes)
	tails := []string{"x.INFRA.y", "x.y.agent.z", "x.y.team.z", "agent.z", "team.z", "INFRA.y", "x.INFRA", "deploy"}
	candidates := splitCandidates(t, tails)
	exercised := map[string]bool{}
	for _, follow := range []string{
		"notifications.*.*.INFRA.>",
		"notifications.*.*.*.agent.>",
		"notifications.*.*.*.team.>",
	} {
		filters := headFilters(session, []string{follow})
		parts := splitAll(filters)
		for _, part := range filters {
			for i, lane := range theFourFormLanes {
				tokens := strings.Split(part, ".")
				if tokensOverlap(tokens, lanes[i]) && !tokensContain(tokens, lanes[i]) && !tokensContain(lanes[i], tokens) {
					t.Errorf("following %s, the filter %s of %q lies partly in the form lane %s and partly outside it", follow, part, filters, lane)
				}
			}
		}
		followTokens := strings.Split(follow, ".")
		for under, subjects := range candidates {
			for _, subject := range subjects {
				tokens := strings.Split(subject, ".")
				covering := 0
				for _, part := range parts {
					if matchesTokens(part, tokens) {
						covering++
					}
				}
				switch {
				case matchesTokens(followTokens, tokens):
					exercised[under] = true
					if covering != 1 {
						t.Errorf("following %s, %d of the filters %q cover %s, which the follow covers under %s: want exactly one", follow, covering, filters, subject, under)
					}
				case covering != 0 && !slices.ContainsFunc(lanes, func(lane []string) bool { return matchesTokens(lane, tokens) }):
					t.Errorf("following %s, the filters %q cover %s, outside every form lane, which the follow does not", follow, filters, subject)
				}
			}
		}
	}
	for under := range candidates {
		if !exercised[under] {
			t.Errorf("no row's follow covers a subject under %s, so the split is not weighed there", under)
		}
	}

	t.Run("the widest split on a real server", func(t *testing.T) {
		t.Parallel()
		_, consumers := sessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		follows := []string{"notifications.*.*.INFRA.>", "notifications.dispatch.issue.INFRA-1.>", "notifications.dispatch.issue.INFRA.INFRA-2"}
		if _, err := consumers.Ensure(ctx, session, follows, 0); err != nil {
			t.Fatalf("the server refused the consumer of %q: %v", follows, err)
		}
		info, err := consumers.Info(ctx, session)
		if err != nil {
			t.Fatalf("info: %v", err)
		}
		if want := headFilters(session, follows); !slices.Equal(info.Config.FilterSubjects, want) {
			t.Fatalf("the server holds the filters %q, want %q", info.Config.FilterSubjects, want)
		}
	})

	t.Run("an existing session whose split filters pass the server's bound keeps its unsplit follows", func(t *testing.T) {
		t.Parallel()
		_, consumers := boundedSessionConsumers(t, false)
		ctx := testwait.Context(t)
		const existing = "ses_split_past_bound"
		follows := wideDispatchFollows(64)
		unsplit := mainFilters(existing, follows)
		if split := headFilters(existing, follows); len(strings.Join(split, `","`)) <= boundedMaxPayload || len(strings.Join(unsplit, `","`)) >= boundedMaxPayload/2 {
			t.Fatalf("UNKNOWN: the split filters take %d bytes and main's %d, want the split past %d bytes and main's well under it", len(strings.Join(split, `","`)), len(strings.Join(unsplit, `","`)), boundedMaxPayload)
		}
		var observed []OwnFormLeftOut
		consumers.SetOwnFormLeftOutObserver(func(sessionID string, leftOut []OwnFormLeftOut) {
			if sessionID == existing {
				observed = append(observed, leftOut...)
			}
		})
		name, err := sessionConsumerNameOf(existing)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := consumers.create(ctx, existing, name, consumerTarget{filters: unsplit}, consumerStart{caller: true}); err != nil {
			t.Fatalf("create the consumer as main filters it: %v", err)
		}
		if _, err := consumers.Ensure(ctx, existing, follows, 0); err != nil {
			t.Fatalf("the update of the existing consumer of %s = %v, want it kept on its unsplit follows", existing, err)
		}
		info, err := consumers.Info(ctx, existing)
		if err != nil {
			t.Fatalf("info: %v", err)
		}
		want := slices.Clone(unsplit)
		for _, form := range SessionOwnSubjects(existing) {
			if !strings.HasPrefix(form, "notifications.dispatch.agent.") && !slices.Contains(want, form) {
				want = append(want, form)
			}
		}
		slices.Sort(want)
		if !slices.Equal(info.Config.FilterSubjects, want) {
			t.Fatalf("the server holds the filters %q, want main's unsplit follows and the session's own subjects but its Dispatch form, %q", info.Config.FilterSubjects, want)
		}
		if len(observed) != 1 || observed[0].Lane != OwnFormLaneDispatch || !slices.Equal(observed[0].Follows, follows) {
			t.Fatalf("the update observed %+v left out, want the Dispatch form once, under the %d follows", observed, len(follows))
		}
	})

	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("each sent write of a consumer that leaves out its own form is observed once (fresh names: %t)", fresh), func(t *testing.T) {
			t.Parallel()
			owner, consumers := boundedSessionConsumers(t, fresh)
			ctx := testwait.Context(t)
			const session = "ses_left_out_writes"
			follows := wideDispatchFollows(64)
			more := wideDispatchFollows(65)
			calls := 0
			consumers.SetOwnFormLeftOutObserver(func(sessionID string, leftOut []OwnFormLeftOut) {
				if sessionID == session && len(leftOut) == 1 && leftOut[0].Lane == OwnFormLaneDispatch {
					calls++
				}
			})
			step := func(name string, want int, call func() error) {
				t.Helper()
				before := calls
				if err := call(); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := calls - before; got != want {
					t.Fatalf("%s: the observer was called %d times, want %d", name, got, want)
				}
			}
			ensure := func(subjects []string) func() error {
				return func() error { _, err := consumers.Ensure(ctx, session, subjects, 0); return err }
			}
			updateFilter := func(subjects []string) func() error {
				return func() error { return consumers.UpdateFilter(ctx, session, subjects) }
			}
			restart := func(subjects []string) func() error {
				return func() error { _, err := consumers.RestartAtFloor(ctx, session, subjects); return err }
			}
			step("an Ensure that creates the consumer", 1, ensure(follows))
			step("an Ensure that finds the consumer as it filters", 0, ensure(follows))
			step("an Ensure that updates the consumer", 1, ensure(more))
			step("an UpdateFilter that updates the consumer", 1, updateFilter(follows))
			step("an UpdateFilter that changes nothing", 0, updateFilter(follows))
			step("a RestartAtFloor that keeps the consumer and updates it", 1, restart(more))
			step("a RestartAtFloor that keeps the consumer as it filters", 0, restart(more))
			info, err := consumers.Info(ctx, session)
			if err != nil {
				t.Fatalf("info: %v", err)
			}
			publishStored(t, owner, contracts.LegacyAgentSubject(session), "unacked")
			next(t, pullSessionNamed(t, consumers, session, info.Name))
			step("a RestartAtFloor that makes the consumer again past an unacked message", 1, restart(more))
		})
	}
}

const boundedMaxPayload = 64 << 10

// boundedSessionConsumers connects session consumers, with fresh names or fixed ones, to a server
// of boundedMaxPayload max payload.
func boundedSessionConsumers(t *testing.T, fresh bool) (*Client, *SessionConsumers) {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", boundedMaxPayload), []string{"-js"}, true)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	var options []ConnectOption
	if fresh {
		options = append(options, WithConsumerNames(consumernames.ModeFresh))
	}
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	if fresh {
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	return owner, consumers
}

// wideDispatchFollows is n follows of every Dispatch family of a project each, whose projects are
// long enough that their split over the Dispatch families passes boundedMaxPayload.
func wideDispatchFollows(n int) []string {
	follows := make([]string, n)
	for i := range n {
		follows[i] = fmt.Sprintf("notifications.dispatch.*.P%03d%s.>", i, strings.Repeat("X", 190))
	}
	return follows
}
