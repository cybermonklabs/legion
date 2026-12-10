package capacity

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	scopeAppGraphQL   = BudgetKey{OwnerKind: "app_installation", OwnerID: "200000002", Resource: "graphql"}
	scopeEgressCore   = BudgetKey{OwnerKind: "anonymous_egress", OwnerID: "scope-egress", Resource: "core"}
	scopeEgressSearch = BudgetKey{OwnerKind: "anonymous_egress", OwnerID: "scope-egress", Resource: "search"}
)

// The request-level gap producers in place.go share these accounting classes:
//   - No source trace, or an incomplete/refused binding: no exclusive budget. The existing
//     TestRequestGapScopeKeepsUnscopedUnknowns CLI cases cover missing/unbounded traces and RunGaps.
//   - Missing offset and unmapped/timing-incomplete segment in Place/StartInstance; an intrinsic
//     request after a skipped or unlocated wait in Place/PlaceIntrinsicSegment: the input key.
//   - Unknown extra-page charge in holdReadBounds, through playState/PlaceApprovalRead: the input key.
//   - PendingBeforeCause/PendingResponse: the input key. The existing 27 CLI controls cover these.
//
// Exercise a real non-Pending origin through both placement entry points, with no RunGaps.
// The literal affected-budget sets below distinguish attribution from completeness for every
// owner kind, including complete timing with uncertain attribution. They claim no no-call,
// free-route or unreachable-owner evidence.
func TestContributionGapAccountingScope(t *testing.T) {
	t.Parallel()
	for _, placement := range []string{"bulk_missing_offset", "incremental_missing_offset"} {
		t.Run(placement, func(t *testing.T) {
			for _, row := range accountingScopeCases() {
				t.Run(row.name, func(t *testing.T) {
					in := accountingScopeInput(row.key)
					in.Contributions = append(in.Contributions, accountingScopeGap(t, row.key, placement))
					affected := append(slices.Clone(row.incomplete), row.key)
					checkAccountingScope(t, accounted(t, in), accountingScopeQuantities(row), affected,
						[]string{"scope-gap", "request 1", "hold"}, BudgetKey{})
				})
			}
		})
	}
}

func TestCompleteTimingAttributionAccountingScope(t *testing.T) {
	t.Parallel()
	for _, row := range accountingScopeCases() {
		t.Run(row.name, func(t *testing.T) {
			// Every contribution is complete, with no preexisting ContributionGap or RunGap.
			in := accountingScopeInput(row.key)
			checkAccountingScope(t, accounted(t, in), accountingScopeQuantities(row), row.incomplete,
				[]string{"scope-subject", "request 1", "trace-scope-subject"}, BudgetKey{})
		})
	}
}

func TestAccountingScopeKnownFailureSurvivesMissing(t *testing.T) {
	t.Parallel()
	unknown := BudgetKey{OwnerKind: "unknown", OwnerID: "scope-unattributed", Resource: "core"}
	row := accountingScopeCase{
		key: unknown, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
		incomplete: []BudgetKey{unknown, widgetsCore, widgetsGraphQL, controllerCore, scopeAppGraphQL, scopeEgressCore, scopeEgressSearch},
	}
	for _, origin := range []string{"contribution_gap", "complete_timing"} {
		t.Run(origin, func(t *testing.T) {
			for _, bound := range []struct {
				name  string
				units int64
				fail  BudgetKey
			}{
				{"lower_bound_750_incomplete", 750, BudgetKey{}},
				{"lower_bound_850_fail", 850, widgetsCore},
			} {
				t.Run(bound.name, func(t *testing.T) {
					in := accountingScopeInput(unknown)
					in.Contributions[0].Requests[0].Request.ChargedUnits = new(bound.units)
					identity := []string{"scope-subject", "request 1", "trace-scope-subject"}
					if origin == "contribution_gap" {
						in.Contributions = append(in.Contributions, accountingScopeGap(t, unknown, "bulk_missing_offset"))
						identity = []string{"scope-gap", "request 1", "hold"}
					}
					want := accountingScopeQuantities(row)
					want[widgetsCore] = accountingScopeQuantity{counts: [6]int64{1, 0, bound.units, 0, 0, 0}, peak: bound.units}
					checkAccountingScope(t, accounted(t, in), want, row.incomplete, identity, bound.fail)
				})
			}
		})
	}
}

type accountingScopeCase struct {
	name       string
	key        BudgetKey
	counts     [6]int64
	peak       int64
	incomplete []BudgetKey // Complete timing alone still leaves these budgets missing a contribution.
}

