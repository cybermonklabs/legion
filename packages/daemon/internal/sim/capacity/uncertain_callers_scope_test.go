package capacity

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A background caller's or a webhook cancel's contribution under a key that is not exclusive (an
// unknown owner or a null rate resource) follows the rule a traced request follows
// (accounting_scope_test.go): its counts and units stay under its own key, and each budget it may
// have charged lacks it, named by its source. A complete key is the control. Each case starts from
// accountingScopeInput's six concrete budgets, each with its own known request, and its complete
// subject request on widgetsCore (the known_repository case), and states the counts of every
// budget the accounting gives.

// TestBackgroundCallerAccountingScope plays at recorded load a fixed caller whose coverage of the
// whole week is complete, with 31 observed requests at 10:00 of day 1, each charged one unit.
func TestBackgroundCallerAccountingScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		scope string                  // the accountingScopeCases row whose key the caller is charged to
		want  accountingScopeQuantity // that key's counts and peak, the caller's 31 requests among them
	}{
		{"unknown_owner", accountingScopeQuantity{counts: [6]int64{31, 0, 31, 0, 0, 0}, peak: 31}},
		{"null_repository_resource", accountingScopeQuantity{counts: [6]int64{31, 0, 31, 0, 0, 0}, peak: 31}},
		{"known_app", accountingScopeQuantity{counts: [6]int64{32, 0, 38, 0, 0, 0}, peak: 38}},
	} {
		t.Run(row.scope, func(t *testing.T) {
			scope := scopeCase(t, row.scope)
			in := accountingScopeInput(widgetsCore)
			in.Background = backgroundOf(scopeCaller("scope-observed-caller", scope.key, RelationFixed, event(day(1, "10:00:00"), 31, false)))
			want := accountingScopeQuantities(scopeCase(t, "known_repository"))
			want[scope.key] = row.want
			checkAccountingScope(t, accounted(t, in), want, scope.incomplete, []string{"scope-observed-caller"}, BudgetKey{})
		})
	}
}

// TestWebhookCancelAccountingScope makes one simulated webhook cancel of a group replacement at
// 10:00 of day 1, its attempt stopped 50 minutes later, under a cancellation policy that holds
// cybermonklabs/legion#7310's per-event bound (webhookBound) and names a caller the background
// manifest holds. The cancel's 16 calls are bounded over [10:00, 10:50) under that caller's key
// (playCancels). The bound states no content count, so the held key's content comparison is
// incomplete, whatever its key.
func TestWebhookCancelAccountingScope(t *testing.T) {
	t.Parallel()
	at := day(1, "10:00:00")
	for _, row := range []struct {
		scope string                  // the accountingScopeCases row whose key the held caller is charged to
		want  accountingScopeQuantity // that key's counts and peak, the cancel's 16 bounded calls among them
	}{
		{"unknown_owner", accountingScopeQuantity{counts: [6]int64{0, 0, 0, 0, 0, 16}, peak: 16}},
		{"null_app_resource", accountingScopeQuantity{counts: [6]int64{0, 0, 0, 0, 0, 16}, peak: 16}},
		{"known_app", accountingScopeQuantity{counts: [6]int64{1, 0, 7, 0, 0, 16}, peak: 23}},
	} {
		t.Run(row.scope, func(t *testing.T) {
			scope := scopeCase(t, row.scope)
			in := accountingScopeInput(widgetsCore)
			in.Mode = modeSimulatedHistorical
			canceller := scopeCaller("scope-webhook-canceller", scope.key, RelationArrivalDriven)
			canceller.ArrivalMapping = &ArrivalMapping{Unit: UnitCancellationPolicy, Basis: "the replay's cancellation policy plays this caller's calls", EvidenceRef: weekEvidence}
			in.Background = backgroundOf(canceller)
			bound := webhookBound
			in.Cancellation = CancellationPolicy{Acts: []CancelActPolicy{{Act: ActWebhook, APICalls: CancelCalls{Bound: &bound, Source: WebhookCallsBasis, Status: CallsBounded}}},
				CancellerCaller: new("scope-webhook-canceller")}
			in.Cancels = []SimulatedCancel{{Repository: legionRepo, Attempt: "run-1/1", Act: ActWebhook, Reason: "group_replaced", At: at, Stop: at.Add(50 * time.Minute)}}
			got := accounted(t, in)
			want := accountingScopeQuantities(scopeCase(t, "known_repository"))
			want[scope.key] = row.want
			if len(scope.incomplete) == 0 {
				// The complete held key keeps the cancel's calls, and only its content comparison is
				// incomplete, for the bound's unknown content count: its primary passes.
				var held BudgetAccounting
				got, held = apart(t, got, scope.key)
				peakIs(t, scope.key.String()+" rolling peak", held.RollingPeak, at, time.Hour, row.want.peak)
				verdicts := [3]string{held.Verdict, held.PrimaryVerdict, held.ContentVerdict}
				if scopeCounts(held) != row.want.counts || verdicts != [3]string{VerdictIncomplete, VerdictPass, VerdictIncomplete} ||
					slices.ContainsFunc(held.MissingContributions, func(m MissingContribution) bool {
						return !m.Content || !strings.Contains(m.Source+" "+m.Reason, "run-1/1")
					}) {
					t.Errorf("the held budget %s is %+v, want counts %v, verdicts incomplete, pass and incomplete, and only the cancel's content missing", scope.key, held, row.want.counts)
				}
				delete(want, scope.key)
			}
			checkAccountingScope(t, got, want, scope.incomplete, []string{"run-1/1"}, BudgetKey{})
		})
	}
}

