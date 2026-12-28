package requests

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// ghrTagged is a stored secret the policy serves by its tags, which no credential row names, so
// Cedar never decides it: the name whose requests keep the path from before the conversion.
const ghrTagged = "GHR_TAGGED_TOKEN"

// ghrRows is a policy source whose rows a test replaces between revisions: each revision is read
// as the rows it holds when it is asked, as the policy store answers a revision's rows.
type ghrRows struct {
	mu   sync.Mutex
	rows policyrev.Rows
}

func (s *ghrRows) At(_ context.Context, revision int64) (policy.CredentialPolicies, error) {
	s.mu.Lock()
	rows := s.rows
	s.mu.Unlock()
	return s.Of(revision, rows)
}

func (s *ghrRows) Of(revision int64, rows policyrev.Rows) (policy.CredentialPolicies, error) {
	return cedarpolicy.NewSnapshot(revision, rows)
}

func (s *ghrRows) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

// ghrDecisions is a request machine over a real store whose policy serves cedarAppRows' App from
// the policy store, beside ghrTagged from its tags, and the source of its rows.
func ghrDecisions(t *testing.T) (*Machine, *ghrRows) {
	t.Helper()
	st, source := storetest.Open(t), &ghrRows{rows: cedarAppRows(t, policy.TierHuman, "7")}
	return &Machine{Store: st, Policy: ghrPolicy(t, st, source, "")}, source
}

// ghrUnconverted is ghrDecisions on a store that has not converted: cedarFile serves the App as
// cedarFileProfile, and the policy store holds no row.
func ghrUnconverted(t *testing.T) (*Machine, *ghrRows) {
	t.Helper()
	st, source := storetest.Open(t), &ghrRows{}
	m := &Machine{Store: st, Policy: ghrPolicy(t, st, source, cedarFile(t))}
	if set := m.Policy.Get(); !set.Unconverted() || set.Secrets[cedarFileProfile].Source == "" {
		t.Fatalf("the fixture's store is unconverted: %t, and serves %s: %t; its tests rest on both", set.Unconverted(), cedarFileProfile, set.Secrets[cedarFileProfile].Source != "")
	}
	return m, source
}

// ghrPolicy is one process's policy over st and source's rows, deploying file, or no profiles file
// where file is "".
func ghrPolicy(t *testing.T, st *store.Store, source *ghrRows, file string) *policy.Current {
	t.Helper()
	loader := policytest.Loader(memory.New(
		policytest.TypeSecret(cedarApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.Secret(ghrTagged, cedarOwner, policy.TierAgent, "tagged-value"),
	))
	loader.Policies = source
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file)
	}
	return policytest.Bound(t, loader, st, nil)
}