func accountingScopeCases() []accountingScopeCase {
	unknown := BudgetKey{OwnerKind: "unknown", OwnerID: "scope-unattributed", Resource: "core"}
	unknownNull := BudgetKey{OwnerKind: "unknown", OwnerID: "scope-unattributed"}
	repoNull := BudgetKey{OwnerKind: "actions_repository", OwnerID: widgetsRepo}
	appNull := BudgetKey{OwnerKind: "app_installation", OwnerID: "200000002"}
	egressNull := BudgetKey{OwnerKind: "anonymous_egress", OwnerID: "scope-egress"}
	return []accountingScopeCase{
		{name: "known_repository", key: widgetsCore, counts: [6]int64{2, 0, 26, 0, 0, 0}, peak: 26},
		{name: "known_app", key: controllerCore, counts: [6]int64{2, 0, 30, 0, 0, 0}, peak: 30},
		{name: "known_egress", key: scopeEgressCore, counts: [6]int64{2, 0, 36, 0, 0, 0}, peak: 36},
		{name: "unknown_owner", key: unknown, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
			incomplete: []BudgetKey{unknown, widgetsCore, widgetsGraphQL, controllerCore, scopeAppGraphQL, scopeEgressCore, scopeEgressSearch}},
		{name: "null_repository_resource", key: repoNull, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
			incomplete: []BudgetKey{repoNull, widgetsCore, widgetsGraphQL}},
		{name: "null_app_resource", key: appNull, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
			incomplete: []BudgetKey{appNull, controllerCore, scopeAppGraphQL}},
		{name: "null_egress_resource", key: egressNull, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
			incomplete: []BudgetKey{egressNull, scopeEgressCore, scopeEgressSearch}},
		{name: "unknown_owner_and_null_resource", key: unknownNull, counts: [6]int64{1, 0, 23, 0, 0, 0}, peak: 23,
			incomplete: []BudgetKey{unknownNull, widgetsCore, widgetsGraphQL, controllerCore, scopeAppGraphQL, scopeEgressCore, scopeEgressSearch}},
	}
}

// Every concrete comparison key has its own known request. Units 3, 5, 7, 11, 13 and 17
// distinguish the six keys; 23 stays on the subject's original triple. Its missing-offset
// companion would charge 29, but no replayed request or unit is invented for that gap.
func accountingScopeInput(key BudgetKey) AccountingInputs {
	in := recordedLoad()
	at := day(1, "10:00:00")
	for _, known := range []struct {
		instance string
		key      BudgetKey
		units    int64
		graphql  bool
	}{
		{"scope-repository-core", widgetsCore, 3, false},
		{"scope-repository-graphql", widgetsGraphQL, 5, true},
		{"scope-app-core", controllerCore, 7, false},
		{"scope-app-graphql", scopeAppGraphQL, 11, true},
		{"scope-egress-core", scopeEgressCore, 13, false},
		{"scope-egress-search", scopeEgressSearch, 17, false},
	} {
		r := rest(known.key)
		r.ChargedUnits = new(known.units)
		if known.graphql {
			r.Method, r.Route, r.ChargeClass = "POST", "/graphql", ChargeChargedGraphQL
			r.GraphQLCost, r.ChargedUnits = new(known.units), nil
		}
		in.Contributions = append(in.Contributions, played(known.instance, r, at))
		in.Limits.Budgets = append(in.Limits.Budgets, limitOf(known.key, 1000, new(int64(80)), new(int64(500))))
	}
	in.Limits = limits(in.Limits.Budgets...)
	r := accountingScopeRequest(key, 23)
	r.OffsetNS, r.ResponseOffsetNS = new(int64(2*time.Second)), new(int64(3*time.Second))
	subject := played("scope-subject", r, at)
	subject.Requests[0].ResponseAt = new(at.Add(time.Second))
	in.Contributions = append(in.Contributions, subject)
	return in
}

func accountingScopeRequest(key BudgetKey, units int64) TraceRequest {
	r := rest(key)
	r.RequestSeq, r.ChargedUnits = 1, new(units)
	if key.Resource == "" {
		r.RateResource = nil
	}
	return r
}

