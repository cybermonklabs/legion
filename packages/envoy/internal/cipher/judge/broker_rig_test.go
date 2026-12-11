// packages/envoy/internal/cipher/judge/broker_rig_test.go
// A real cipherd for the judge to call: the real request machine and the real judge routes
// (api.Register) on a storetest database, over real HTTP, with the caller judge's token, so a test
// runs the judge's own client (BrokerAPI) against the broker's own answers and commits.
package judge

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// rigJudgeAccount is the ServiceAccount the rig's BROKER_API_ACCOUNTS names as the caller
	// judge, at rigAudience.
	rigJudgeAccount = "system:serviceaccount:example-ns:example-judge"
	rigAudience     = "legion-broker-pod"
)

// staticToken is an account token that reads one value.
type staticToken string

func (s staticToken) Read() (string, error) { return string(s), nil }

// brokerRig is a real cipherd on st: its request machine on the policy cur and the store local,
// and its routes, which the judge's client (client) calls as the caller judge.
type brokerRig struct {
	st      *store.Store
	local   *memory.Store
	machine *requests.Machine
	url     string
	client  BrokerAPI
}

// newBrokerRig serves the real judge routes for a request machine on st, local and cur. The machine
// holds a request for the judge while its Judge hook is set, which the rig sets to do nothing: the
// judge under test reads the request through the held answer.
func newBrokerRig(t *testing.T, st *store.Store, local *memory.Store, cur *policy.Current) *brokerRig {
	t.Helper()
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	service, err := enroll.New(&enroll.Service{Store: st}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	m := &requests.Machine{
		Store: st, Policy: cur, Secrets: local, PendingTTL: time.Hour, Audience: server.URL, Skew: time.Minute,
		Replay: service.Replay, Subjects: ciphertest.Identities(t), Log: slog.New(slog.DiscardHandler),
	}
	m.Chain = requests.NewChainVerifier(st, server.URL, time.Minute, cur)
	m.JudgeRemote = true
	api.Register(mux, api.Deps{
		PublicURL:   server.URL,
		APIAccounts: map[identity.Account]api.Account{ciphertest.ClusterAccount(t, rigJudgeAccount): ciphertest.Caller(t, "judge")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), rigAudience),
		Machine:     m, Policy: cur,
		Proof: &proof.Verifier{Skew: time.Minute},
	})
	token := issuer.Mint(t, signing, issuer.Claims(rigJudgeAccount, rigAudience))
	return &brokerRig{
		st: st, local: local, machine: m, url: server.URL,
		client: BrokerAPI{BaseURL: server.URL, Token: staticToken(token), HTTP: server.Client()},
	}
}

// hold makes one request for name, signed with reason for lifetime seconds and for the target of
// the kind policytest.Judged gives a key (policytest.JudgedTarget), from a session of
// testApprover's own whose enrollment names testProject, so a reason naming testIssue passes the
// issue check, which the machine holds for the judge, and answers its record and request.
func (r *brokerRig) hold(t *testing.T, name, reason string, lifetime int) (recordID, requestID string) {
	t.Helper()
	return r.holdFrom(t, name, reason, lifetime, []string{testProject})
}

// holdFrom is hold from a session whose enrollment names projects, the projects the held answer
// gives (wire.JudgeHeldRecord.Projects); an empty list is a session naming none.
func (r *brokerRig) holdFrom(t *testing.T, name, reason string, lifetime int, projects []string) (recordID, requestID string) {
	t.Helper()
	enrollmentID, key := ciphertest.InsertSession(t, r.st.Pool, testApprover)
	if _, err := r.st.Pool.Exec(t.Context(), `update enrollments set projects = $2 where id = $1`, enrollmentID, projects); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
	signed, err := record.Sign(key, r.machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: []string{policytest.JudgedTarget}}}, reason, "", &lifetime, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	created, err := r.machine.Create(t.Context(), enrollmentID, signed, "")
	if err != nil || created.RecordID == nil || !created.JudgeDeciding {
		t.Fatalf("Create(%s) = %+v, %v; want a pending request the judge holds", name, created, err)
	}
	return *created.RecordID, created.ID
}

// written is what the store holds of requestID: its state, whether the judge's hold is ahead, its
// grants, its decision rows and its request.judged rows with each one's verdict.
type written struct {
	state     string
	held      bool
	grants    int
	decisions int
	judged    []string
}

func (r *brokerRig) written(t *testing.T, requestID string) written {
	t.Helper()
	var w written
	if err := r.st.Pool.QueryRow(t.Context(), `select state, coalesce(judge_until > now(), false),
		(select count(*) from grants where request_id = $1),
		(select count(*) from audit where request_id = $1 and kind in ('request.granted', 'request.denied')),
		array(select coalesce(detail->>'verdict', '') from audit where request_id = $1 and kind = 'request.judged' order by id)
		from requests where id = $1`, requestID).Scan(&w.state, &w.held, &w.grants, &w.decisions, &w.judged); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	return w
}