// commitRows commits rows as the head's next revision, a change of the policy store alone, as
// the write path commits one, and answers that revision. The process has not read it yet.
func (s *ghrRows) commitRows(t *testing.T, m *Machine, rows policyrev.Rows) int64 {
	t.Helper()
	s.mu.Lock()
	s.rows = rows
	s.mu.Unlock()
	snapshot, err := s.Of(0, rows)
	if err != nil {
		t.Fatal(err)
	}
	head, err := store.ReadPolicyHead(t.Context(), m.Store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := m.Policy.PolicyChangeCandidate(t.Context(), head, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	next, err := m.Store.CommitPolicyRevision(t.Context(), candidate)
	if err != nil {
		t.Fatalf("commit the policy change: %v", err)
	}
	return next.Revision
}

// ghrConnection is a connection of a grant of name, decided automatically, for the App's owner.
func ghrConnection(name string) AirlockConnection {
	return AirlockConnection{
		Names:     map[string]AirlockGrantName{name: {Kind: policy.Automatic}},
		Lifetime:  policy.Lifetime{Seconds: 900},
		Requester: policy.Requester{Person: true, Operator: cedarOwner},
	}
}

// ghrRead is a REST read of one repository on GitHub's API host, as the proxy reads it.
var ghrRead = ghrequest.Request{
	Repositories: []string{"acme/widgets"}, APIHost: true, Host: "api.github.com",
	Method: "GET", Path: "/repos/acme/widgets",
}

// TestARequestOfANameWhoseRowLeftIsRefusedAcrossTheMove: once a policy change removes a profile's
// credential row, no request under a grant of that profile is served - not the first request after
// the change, and not the second.
//
// The second request is the one this test exists for. The first request's read of the head
// publishes the new revision, so the second finds this process already at the head, under a set
// that no longer decides the name by Cedar, which is also the answer for a name Cedar never
// decided. A build that takes that answer as "not decided here" allows every request after the
// first. A test of one request passes on that build, so this one drives two, and proves between
// them that the published set is at the new revision and decides the name by nothing.
//
// The authorized path is shown before the move: the same request at the converted revision is
// allowed by Cedar. And ghrTagged, a name the policy serves by its tags, is allowed across the
// same move, so a build that refused every name the published set does not decide fails here too.
func TestARequestOfANameWhoseRowLeftIsRefusedAcrossTheMove(t *testing.T) {
	t.Parallel()
	m, source := ghrDecisions(t)
	converted := m.Policy.Get().Head.Revision
	if !m.Policy.Get().CedarDecides(cedarInherit) {
		t.Fatalf("%s is not decided by Cedar at revision %d; the test rests on a converted profile", cedarInherit, converted)
	}
	before, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, ghrRead)
	if err != nil || !before.Allowed || before.Revision != converted {
		t.Fatalf("the read before the move = %+v, %v; want allowed by Cedar at revision %d", before, err, converted)
	}

	moved := source.commitRows(t, m, policyrev.Rows{})

	first, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, ghrRead)
	if err == nil {
		t.Fatalf("the first read after the row left = %+v; want an error, which the proxy answers 503", first)
	}
	published := m.Policy.Get()
	if published.Head.Revision != moved || published.CedarDecides(cedarInherit) {
		t.Fatalf("after the first read the published set is at revision %d and decides %s by Cedar: %t; want revision %d, deciding it by nothing, which is the state the second read must be refused in",
			published.Head.Revision, cedarInherit, published.CedarDecides(cedarInherit), moved)
	}
	second, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, ghrRead)
	if err == nil {
		t.Fatalf("the second read after the row left = %+v; want an error: the published set no longer decides the name, and a grant of it is served by no policy at all", second)
	}

	tagged, err := m.DecideGitHubRequest(t.Context(), ghrConnection(ghrTagged), ghrTagged, ghrRead)
	if err != nil || !tagged.Allowed {
		t.Fatalf("a read under %s, which the policy serves by its tags, = %+v, %v; want allowed: refusing it would refuse every name Cedar never decides", ghrTagged, tagged, err)
	}
}

// TestAProcessBehindTheConversionDoesNotAllowByTheOldRules: a process that still publishes its
// unconverted set, after another one committed the conversion, decides a request by the committed
// policy. No fence holds a proxied request, so nothing else would tell this process.
//
// The committed rows hold cedarFileProfile with no permit of it, which is what an owner's
// withdrawal after the conversion leaves, so the file's rules and the rows answer it differently.
// The control is cedarInherit, which those rows permit: a build that refused everything fails on
// it.
func TestAProcessBehindTheConversionDoesNotAllowByTheOldRules(t *testing.T) {
	t.Parallel()
	m, source := ghrUnconverted(t)
	before, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarFileProfile), cedarFileProfile, ghrRead)
	if err != nil || !before.Allowed || before.Revision != 0 {
		t.Fatalf("the read before the conversion = %+v, %v; want allowed at no revision, by the old rules", before, err)
	}

	rows := cedarAppRows(t, policy.TierHuman, "7")
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: cedarFileProfile, Credential: cedarApp, GitHub: rows.Profiles[0].GitHub})
	moved := source.commitRows(t, m, rows)
	if published := m.Policy.Get(); !published.Unconverted() || published.Head.Revision == moved {
		t.Fatalf("the process publishes revision %d, unconverted %t; want it behind revision %d with its unconverted set, which is the state this test rests on",
			published.Head.Revision, published.Unconverted(), moved)
	}
	after, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarFileProfile), cedarFileProfile, ghrRead)
	if err != nil || after.Allowed || after.Refusal == nil || after.Revision != moved {
		t.Fatalf("the read after another process converted = %+v, %v; want it refused by the policy of revision %d", after, err, moved)
	}
	permitted, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, ghrRead)
	if err != nil || !permitted.Allowed || permitted.Revision != moved {
		t.Fatalf("a read the committed policy permits = %+v, %v; want allowed at revision %d", permitted, err, moved)
	}
}