func accountingScopeGap(t *testing.T, key BudgetKey, placement string) TraceContribution {
	t.Helper()
	set := holdTraceSet(t, ciOkHoldWorkflow, ".github/workflows/ci.yaml",
		[]recordedStep{{"Reach the verdict", 0, 10}, {"Hold", 10, 100}},
		[]holdRequest{{1, 2 * time.Second, "/repos/acme/widgets/actions/runs/9001", "__run"}})
	// The bound source job stays real within this synthetic fixture. Only request attribution
	// and its absent offset change; placement, not this test, creates the ContributionGap.
	set.Traces[0].Job.Requests[0] = accountingScopeRequest(key, 29)
	inst := TracedInstance{Instance: "scope-gap", Repository: widgetsRepo, RunID: 9001, RunAttempt: 1, JobID: 91001, Start: day(1, "09:00:00")}
	if placement == "incremental_missing_offset" {
		p, err := set.StartInstance(modeRecordedSchedule, inst)
		if err != nil {
			t.Fatal(err)
		}
		return p.Finish(p.RecordedRequests(nil), 0, 0)
	}
	contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{inst})
	if err != nil {
		t.Fatal(err)
	}
	return contributions[0]
}

type accountingScopeQuantity struct {
	counts [6]int64 // Raw, free, REST units, GraphQL points, unknown and bounded units.
	peak   int64
}

func accountingScopeQuantities(row accountingScopeCase) map[BudgetKey]accountingScopeQuantity {
	want := map[BudgetKey]accountingScopeQuantity{
		widgetsCore:       {counts: [6]int64{1, 0, 3, 0, 0, 0}, peak: 3},
		widgetsGraphQL:    {counts: [6]int64{1, 0, 0, 5, 0, 0}, peak: 5},
		controllerCore:    {counts: [6]int64{1, 0, 7, 0, 0, 0}, peak: 7},
		scopeAppGraphQL:   {counts: [6]int64{1, 0, 0, 11, 0, 0}, peak: 11},
		scopeEgressCore:   {counts: [6]int64{1, 0, 13, 0, 0, 0}, peak: 13},
		scopeEgressSearch: {counts: [6]int64{1, 0, 17, 0, 0, 0}, peak: 17},
	}
	want[row.key] = accountingScopeQuantity{counts: row.counts, peak: row.peak}
	return want
}

func checkAccountingScope(t *testing.T, got Accounting, want map[BudgetKey]accountingScopeQuantity, incomplete []BudgetKey, identity []string, failing BudgetKey) {
	t.Helper()
	seen := map[BudgetKey]bool{}
	for _, b := range got.Budgets {
		if _, held := want[b.Budget]; !held || seen[b.Budget] {
			t.Errorf("unexpected or duplicate budget %s", b.Budget)
		}
		seen[b.Budget] = true
	}
	if len(got.Budgets) != len(want) {
		t.Errorf("got %d budgets, want exactly %d", len(got.Budgets), len(want))
	}
	for key, q := range want {
		b := budgetIn(t, got, key)
		counts := [6]int64{b.RawRequests, b.FreeRequests, b.ChargedRESTUnits, b.GraphQLPoints, b.UnknownRequests, b.BoundedUnits}
		if counts != q.counts {
			t.Errorf("%s counts %v, want %v; attribution must stay on the input triple", key, counts, q.counts)
		}
		peakIs(t, key.String()+" rolling peak", b.RollingPeak, day(1, "10:00:00"), time.Hour, q.peak)
		if len(b.ResetWindowPeaks) != 1 {
			t.Errorf("%s reset peaks %+v, want the one rolling lower bound", key, b.ResetWindowPeaks)
		} else {
			peakIs(t, key.String()+" reset peak", b.ResetWindowPeaks[0], day(1, "10:00:00"), time.Hour, q.peak)
		}
		if b.ContentMinutePeak.Units != 0 || b.ContentHourPeak.Units != 0 {
			t.Errorf("%s gained content units: minute %+v, hour %+v", key, b.ContentMinutePeak, b.ContentHourPeak)
		}
		verdicts := [3]string{VerdictPass, VerdictPass, VerdictPass}
		if slices.Contains(incomplete, key) {
			verdicts = [3]string{VerdictIncomplete, VerdictIncomplete, VerdictIncomplete}
			if !slices.ContainsFunc(b.MissingContributions, func(m MissingContribution) bool {
				origin := m.Source + " " + m.Reason
				return !m.Content && !slices.ContainsFunc(identity, func(part string) bool { return !strings.Contains(origin, part) })
			}) {
				t.Errorf("%s lacks a primary missing contribution identifying %q: %+v", key, identity, b.MissingContributions)
			}
		} else if len(b.MissingContributions) > 0 {
			t.Errorf("unaffected budget %s lists missing contributions: %+v", key, b.MissingContributions)
		}
		if key == failing {
			verdicts[0], verdicts[1] = VerdictFail, VerdictFail
		}
		if actual := [3]string{b.Verdict, b.PrimaryVerdict, b.ContentVerdict}; actual != verdicts {
			t.Errorf("%s verdicts %v, want %v", key, actual, verdicts)
		}
	}
}