// TestIdleBackgroundCallerAccountingScope plays at recorded load a fixed caller of an unknown owner
// that observed no request in the week. Complete coverage of the whole week proves it made none:
// it contributes nothing, so no budget lacks it, its unknown owner notwithstanding. Partial or
// absent coverage proves nothing, and its empty list of events is no zero: each budget it may
// have charged lacks it.
func TestIdleBackgroundCallerAccountingScope(t *testing.T) {
	t.Parallel()
	unknown := scopeCase(t, "unknown_owner")
	rotated := CoverageInterval{Basis: "per_call_log", Start: weekFrom, End: weekEnd, Status: CoverageStatusPartial, EvidenceRef: weekEvidence,
		Gaps: []CoverageGap{{Start: day(3, "00:00:00"), End: day(3, "06:00:00"), Reason: "the per-call log rotated"}}}
	for _, row := range []struct {
		name     string
		coverage *[]CoverageInterval
		proven   bool // the coverage proves the caller made no request
	}{
		{"complete_coverage", coveredWeek(), true},
		{"partial_coverage", coveredWeek(rotated), false},
		{"no_coverage", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := accountingScopeInput(widgetsCore)
			idle := scopeCaller("scope-idle-caller", unknown.key, RelationFixed)
			idle.ObservationCoverage = row.coverage
			in.Background = backgroundOf(idle)
			others, own := apart(t, accounted(t, in), unknown.key)
			names := slices.ContainsFunc(own.MissingContributions, func(m MissingContribution) bool {
				return !m.Content && strings.Contains(m.Source+" "+m.Reason, "scope-idle-caller")
			})
			if scopeCounts(own) != ([6]int64{}) || names == row.proven {
				t.Errorf("the idle caller's own budget %s is %+v, want no units and the caller named missing only where its coverage proves nothing", unknown.key, own)
			}
			var affected []BudgetKey
			if !row.proven {
				affected = slices.DeleteFunc(slices.Clone(unknown.incomplete), func(k BudgetKey) bool { return k == unknown.key })
			}
			checkAccountingScope(t, others, accountingScopeQuantities(scopeCase(t, "known_repository")), affected, []string{"scope-idle-caller"}, BudgetKey{})
		})
	}
}

// scopeCase is the accountingScopeCases row named name: its key, and each budget a contribution
// counted under that key may have charged.
func scopeCase(t *testing.T, name string) accountingScopeCase {
	t.Helper()
	cases := accountingScopeCases()
	i := slices.IndexFunc(cases, func(c accountingScopeCase) bool { return c.name == name })
	if i < 0 {
		t.Fatalf("no accounting scope case %s", name)
	}
	return cases[i]
}

// scopeCaller is a background caller of relation under key (callerOf), its rate resource null
// where key names none.
func scopeCaller(id string, key BudgetKey, relation string, events ...ObservedEvent) BackgroundCaller {
	c := callerOf(id, key, relation, events...)
	if key.Resource == "" {
		c.RateResource = nil
	}
	return c
}

// apart splits a into its budget of key and the accounting of every other budget, which
// checkAccountingScope then holds.
func apart(t *testing.T, a Accounting, key BudgetKey) (Accounting, BudgetAccounting) {
	t.Helper()
	held := budgetIn(t, a, key)
	a.Budgets = slices.DeleteFunc(slices.Clone(a.Budgets), func(b BudgetAccounting) bool { return b.Budget == key })
	return a, held
}

// scopeCounts is b's raw and free requests, REST units, GraphQL points, unknown requests and
// bounded units, in the order of accountingScopeQuantity's counts.
func scopeCounts(b BudgetAccounting) [6]int64 {
	return [6]int64{b.RawRequests, b.FreeRequests, b.ChargedRESTUnits, b.GraphQLPoints, b.UnknownRequests, b.BoundedUnits}
}