// TestAProxiedRequestIsDecidedAtTheExactHeadBeforeAConversion: a store that has not converted is
// held to its committed head as a converted one is. The old rules allow a request while this
// process is at the head, and at no other time: another process's raise of the profile generation,
// whose file may have taken away what this process still allows, refuses it as a known mismatch,
// and a database that does not answer refuses it as an unread head. The two are never one error,
// since the first says this process is behind and the second says nothing of it. A caller that left
// first is still found in the error, which the proxy asks before it reports a failed read.
func TestAProxiedRequestIsDecidedAtTheExactHeadBeforeAConversion(t *testing.T) {
	t.Parallel()
	m, source := ghrUnconverted(t)
	ask := func(ctx context.Context) (ghrequest.Outcome, error) {
		return m.DecideGitHubRequest(ctx, ghrConnection(cedarFileProfile), cedarFileProfile, ghrRead)
	}
	if at, err := ask(t.Context()); err != nil || !at.Allowed || at.Revision != 0 {
		t.Fatalf("a read at the head = %+v, %v; want allowed at no revision, by the old rules", at, err)
	}
	left, leave := context.WithCancel(t.Context())
	leave()
	if gone, err := ask(left); !errors.Is(err, context.Canceled) || errors.Is(err, policy.ErrPolicyStale) || gone.Allowed {
		t.Errorf("a read whose caller left = %+v, %v; want context.Canceled in the error and no ErrPolicyStale", gone, err)
	}

	ghrPolicy(t, m.Store, source, policytest.NextGeneration(t, m.Policy, cedarFile(t)))
	if behind, err := ask(t.Context()); !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, policy.ErrHeadUnread) || behind.Allowed {
		t.Errorf("a read behind another process's raise = %+v, %v; want ErrPolicyStale alone and no allowance", behind, err)
	}

	m.Store.Pool.Close()
	if unread, err := ask(t.Context()); !errors.Is(err, policy.ErrHeadUnread) || errors.Is(err, policy.ErrPolicyStale) || unread.Allowed {
		t.Errorf("a read with the database away = %+v, %v; want ErrHeadUnread alone and no allowance", unread, err)
	}
}

// ghrRecorded is every decision row the store holds, flushed from w first.
func ghrRecorded(t *testing.T, m *Machine, w *RequestDecisionWriter) []store.RequestDecision {
	t.Helper()
	if err := w.Flush(t.Context()); err != nil {
		t.Fatalf("write the queued records: %v", err)
	}
	cases, err := m.Store.RequestDecisionCases(t.Context(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

// ghrWriter is a decision writer on a clock nobody advances, so its own goroutine writes nothing
// and every batch is the one a test asks for (Flush).
func ghrWriter(t *testing.T, m *Machine) *RequestDecisionWriter {
	t.Helper()
	w := NewRequestDecisionWriter(m.Store, nil, nil, clocktest.New(time.Now()))
	t.Cleanup(func() { _ = w.Close() })
	m.Decisions = w
	return w
}

// TestUnconvertedNameKeepsTodaysPath: a request under a grant of a name Cedar does not decide makes
// no decision and writes no record. Its absence is read against a decided request of the same test
// that did write one, through the same writer and the same flush, so an empty table, or a writer
// that wrote nothing at all, cannot pass for it.
func TestUnconvertedNameKeepsTodaysPath(t *testing.T) {
	t.Parallel()
	m, _ := ghrDecisions(t)
	w := ghrWriter(t, m)

	tagged, err := m.DecideGitHubRequest(t.Context(), ghrConnection(ghrTagged), ghrTagged, ghrRead)
	if err != nil || !tagged.Allowed || tagged.Revision != 0 {
		t.Fatalf("a read under %s = %+v, %v; want allowed at no revision: Cedar read nothing for it", ghrTagged, tagged, err)
	}
	decided, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, ghrRead)
	if err != nil || !decided.Allowed || decided.Revision == 0 {
		t.Fatalf("a read under %s = %+v, %v; want allowed by Cedar at a revision", cedarInherit, decided, err)
	}

	rows := ghrRecorded(t, m, w)
	if len(rows) != 1 {
		t.Fatalf("the store holds %d decision rows: %+v; want exactly one, the decided request's", len(rows), rows)
	}
	row := rows[0]
	if row.Profile != cedarInherit || row.Route != RouteProxy || !row.Allowed || row.Revision != decided.Revision {
		t.Fatalf("the one row = %+v; want the allowed proxy decision on %s at revision %d", row, cedarInherit, decided.Revision)
	}
	if !row.APIHost || row.Host != "api.github.com" || !slices.Equal(row.Repositories, []string{"acme/widgets"}) {
		t.Fatalf("the row's request = host %q api_host %t repositories %v; want the read as the proxy sent it", row.Host, row.APIHost, row.Repositories)
	}
}

// TestRecordsDedupeAndDropWithoutDelay: the writer writes one case once in its window and a new
// revision of it at once; a full queue drops a record without making the decision wait, and the
// drop reaches the store with the next batch that commits; and a batch the store refuses keeps
// its drop counts in memory until one does commit.
func TestRecordsDedupeAndDropWithoutDelay(t *testing.T) {
	t.Parallel()
	m, source := ghrDecisions(t)
	w := ghrWriter(t, m)
	since := time.Now().Add(-time.Hour)

	record := func(revision int64, path string) ghrequest.Record {
		return ghrequest.Record{Revision: revision, Route: RouteProxy, Principal: cedarOwner, Profile: cedarInherit,
			Kind: policy.Automatic, Lifetime: policy.Lifetime{Seconds: 900}, Host: "api.github.com", APIHost: true,
			Method: "GET", Path: path, Allowed: true, Policies: []string{"converted/APP/use/" + cedarInherit}}
	}
	first := m.Policy.Get().Head.Revision
	w.Record(record(first, "/repos/acme/widgets"))
	w.Record(record(first, "/repos/acme/widgets"))
	if rows := ghrRowCount(t, m, w); rows != 1 {
		t.Fatalf("one case recorded twice in the window wrote %d rows; want one", rows)
	}
	second := source.commitRows(t, m, cedarAppRows(t, policy.TierHuman, "8"))
	w.Record(record(second, "/repos/acme/widgets"))
	if rows := ghrRowCount(t, m, w); rows != 2 {
		t.Fatalf("the same case at revision %d wrote %d rows in all; want a second row at once", second, rows)
	}

	// The queue held full: one more record is dropped, and Record returns at once, since no
	// batch runs to drain it until the test asks for one.
	for i := range requestDecisionQueue {
		w.Record(record(first, "/repos/acme/widgets/issues/"+strconv.Itoa(i)))
	}
	w.Record(record(first, "/repos/acme/widgets/dropped"))
	if dropped, err := m.Store.RequestDecisionDrops(t.Context(), since); err != nil || dropped != 0 {
		t.Fatalf("drops before any batch = %d, %v; want none yet: a drop is written with the next batch", dropped, err)
	}

	// A batch the store refuses: its drop count stays in memory, and its own records are counted
	// as drops too, since they reached no row.
	failed, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.Flush(failed); err == nil {
		t.Fatal("a flush on an ended context answered no error; the test rests on a batch the store refuses")
	}
	if dropped, err := m.Store.RequestDecisionDrops(t.Context(), since); err != nil || dropped != 0 {
		t.Fatalf("drops after the refused batch = %d, %v; want none written: that batch committed nothing", dropped, err)
	}
	if err := w.Flush(t.Context()); err != nil {
		t.Fatalf("the next batch: %v", err)
	}
	dropped, err := m.Store.RequestDecisionDrops(t.Context(), since)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(requestDecisionQueue + 1); dropped != want {
		t.Fatalf("drops once a batch committed = %d; want %d, the one dropped on the full queue and the %d the refused batch lost", dropped, want, requestDecisionQueue)
	}
}

// ghrRows is how many decision rows the store holds, flushed from w first. RequestDecisionCases
// answers one row per case and a case has no revision, so a second row of a case at a new
// revision is counted here and not there.
func ghrRowCount(t *testing.T, m *Machine, w *RequestDecisionWriter) int {
	t.Helper()
	if err := w.Flush(t.Context()); err != nil {
		t.Fatalf("write the queued records: %v", err)
	}
	var count int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from github_request_decisions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// ghrOpen gives grantID a placeholder of each of names, as its release writes them, and answers
// the connection the last of them opens.
func ghrOpen(t *testing.T, m *Machine, grantID string, names ...string) AirlockConnection {
	t.Helper()
	var opened string
	for _, name := range names {
		text, err := placeholder.Mint(placeholder.Prefix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
			select $1, $2, id, $3, $4, expires_at from grants where id = $5`, placeholder.Hash(text), text, name, SlotValue, grantID); err != nil {
			t.Fatalf("write %s's placeholder: %v", name, err)
		}
		opened = text
	}
	conn, err := m.AirlockConnection(t.Context(), opened)
	if err != nil || conn.GrantID != grantID {
		t.Fatalf("AirlockConnection = %+v, %v; want grant %s", conn, err, grantID)
	}
	return conn
}

// TestGrantKindAndLifetimeFromRecords: a connection answers, for each name of its grant, the kind
// that decided that name, and the lifetime, issue, project and requester the per-request decision
// asks Cedar with. The mixed grant is the row that tells a name's kind from its request's: one
// person approved the request, and the name the policy gave at once stays automatic. The
// enrollment read, which answers a request carrying another grant's placeholder, must agree.
func TestGrantKindAndLifetimeFromRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		grant    func(t *testing.T) (m *Machine, enrollmentID, grantID string)
		kinds    map[string]string
		lifetime policy.Lifetime
	}{
		{"automatic", func(t *testing.T) (*Machine, string, string) {
			m, enr, key, _ := newFixture(t)
			_, grantID := grantOf(t, m, enr, key, "INFRA-1353 reads it", "AUTO_TOKEN")
			return m, enr, grantID
		}, map[string]string{"AUTO_TOKEN": "automatic"}, policy.Lifetime{Seconds: int(DefaultGrantLifetime / time.Second)}},
		{"judge", func(t *testing.T) (*Machine, string, string) {
			m, enr, key := newJudgeFixture(t)
			req := pendingJudgeable(t, m, enr, key, "INFRA-1353 reads it", 600, "DEEL_API_KEY")
			decided, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
			if err != nil || decided.GrantID == "" {
				t.Fatalf("ApplyJudgeDecision = %+v, %v; want a grant", decided, err)
			}
			return m, enr, decided.GrantID
		}, map[string]string{"DEEL_API_KEY": "judge"}, policy.Lifetime{Seconds: 600}},
		{"a person, beside a name given at once", func(t *testing.T) (*Machine, string, string) {
			m, enr, key, approver := newFixture(t)
			req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signJudgeable(t, m, key, "INFRA-1353 reads it", 1800, "AUTO_TOKEN", "DEEL_API_KEY"), "")
			if err != nil || req.RecordID == nil {
				t.Fatalf("Create = %+v, %v; want a pending request", req, err)
			}
			decided, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
			if err != nil || decided.GrantID == "" {
				t.Fatalf("ApplyDecision = %+v, %v; want a grant", decided, err)
			}
			return m, enr, decided.GrantID
		}, map[string]string{"AUTO_TOKEN": "automatic", "DEEL_API_KEY": "person"}, policy.Lifetime{Seconds: 1800}},
		{"until the session ends", func(t *testing.T) (*Machine, string, string) {
			m, enr, key, _ := newFixture(t)
			retag(t, m, sessionDefault(policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")))
			_, grantID := grantOf(t, m, enr, key, "INFRA-1353 reads it", "AUTO_TOKEN")
			return m, enr, grantID
		}, map[string]string{"AUTO_TOKEN": "automatic"}, policy.Lifetime{Session: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, grantID := row.grant(t)
			names := slices.Sorted(maps.Keys(row.kinds))
			conn := ghrOpen(t, m, grantID, names...)
			kinds := map[string]string{}
			for name, held := range conn.Names {
				kinds[name] = held.Kind
			}
			if !maps.Equal(kinds, row.kinds) || conn.Lifetime != row.lifetime {
				t.Errorf("the connection answers kinds %v and lifetime %+v; want %v and %+v", kinds, conn.Lifetime, row.kinds, row.lifetime)
			}
			if conn.Issue != "INFRA-1353" || conn.Project != "INFRA" {
				t.Errorf("the connection answers issue %q and project %q; want INFRA-1353 and INFRA", conn.Issue, conn.Project)
			}
			if !conn.Requester.Person || conn.Requester.Operator != fixtureOperator {
				t.Errorf("the connection's requester = %+v; want the person %s", conn.Requester, fixtureOperator)
			}
			live, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", names)
			if err != nil || len(live) != 1 {
				t.Fatalf("ProxyGrantsOfEnrollment = %+v, %v; want the one grant", live, err)
			}
			other := live[0]
			if !reflect.DeepEqual(other.Names, conn.Names) || other.Lifetime != conn.Lifetime || other.Issue != conn.Issue ||
				other.Project != conn.Project || !reflect.DeepEqual(other.Requester, conn.Requester) {
				t.Errorf("the enrollment read answers %+v; want what the connection answers, %+v", other, conn)
			}
		})
	}
}

// TestRecordedCaseKeepsItsAPIHost: on a deployment whose GitHub API host is not api.github.com, a
// replay of a recorded case answers as the request was answered. A request type exists for the API
// host alone, so the control, a replay that takes api.github.com for the API host, asks with no
// request type, misses the forbid on it, and answers allowed.
func TestRecordedCaseKeepsItsAPIHost(t *testing.T) {
	t.Parallel()
	m, source := ghrDecisions(t)
	w := ghrWriter(t, m)
	rows := cedarAppRows(t, policy.TierHuman, "7")
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "team/no-keys", Effect: "forbid", Credentials: []string{cedarApp},
		Text: `forbid (principal, action == Action::"use", resource == Profile::"` + cedarInherit + `") when { context.target has requestType && context.target.requestType.contains("administration:read") };`})
	source.commitRows(t, m, rows)
	read := ghrequest.Request{Repositories: []string{"acme/widgets"}, APIHost: true, Host: "github.example.test", Method: "GET", Path: "/repos/acme/widgets/keys"}
	outcome, err := m.DecideGitHubRequest(t.Context(), ghrConnection(cedarInherit), cedarInherit, read)
	if err != nil || outcome.Refusal == nil || outcome.Refusal.Reason != "forbid" {
		t.Fatalf("the read = %+v, %v; want the forbid on its request type", outcome, err)
	}
	recorded := ghrRecorded(t, m, w)
	if len(recorded) != 1 {
		t.Fatalf("the store holds %d cases; want the one read", len(recorded))
	}
	c := recorded[0]
	snapshot, isSnapshot := m.Policy.Get().Policies().(*cedarpolicy.Snapshot)
	if !isSnapshot {
		t.Fatal("the published set holds no Cedar snapshot")
	}
	replay := func(apiHost bool) ghrequest.Outcome {
		return ghrequest.Decide(snapshot, policy.Requester{Person: true, Operator: c.Principal}, nil,
			ghrequest.Grant{Name: c.Profile, Kind: c.Kind, Lifetime: policy.Lifetime{Seconds: int(c.LifetimeSeconds), Session: c.Session}},
			ghrequest.Request{Repositories: c.Repositories, APIHost: apiHost, Host: c.Host, Method: c.Method, Path: c.Path})
	}
	if got := replay(c.APIHost); got.Refusal == nil || got.Refusal.Reason != "forbid" {
		t.Errorf("the replay with the recorded API host = %+v; want the forbid the request got", got)
	}
	if got := replay(c.Host == "api.github.com"); !got.Allowed {
		t.Errorf("the control, a replay that derives the API host from its name, = %+v; want allowed, the wrong answer this test rests on", got)
	}
}
