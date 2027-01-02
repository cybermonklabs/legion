package cipherfake_test

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cipherwire"
	internalciphertest "github.com/sjawhar/envoy/internal/cipher/ciphertest"
)

// TestTheFakeAnswersAsTheBrokerDoes makes each exchange of the table with the fake and with the
// broker itself, and holds both to the one answer the table names: the status, the refusal code, and
// each member of the body with its type, or its value where that is one of a closed set of words.
func TestTheFakeAnswersAsTheBrokerDoes(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) func(*testing.T) half{"fake": openFake, "broker": openBroker} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next := open(t)
			for _, row := range conformance {
				t.Run(row.name, func(t *testing.T) {
					if got := row.send(t, next(t)).String(); got != row.want {
						t.Errorf("answered\n\t%s\nwant\n\t%s", got, row.want)
					}
				})
			}
		})
	}
}

// half is one of the two brokers with what a row has it hold before the row's exchange.
type half interface {
	base() server
	// secret is a request for a secret that waits on owner, past its deadline where overdue.
	secret(t *testing.T, overdue bool) (recordID string)
	// everybodys is a request for a shared secret that waits on anyone, from an agent that nobody is
	// responsible for.
	everybodys(t *testing.T) (recordID string)
	// login is a machine's login that waits on person, or a Dispatch sign-in that asks for scopes.
	login(t *testing.T, person string, scopes ...string) login
	// overdueLogin is a machine's login that waited on owner and was not decided by its deadline.
	overdueLogin(t *testing.T) login
	// box is a box sign-in's request to approve as person.
	box(t *testing.T, person string) login
	// grant is an automatic grant that a session of owner holds.
	grant(t *testing.T) (grantID string)
	// serviceLogin is a service's own machine login.
	serviceLogin(t *testing.T) (credentialID string)

	// trades is the server that exchanges subject tokens. A subject token of the daemon's names its
	// session, legion-daemon:EXAMPLE, and one of the worker's names other-project-worker.
	trades() server
	daemonToken(t *testing.T) string
	workerToken(t *testing.T) string
	revoke(t *testing.T, accessToken string)
	// refreshToken is a machine login's refresh token, bound to key.
	refreshToken(t *testing.T) (refresh string, key *ecdsa.PrivateKey)
	// delegation is a server, a daemon's access token with its key, and a session registered there.
	delegation(t *testing.T) (at server, daemonToken string, daemonKey *ecdsa.PrivateKey, session string)
}

const owner = "owner@example.com"

type login struct {
	recordID, code string
}

type server struct {
	url, bearer string
}

func (s server) approver() *ciphercontrol.Approver {
	return ciphercontrol.NewApprover(s.url, func() (string, error) { return s.bearer, nil }, http.DefaultClient)
}

type reply struct {
	status int
	body   any
}

func replyOf(t *testing.T, status int, body []byte) reply {
	t.Helper()
	var value any
	if len(body) == 0 {
		return reply{status: status}
	}
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("the answer %d %q is not JSON: %v", status, body, err)
	}
	return reply{status: status, body: value}
}

func said[T any](t *testing.T) func(ciphercontrol.Answer[T], error) reply {
	return func(answer ciphercontrol.Answer[T], err error) reply {
		t.Helper()
		var refused *ciphercontrol.RefusedError
		if errors.As(err, &refused) {
			return replyOf(t, refused.Status, refused.Body)
		}
		if err != nil {
			t.Fatal(err)
		}
		return replyOf(t, http.StatusOK, answer.Body)
	}
}

func (s server) send(t *testing.T, method, path, contentType, body string, header http.Header) reply {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if header != nil {
		request.Header = header
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if s.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+s.bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return replyOf(t, response.StatusCode, answer)
}

func (s server) get(t *testing.T, target string) reply {
	t.Helper()
	return s.send(t, http.MethodGet, target, "", "", nil)
}

func (s server) post(t *testing.T, path, body string) reply {
	t.Helper()
	return s.send(t, http.MethodPost, path, "application/json", body, nil)
}

func (s server) introspect(t *testing.T, form url.Values) reply {
	t.Helper()
	return s.send(t, http.MethodPost, "/v1/oauth/introspect", "application/x-www-form-urlencoded", form.Encode(), nil)
}

// trade posts form to the token endpoint with proof as its DPoP header, "" for none.
func (s server) trade(t *testing.T, form url.Values, proof string) reply {
	t.Helper()
	header := http.Header{}
	if proof != "" {
		header.Set("DPoP", proof)
	}
	return server{url: s.url}.send(t, http.MethodPost, "/v1/oauth/token", "application/x-www-form-urlencoded", form.Encode(), header)
}

func (s server) proof(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	return dpop(t, key, http.MethodPost, s.url+"/v1/oauth/token")
}

func dpop(t *testing.T, key *ecdsa.PrivateKey, method, target string) string {
	t.Helper()
	proof, err := ciphertest.SignDPoP(key, method, target, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func thumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	jkt, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return jkt
}

func (r reply) member(name string) string {
	members, _ := r.body.(map[string]any)
	value, _ := members[name].(string)
	return value
}

// only is r with each list cut to the rows that name id.
func (r reply) only(id string) reply {
	members, _ := r.body.(map[string]any)
	for name, value := range members {
		if rows, ok := value.([]any); ok {
			members[name] = slices.DeleteFunc(rows, func(row any) bool {
				for _, value := range row.(map[string]any) {
					if value == id {
						return false
					}
				}
				return true
			})
		}
	}
	return r
}

// ids are the values that the rows of r's one list have under name.
func (r reply) ids(list, name string) []string {
	members, _ := r.body.(map[string]any)
	rows, _ := members[list].([]any)
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i], _ = row.(map[string]any)[name].(string)
	}
	return ids
}

var closed = []string{
	"client_id", "device_grant", "dispatch_scopes", "dispatch_sign_in", "dpop_signing_alg_values_supported", "error", "event",
	"grant_types_supported", "granted", "held", "issued_token_type", "kind", "listed", "pages", "pending", "project_scope",
	"projects", "response_types_supported", "scope", "scopes_supported", "state", "states", "subject_token_types_supported",
	"token_endpoint_auth_methods_supported", "token_type", "tokens_ended",
}

// String is the status, the refusal's code where the body is one, and the shape of what else the
// body holds. It leaves out answer_id, which a middleware of the broker's own program adds and
// ciphertest's brokers have none of.
func (r reply) String() string {
	members, isObject := r.body.(map[string]any)
	if !isObject {
		return fmt.Sprintf("%d %s", r.status, shape("", r.body))
	}
	rest := maps.Clone(members)
	delete(rest, "answer_id")
	answer := strconv.Itoa(r.status)
	if code, isRefusal := rest["code"].(string); isRefusal && rest["error"] != nil {
		answer += " " + code
		delete(rest, "code")
		if rest["error_description"] == nil {
			delete(rest, "error")
		}
	}
	if len(rest) > 0 || r.status == http.StatusOK {
		answer += " " + shape("", rest)
	}
	return answer
}

func shape(name string, value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(value)
	case float64:
		if slices.Contains(closed, name) {
			return strconv.FormatFloat(value, 'f', -1, 64)
		}
		return "number"
	case string:
		if slices.Contains(closed, name) {
			return value
		}
		return "string"
	case []any:
		each := make([]string, len(value))
		for i, one := range value {
			each[i] = shape(name, one)
		}
		return "[" + strings.Join(each, " ") + "]"
	case map[string]any:
		each := make([]string, 0, len(value))
		for _, member := range slices.Sorted(maps.Keys(value)) {
			each = append(each, member+":"+shape(member, value[member]))
		}
		return "{" + strings.Join(each, " ") + "}"
	}
	return fmt.Sprintf("%T", value)
}

const (
	unknownRecord = "0000000000000000000000000000000000000000000000000000000000000000"
	unknownUUID   = "00000000-0000-4000-8000-000000000000"

	accessLosses = "/v1/access-losses"
	oneLoss      = `{"losses":[{"id":"` + unknownUUID + `","person":"loser-4@example.com","project":"LOST","recorded_at":"2026-09-27T00:00:00Z"}]}`
	mostBytes    = 1 << 20
)

func decision(approver, code string, scopes ...string) cipherwire.DecideRequest {
	request := cipherwire.DecideRequest{Approver: approver, Code: &code}
	if len(scopes) > 0 {
		request.Scopes = &scopes
	}
	return request
}

func approve(t *testing.T, b half, recordID string, request cipherwire.DecideRequest, browser bool) reply {
	t.Helper()
	return said[cipherwire.DecisionResponse](t)(b.base().approver().Approve(t.Context(), recordID, request, browser))
}

func deny(t *testing.T, b half, recordID string, request cipherwire.DecideRequest, browser bool) reply {
	t.Helper()
	return said[cipherwire.StateResponse](t)(b.base().approver().Deny(t.Context(), recordID, request, browser))
}

func dismiss(t *testing.T, b half, recordID, approver string) reply {
	t.Helper()
	return said[cipherwire.DismissResponse](t)(b.base().approver().Dismiss(t.Context(), recordID, approver))
}

func lookUp(t *testing.T, b half, code string, browser bool) reply {
	t.Helper()
	return said[cipherwire.RecordResponse](t)(b.base().approver().MachineLookup(t.Context(), cipherwire.MachineLookupRequest{Code: code}, browser))
}

func inbox(t *testing.T, b half, approver string) reply {
	t.Helper()
	return said[cipherwire.PendingResponse](t)(b.base().approver().Pending(t.Context(), approver))
}

func count(t *testing.T, b half, approver, state string) reply {
	t.Helper()
	return said[cipherwire.PendingCountResponse](t)(b.base().approver().PendingCount(t.Context(), approver, state))
}

// counted is how many requests a count answered.
func (r reply) counted() float64 {
	members, _ := r.body.(map[string]any)
	pending, _ := members["pending"].(float64)
	return pending
}

func machineLogins(t *testing.T, b half, approver string) reply {
	t.Helper()
	return said[cipherwire.LauncherCredentialsResponse](t)(b.base().approver().MachineLogins(t.Context(), approver))
}

func revokeMachineLogin(t *testing.T, b half, credentialID, approver string) reply {
	t.Helper()
	return said[cipherwire.StateResponse](t)(b.base().approver().RevokeMachineLogin(t.Context(), credentialID, approver))
}

func grants(t *testing.T, b half, approver string) reply {
	t.Helper()
	return said[cipherwire.ApproverGrantsResponse](t)(b.base().approver().Grants(t.Context(), approver))
}

func revokeGrant(t *testing.T, b half, grantID, approver string) reply {
	t.Helper()
	return said[cipherwire.StateResponse](t)(b.base().approver().RevokeByApprover(t.Context(), grantID, approver))
}

func signIns(t *testing.T, b half, person string) reply {
	t.Helper()
	return said[cipherwire.PersonSignInsResponse](t)(b.base().approver().SignIns(t.Context(), person))
}

func revokeSignIn(t *testing.T, b half, signInID, person string) reply {
	t.Helper()
	return said[cipherwire.PersonSignInRevokedResponse](t)(b.base().approver().RevokeSignIn(t.Context(), signInID, person))
}

func loss(person, project string) cipherwire.AccessLoss {
	return cipherwire.AccessLoss{ID: uuid.NewString(), Person: person, Project: project, RecordedAt: time.Now()}
}

func manyLosses(count int) []cipherwire.AccessLoss {
	many := make([]cipherwire.AccessLoss, count)
	for i := range many {
		many[i] = loss("loser-3@example.com", "LOST")
	}
	return many
}

func tell(t *testing.T, b half, losses ...cipherwire.AccessLoss) reply {
	t.Helper()
	encoded, err := json.Marshal(cipherwire.AccessLosses{Losses: losses})
	if err != nil {
		t.Fatal(err)
	}
	return b.base().post(t, accessLosses, string(encoded))
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func sessionTokenAsked(t *testing.T, key *ecdsa.PrivateKey) cipherwire.SessionTokenRequest {
	t.Helper()
	return sessionTokenAskedAt(t, key, "https://dispatch.example/api/v2/agents/outside-agent/envoy-tokens")
}

func sessionTokenAskedAt(t *testing.T, key *ecdsa.PrivateKey, at string) cipherwire.SessionTokenRequest {
	t.Helper()
	proof, err := ciphertest.SignDPoP(key, http.MethodPost, at, "", tokenHash("an agent token"))
	if err != nil {
		t.Fatal(err)
	}
	return cipherwire.SessionTokenRequest{
		Session: "outside-agent", Person: owner, Projects: []string{"EXAMPLE"}, AgentToken: uuid.NewString(),
		AgentTokenHash: tokenHash("an agent token"), Proof: proof, ProofMethod: http.MethodPost, ProofURL: at,
	}
}

func askSessionToken(t *testing.T, b half, asked cipherwire.SessionTokenRequest) reply {
	t.Helper()
	return said[cipherwire.SessionToken](t)(b.base().approver().SessionToken(t.Context(), asked))
}

func workerTrade(t *testing.T, b half) url.Values {
	t.Helper()
	return ciphertest.PodExchangeForm(b.workerToken(t), "")
}

func with(form url.Values, name string, values ...string) url.Values {
	if len(values) == 0 {
		form.Del(name)
	} else {
		form[name] = values
	}
	return form
}

// readPages reads approver's pages to the last one: the record ids in the order read, and how many of
// them each page holds.
func readPages(t *testing.T, b half, approver string, page ciphercontrol.PendingPage) (ids []string, sizes []any) {
	t.Helper()
	for range 100 {
		answered := said[cipherwire.PendingPageResponse](t)(b.base().approver().PendingPage(t.Context(), approver, page))
		if answered.status != http.StatusOK {
			t.Fatalf("the page %+v answered %s", page, answered)
		}
		listed := answered.ids("pending", "record_id")
		ids, sizes = append(ids, listed...), append(sizes, float64(len(listed)))
		if page.After = answered.member("next_after"); page.After == "" {
			return ids, sizes
		}
		if from, err := base64.RawURLEncoding.DecodeString(page.After); err != nil || !strings.Contains(string(from), listed[len(listed)-1]) {
			t.Errorf("the page %v goes on from %s, want its last request", listed, from)
		}
	}
	t.Fatal("the pages never end")
	return nil, nil
}

// pagesOf says how approver's pages of limit compare with the whole list.
func pagesOf(t *testing.T, b half, approver string, limit int) reply {
	t.Helper()
	ids, sizes := readPages(t, b, approver, ciphercontrol.PendingPage{Limit: limit})
	return reply{status: http.StatusOK, body: map[string]any{
		"pages": sizes, "as_the_whole_list": slices.Equal(ids, inbox(t, b, approver).ids("pending", "record_id")),
	}}
}

const (
	loginRow = "{dispatch_scopes:null expires_at:string identifiers:[string] kind:launcher_credential reason:string record_id:string " +
		"requested_at:string session:{enrollment:null request:null} state:pending}"
	secretRow = "{approve_url:string dispatch_scopes:null expires_at:string identifiers:[string] kind:agent_secret reason:string " +
		"record_id:string requested_at:string session:{enrollment:null request:null} state:%s}"
)

var conformance = []struct {
	name string
	want string
	send func(*testing.T, half) reply
}{
	{"a call with no bearer", "401 ACCOUNT_TOKEN_INVALID", func(t *testing.T, b half) reply {
		return server{url: b.base().url}.get(t, "/v1/pending?approver=ada@example.com")
	}},

	{"pending: an empty Inbox", "200 {pending:[]}", func(t *testing.T, b half) reply {
		return inbox(t, b, "nobody@example.com")
	}},
	{"pending: a machine login", "200 {pending:[" + loginRow + "]}", func(t *testing.T, b half) reply {
		b.login(t, "ada-1@example.com")
		return inbox(t, b, "ADA-1@example.com ")
	}},
	{"pending: a secret request", "200 {pending:[" + fmt.Sprintf(secretRow, "pending") + "]}", func(t *testing.T, b half) reply {
		return inboxRow(t, b, b.secret(t, false))
	}},
	{"pending: a secret request past its deadline", "200 {pending:[" + fmt.Sprintf(secretRow, "expired") + "]}", func(t *testing.T, b half) reply {
		return inboxRow(t, b, b.secret(t, true))
	}},
	{"pending: a request that nobody is responsible for is in everyone's Inbox", "200 {pending:[" + fmt.Sprintf(secretRow, "pending") + "]}", func(t *testing.T, b half) reply {
		recordID := b.everybodys(t)
		return inbox(t, b, "eve@example.com").only(recordID)
	}},
	{"pending: only the state that is asked for", "200 {listed:[0 1] pages:[1 0]}", func(t *testing.T, b half) reply {
		live, late := b.secret(t, false), b.secret(t, true)
		rows := func(state, id string) any {
			return float64(len(b.base().get(t, "/v1/pending?approver="+owner+"&state="+state).only(id).ids("pending", "record_id")))
		}
		return reply{status: http.StatusOK, body: map[string]any{
			"pages": []any{rows("pending", live), rows("pending", late)}, "listed": []any{rows("expired", live), rows("expired", late)},
		}}
	}},
	{"pending: a page at a time", "200 {as_the_whole_list:true pages:[2 2 1]}", func(t *testing.T, b half) reply {
		for range 5 {
			b.login(t, "ada-2@example.com")
		}
		return pagesOf(t, b, "ada-2@example.com", 2)
	}},
	{"pending: the last page of both states is full", "200 {as_the_whole_list:true pages:[2 2]}", func(t *testing.T, b half) reply {
		for range 4 {
			b.login(t, "ada-3@example.com")
		}
		return pagesOf(t, b, "ada-3@example.com", 2)
	}},
	{"pending: the last page of one state is full", "200 {next:[true false]}", func(t *testing.T, b half) reply {
		for range 4 {
			b.login(t, "ada-36@example.com")
		}
		const page = "/v1/pending?approver=ada-36@example.com&state=pending&limit=2"
		first := b.base().get(t, page).member("next_after")
		second := b.base().get(t, page+"&after="+url.QueryEscape(first))
		return reply{status: second.status, body: map[string]any{"next": []any{first != "", second.member("next_after") != ""}}}
	}},
	{"pending: the whole list has the expired rows last", "200 {states:[pending expired]}", func(t *testing.T, b half) reply {
		b.secret(t, true)
		b.secret(t, false)
		b.secret(t, true)
		var states []any
		for _, state := range slices.Compact(inbox(t, b, owner).ids("pending", "state")) {
			states = append(states, state)
		}
		return reply{status: http.StatusOK, body: map[string]any{"states": states}}
	}},
	{"pending: the pages of both states are in one order", "200 {newest_first:true oldest_first:true}", func(t *testing.T, b half) reply {
		first, second, third := b.secret(t, true), b.secret(t, false), b.secret(t, true)
		newest, _ := readPages(t, b, owner, ciphercontrol.PendingPage{Limit: 1})
		oldest, _ := readPages(t, b, owner, ciphercontrol.PendingPage{OldestFirst: true, Limit: 2})
		return reply{status: http.StatusOK, body: map[string]any{
			"newest_first": slices.Equal(newest[:min(3, len(newest))], []string{third, second, first}),
			"oldest_first": slices.Equal(oldest[max(0, len(oldest)-3):], []string{first, second, third}),
		}}
	}},
	{"pending: the pages of one state, oldest first", "200 {expired:true}", func(t *testing.T, b half) reply {
		first, _, third := b.secret(t, true), b.secret(t, false), b.secret(t, true)
		ids, _ := readPages(t, b, owner, ciphercontrol.PendingPage{State: "expired", OldestFirst: true, Limit: 1})
		return reply{status: http.StatusOK, body: map[string]any{"expired": slices.Equal(ids[max(0, len(ids)-2):], []string{first, third})}}
	}},
	{"pending: with no state asked for, newest first", "200 {the_expired_one_is_first:true}", func(t *testing.T, b half) reply {
		live, late := b.secret(t, false), b.secret(t, true)
		ids := b.base().get(t, "/v1/pending?approver="+owner).ids("pending", "record_id")
		first, second := slices.Index(ids, late), slices.Index(ids, live)
		return reply{status: http.StatusOK, body: map[string]any{"the_expired_one_is_first": first >= 0 && first < second}}
	}},
	{"pending: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=%20")
	}},
	{"pending: a group", "400 APPROVER_IS_GROUP", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=group:team@example.com")
	}},
	{"pending: a state there is none of", "400 STATE_INPUT", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=granted")
	}},
	{"pending: a page of none", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=0")
	}},
	{"pending: a limit that is no number", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=two")
	}},
	{"pending: a limit that cannot be read", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=%ZZ")
	}},
	{"pending: a place with no limit", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&after=e30")
	}},
	{"pending: a page with no state", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&limit=2")
	}},
	{"pending: a place that no page named", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=2&after=e30")
	}},
	{"pending: an empty place", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=2&after=")
	}},
	{"pending: an order with no limit", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&sort=requested_at")
	}},
	{"pending: an order there is none of", "400 PAGE_INVALID", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending?approver=ada@example.com&state=pending&limit=2&sort=-requested_at")
	}},

	{"count: two machine logins", "200 {pending:2}", func(t *testing.T, b half) reply {
		b.login(t, "ada-4@example.com")
		b.login(t, "ada-4@example.com")
		return count(t, b, "ada-4@example.com", "pending")
	}},
	{"count: none", "200 {pending:0}", func(t *testing.T, b half) reply {
		return count(t, b, "ada-none@example.com", "")
	}},
	{"count: pending rows, expired rows, both, and with no state asked for", "200 {pending:[1 2 3 1]}", func(t *testing.T, b half) reply {
		counts := func() [4]float64 {
			return [...]float64{
				count(t, b, owner, "pending").counted(), count(t, b, owner, "expired").counted(), count(t, b, owner, "").counted(),
				b.base().get(t, "/v1/pending/count?approver="+owner).counted(),
			}
		}
		before := counts()
		b.secret(t, true)
		b.secret(t, false)
		b.secret(t, true)
		var more []any
		for i, after := range counts() {
			more = append(more, after-before[i])
		}
		return reply{status: http.StatusOK, body: map[string]any{"pending": more}}
	}},
	{"count: a dismissed request is not counted", "200 {pending:-1}", func(t *testing.T, b half) reply {
		id := b.secret(t, true)
		before := count(t, b, owner, "expired").counted()
		dismiss(t, b, id, owner)
		return reply{status: http.StatusOK, body: map[string]any{"pending": count(t, b, owner, "expired").counted() - before}}
	}},
	{"count: a state there is none of", "400 STATE_INPUT", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending/count?approver=ada@example.com&state=granted")
	}},
	{"count: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/pending/count")
	}},

	{"approve: a secret request", "403 DECIDE_ON_BROKER_PAGE {approve_url:string}", func(t *testing.T, b half) reply {
		return approve(t, b, b.secret(t, false), cipherwire.DecideRequest{Approver: owner}, true)
	}},
	{"deny: a secret request", "403 DECIDE_ON_BROKER_PAGE {approve_url:string}", func(t *testing.T, b half) reply {
		return deny(t, b, b.secret(t, false), cipherwire.DecideRequest{Approver: owner}, true)
	}},
	{"approve: a record there is none of", "404 NOT_FOUND", func(t *testing.T, b half) reply {
		return approve(t, b, unknownRecord, decision(owner, "ABCD-1234"), true)
	}},
	{"approve: an id that is no record's", "400 RECORD_ID_INPUT", func(t *testing.T, b half) reply {
		return approve(t, b, "ABCD", decision(owner, "ABCD-1234"), true)
	}},
	{"approve: a member there is none of", "400 INVALID_DECISION", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/credential-requests/"+b.login(t, "ada-5@example.com").recordID+"/approve", `{"approver":"ada-5@example.com","colour":"red"}`)
	}},
	{"approve: two bodies", "400 INVALID_DECISION", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/credential-requests/"+b.login(t, "ada-6@example.com").recordID+"/approve", `{"approver":"ada-6@example.com"} {}`)
	}},
	{"approve: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-7@example.com")
		return approve(t, b, login.recordID, decision("", login.code), true)
	}},
	{"approve: half an account", "400 APPROVER_ACCOUNT_INPUT", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-8@example.com")
		request := decision("ada-8@example.com", login.code)
		request.ApproverIssuer = "https://issuer.example"
		return approve(t, b, login.recordID, request, true)
	}},
	{"approve: a machine login with no code", "400 CODE_REQUIRED", func(t *testing.T, b half) reply {
		return approve(t, b, b.login(t, "ada-9@example.com").recordID, cipherwire.DecideRequest{Approver: "ada-9@example.com"}, true)
	}},
	{"approve: a machine login with another code", "403 CODE_MISMATCH", func(t *testing.T, b half) reply {
		return approve(t, b, b.login(t, "ada-10@example.com").recordID, decision("ada-10@example.com", "WRONG-CODE"), true)
	}},
	{"approve: another person's machine login", "403 NOT_APPROVER", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-11@example.com")
		return approve(t, b, login.recordID, decision("eve@example.com", login.code), true)
	}},
	{"approve: a machine login", "200 {credential_id:string state:approved}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-12@example.com")
		return approve(t, b, login.recordID, decision("ada-12@example.com", login.code), false)
	}},
	{"approve: a code as a person types it", "200 {credential_id:string state:approved}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-13@example.com")
		typed := strings.ToLower(strings.Replace(login.code, "-", " ", 1))
		return approve(t, b, login.recordID, decision("ADA-13@example.com", typed), false)
	}},
	{"approve: a machine login a second time", "409 RECORD_TERMINAL", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-14@example.com")
		approve(t, b, login.recordID, decision("ada-14@example.com", login.code), false)
		return approve(t, b, login.recordID, decision("ada-14@example.com", login.code), false)
	}},
	{"approve: a machine login past its deadline", "409 RECORD_TERMINAL", func(t *testing.T, b half) reply {
		login := b.overdueLogin(t)
		return approve(t, b, login.recordID, decision(owner, login.code), false)
	}},
	{"approve: a machine login with scopes", "400 SCOPE_NOT_ASKED", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-15@example.com")
		return approve(t, b, login.recordID, decision("ada-15@example.com", login.code, "person"), false)
	}},
	{"approve: a sign-in with no scopes", "400 SCOPES_REQUIRED", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-16@example.com", "person")
		return approve(t, b, login.recordID, decision("ada-16@example.com", login.code), false)
	}},
	{"approve: a sign-in", "200 {credential_id:string state:approved}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-17@example.com", "issue-create", "person")
		return approve(t, b, login.recordID, decision("ada-17@example.com", login.code, "person"), false)
	}},
	{"approve: a sign-in with a scope it did not ask for", "400 SCOPE_NOT_ASKED", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-18@example.com", "person")
		return approve(t, b, login.recordID, decision("ada-18@example.com", login.code, "person", "issue-create"), false)
	}},
	{"approve: a sign-in with a scope no person may give", "400 SCOPE_NOT_CONSENTABLE", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-19@example.com", "person")
		return approve(t, b, login.recordID, decision("ada-19@example.com", login.code, "legion-status"), false)
	}},
	{"approve: a sign-in with an empty list", "200 {credential_id:string state:approved}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-20@example.com", "person")
		request := decision("ada-20@example.com", login.code)
		request.Scopes = &[]string{}
		return approve(t, b, login.recordID, request, false)
	}},
	{"approve: an approved login leaves the Inbox", "200 {pending:[]}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-21@example.com")
		approve(t, b, login.recordID, decision("ada-21@example.com", login.code), false)
		return inbox(t, b, "ada-21@example.com")
	}},
	{"deny: a machine login", "200 {state:denied}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-22@example.com")
		return deny(t, b, login.recordID, decision("ada-22@example.com", login.code), false)
	}},
	{"deny: a sign-in with scopes", "400 SCOPES_ON_DENIAL", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-23@example.com", "person")
		return deny(t, b, login.recordID, decision("ada-23@example.com", login.code, "person"), false)
	}},

	{"box: approved away from the browser", "403 BROWSER_SIGN_IN_REQUIRED", func(t *testing.T, b half) reply {
		box := b.box(t, "box-1@example.com")
		return approve(t, b, box.recordID, decision("box-1@example.com", box.code, "approve"), false)
	}},
	{"box: approved with no scopes", "400 SCOPES_REQUIRED", func(t *testing.T, b half) reply {
		box := b.box(t, "box-2@example.com")
		return approve(t, b, box.recordID, decision("box-2@example.com", box.code), true)
	}},
	{"box: approved with another scope", "400 SCOPES_REQUIRED", func(t *testing.T, b half) reply {
		box := b.box(t, "box-3@example.com")
		return approve(t, b, box.recordID, decision("box-3@example.com", box.code, "person"), true)
	}},
	{"box: approved with another code", "403 CODE_MISMATCH", func(t *testing.T, b half) reply {
		box := b.box(t, "box-4@example.com")
		return approve(t, b, box.recordID, decision("box-4@example.com", "WRONG-CODE", "approve"), true)
	}},
	{"box: approved by another person", "403 NOT_APPROVER", func(t *testing.T, b half) reply {
		box := b.box(t, "box-5@example.com")
		return approve(t, b, box.recordID, decision("eve@example.com", box.code, "approve"), true)
	}},
	{"box: approved", "200 {credential_id:null state:approved}", func(t *testing.T, b half) reply {
		box := b.box(t, "box-6@example.com")
		return approve(t, b, box.recordID, decision("box-6@example.com", box.code, "approve"), true)
	}},
	{"box: its sign-in then approves as the person", "200 {signins:[{approve:true created_at:string last_used_at:string machine:string signin_id:string thumbprint:string}]}", func(t *testing.T, b half) reply {
		box := b.box(t, "box-7@example.com")
		approve(t, b, box.recordID, decision("box-7@example.com", box.code, "approve"), true)
		return signIns(t, b, "box-7@example.com")
	}},
	{"box: denied", "200 {state:denied}", func(t *testing.T, b half) reply {
		box := b.box(t, "box-8@example.com")
		return deny(t, b, box.recordID, decision("box-8@example.com", box.code), true)
	}},
	{"box: approved after its sign-in ended", "409 RECORD_TERMINAL", func(t *testing.T, b half) reply {
		box := b.box(t, "box-9@example.com")
		revokeSignIn(t, b, signIns(t, b, "box-9@example.com").ids("signins", "signin_id")[0], "box-9@example.com")
		return approve(t, b, box.recordID, decision("box-9@example.com", box.code, "approve"), true)
	}},

	{"dismiss: an expired request", "200 {dismissed_at:string dismissed_by:string record_id:string}", func(t *testing.T, b half) reply {
		return dismiss(t, b, b.secret(t, true), owner)
	}},
	{"dismiss: it leaves the Inbox", "200 {pending:[]}", func(t *testing.T, b half) reply {
		id := b.secret(t, true)
		dismiss(t, b, id, owner)
		return inboxRow(t, b, id)
	}},
	{"dismiss: a second time answers the first", "200 {the_first_answer:true}", func(t *testing.T, b half) reply {
		id := b.secret(t, true)
		first, second := dismiss(t, b, id, owner), dismiss(t, b, id, owner)
		return reply{status: second.status, body: map[string]any{"the_first_answer": maps.Equal(first.body.(map[string]any), second.body.(map[string]any))}}
	}},
	{"dismiss: a request that still waits", "409 RECORD_PENDING", func(t *testing.T, b half) reply {
		return dismiss(t, b, b.secret(t, false), owner)
	}},
	{"dismiss: another person's", "403 NOT_APPROVER", func(t *testing.T, b half) reply {
		return dismiss(t, b, b.secret(t, true), "eve@example.com")
	}},
	{"dismiss: a decided login", "409 RECORD_TERMINAL", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-24@example.com")
		deny(t, b, login.recordID, decision("ada-24@example.com", login.code), false)
		return dismiss(t, b, login.recordID, "ada-24@example.com")
	}},
	{"dismiss: a record there is none of", "404 NOT_FOUND", func(t *testing.T, b half) reply {
		return dismiss(t, b, unknownRecord, owner)
	}},
	{"dismiss: an id that is no record's", "400 RECORD_ID_INPUT", func(t *testing.T, b half) reply {
		return dismiss(t, b, "ABCD", owner)
	}},
	{"dismiss: a member there is none of", "400 INVALID_DISMISSAL", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/credential-requests/"+unknownRecord+"/dismiss", `{"approver":"`+owner+`","code":"x"}`)
	}},
	{"dismiss: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return dismiss(t, b, unknownRecord, "")
	}},

	{"look up: a machine login", "200 " + fmt.Sprintf(loginRecord, "null", "null", "pending"), func(t *testing.T, b half) reply {
		return lookUp(t, b, b.login(t, "ada-25@example.com").code, false)
	}},
	{"look up: a sign-in", "200 " + fmt.Sprintf(loginRecord, "null", "[person]", "pending"), func(t *testing.T, b half) reply {
		return lookUp(t, b, b.login(t, "ada-26@example.com", "person").code, false)
	}},
	{"look up: a code as a person types it", "200 " + fmt.Sprintf(loginRecord, "null", "null", "pending"), func(t *testing.T, b half) reply {
		return lookUp(t, b, strings.ToLower(strings.ReplaceAll(b.login(t, "ada-27@example.com").code, "-", "")), false)
	}},
	{"look up: a login past its deadline", "200 " + fmt.Sprintf(loginRecord, "null", "null", "expired"), func(t *testing.T, b half) reply {
		return lookUp(t, b, b.overdueLogin(t).code, false)
	}},
	{"look up: an approved login", "200 " + fmt.Sprintf(loginRecord, "{at:string credential_id:string event:approved}", "null", "approved"), func(t *testing.T, b half) reply {
		login := b.login(t, "ada-28@example.com")
		approve(t, b, login.recordID, decision("ada-28@example.com", login.code), false)
		return lookUp(t, b, login.code, false)
	}},
	{"look up: a denied login", "200 " + fmt.Sprintf(loginRecord, "{at:string credential_id:null event:denied}", "null", "denied"), func(t *testing.T, b half) reply {
		login := b.login(t, "ada-29@example.com")
		deny(t, b, login.recordID, decision("ada-29@example.com", login.code), false)
		return lookUp(t, b, login.code, false)
	}},
	{"look up: a box's request", "200 " + fmt.Sprintf(boxRecord, "pending"), func(t *testing.T, b half) reply {
		return lookUp(t, b, b.box(t, "box-10@example.com").code, true)
	}},
	{"look up: a box's request away from the browser", "403 BROWSER_SIGN_IN_REQUIRED", func(t *testing.T, b half) reply {
		return lookUp(t, b, b.box(t, "box-11@example.com").code, false)
	}},
	{"look up: a box's request after its sign-in ended", "200 " + fmt.Sprintf(boxRecord, "revoked"), func(t *testing.T, b half) reply {
		box := b.box(t, "box-12@example.com")
		revokeSignIn(t, b, signIns(t, b, "box-12@example.com").ids("signins", "signin_id")[0], "box-12@example.com")
		return lookUp(t, b, box.code, true)
	}},
	{"look up: a code there is none of", "404 NO_SUCH_CODE", func(t *testing.T, b half) reply {
		return lookUp(t, b, "ZZZZ-ZZZZ", false)
	}},
	{"look up: no code", "400 CODE_REQUIRED", func(t *testing.T, b half) reply {
		return lookUp(t, b, "", false)
	}},
	{"look up: a member there is none of", "400 INVALID_LOOKUP", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/machine-logins/lookup", `{"code":"ABCD-1234","approver":"ada@example.com"}`)
	}},

	{"grants: none", "200 {grants:[]}", func(t *testing.T, b half) reply {
		return grants(t, b, "nobody@example.com")
	}},
	{"grants: an automatic one", "200 {grants:[{approver:null created_at:string decided_by:null enrollment:{kind:session operator:string runtime_id:string slot:null} " +
		"expires_at:string grant_id:string granted:automatic names:[string] record_id:null}]}", func(t *testing.T, b half) reply {
		id := b.grant(t)
		return grants(t, b, owner).only(id)
	}},
	{"grants: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/grants")
	}},
	{"revoke a grant: another person's", "403 NOT_APPROVER", func(t *testing.T, b half) reply {
		return revokeGrant(t, b, b.grant(t), "eve@example.com")
	}},
	{"revoke a grant", "200 {state:revoked}", func(t *testing.T, b half) reply {
		return revokeGrant(t, b, b.grant(t), owner)
	}},
	{"revoke a grant: a second time", "200 {state:revoked}", func(t *testing.T, b half) reply {
		id := b.grant(t)
		revokeGrant(t, b, id, owner)
		return revokeGrant(t, b, id, owner)
	}},
	{"revoke a grant: it leaves the list", "200 {grants:[]}", func(t *testing.T, b half) reply {
		id := b.grant(t)
		revokeGrant(t, b, id, owner)
		return grants(t, b, owner).only(id)
	}},
	{"revoke a grant: there is none", "404 NOT_FOUND", func(t *testing.T, b half) reply {
		return revokeGrant(t, b, unknownUUID, owner)
	}},
	{"revoke a grant: an id that is no grant's", "400 GRANT_ID_INPUT", func(t *testing.T, b half) reply {
		return revokeGrant(t, b, "grant", owner)
	}},
	{"revoke a grant: a member there is none of", "400 INVALID_REVOKE", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/grants/"+unknownUUID+"/revoke-by-approver", `{"person":"`+owner+`"}`)
	}},
	{"revoke a grant: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return revokeGrant(t, b, unknownUUID, "")
	}},

	{"machine logins: none", "200 {credentials:[]}", func(t *testing.T, b half) reply {
		return machineLogins(t, b, "nobody@example.com").only(owner)
	}},
	{"machine logins: an approved one", "200 {credentials:[" + fmt.Sprintf(credentialRow, "null", "null", "null") + "]}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-30@example.com")
		approved := approve(t, b, login.recordID, decision("ada-30@example.com", login.code), false)
		return machineLogins(t, b, "ada-30@example.com").only(approved.member("credential_id"))
	}},
	{"machine logins: an approved sign-in", "200 {credentials:[" + fmt.Sprintf(credentialRow, "[person]", "null", "null") + "]}", func(t *testing.T, b half) reply {
		login := b.login(t, "ada-31@example.com", "issue-create", "person")
		approved := approve(t, b, login.recordID, decision("ada-31@example.com", login.code, "person"), false)
		return machineLogins(t, b, "ada-31@example.com").only(approved.member("credential_id"))
	}},
	{"machine logins: a service's is in every list", "200 {credentials:[" + fmt.Sprintf(credentialRow, "null", "string", "string") + "]}", func(t *testing.T, b half) reply {
		id := b.serviceLogin(t)
		return machineLogins(t, b, "anybody@example.com").only(id)
	}},
	{"machine logins: no approver", "400 APPROVER_REQUIRED", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/launcher-credentials")
	}},
	{"revoke a machine login: another person's", "403 NOT_APPROVER", func(t *testing.T, b half) reply {
		return revokeMachineLogin(t, b, approvedLogin(t, b, "ada-32@example.com"), "eve@example.com")
	}},
	{"revoke a machine login", "200 {state:revoked}", func(t *testing.T, b half) reply {
		return revokeMachineLogin(t, b, approvedLogin(t, b, "ada-33@example.com"), "ada-33@example.com")
	}},
	{"revoke a machine login: a second time", "200 {state:revoked}", func(t *testing.T, b half) reply {
		id := approvedLogin(t, b, "ada-34@example.com")
		revokeMachineLogin(t, b, id, "ada-34@example.com")
		return revokeMachineLogin(t, b, id, "ada-34@example.com")
	}},
	{"revoke a machine login: it leaves the list", "200 {credentials:[]}", func(t *testing.T, b half) reply {
		id := approvedLogin(t, b, "ada-35@example.com")
		revokeMachineLogin(t, b, id, "ada-35@example.com")
		return machineLogins(t, b, "ada-35@example.com").only(id)
	}},
	{"revoke a machine login: anyone ends a service's", "200 {state:revoked}", func(t *testing.T, b half) reply {
		return revokeMachineLogin(t, b, b.serviceLogin(t), "anybody@example.com")
	}},
	{"revoke a machine login: there is none", "404 NOT_FOUND", func(t *testing.T, b half) reply {
		return revokeMachineLogin(t, b, unknownUUID, owner)
	}},
	{"revoke a machine login: an id that is no login's", "400 CREDENTIAL_ID_INPUT", func(t *testing.T, b half) reply {
		return revokeMachineLogin(t, b, "login", owner)
	}},
	{"revoke a machine login: a member there is none of", "400 INVALID_REVOKE", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/launcher-credentials/"+unknownUUID+"/revoke-by-approver", `[]`)
	}},

	{"sign-ins: none", "200 {signins:[]}", func(t *testing.T, b half) reply {
		return signIns(t, b, "nobody@example.com")
	}},
	{"sign-ins: a box's", "200 {signins:[{approve:false created_at:string last_used_at:string machine:string signin_id:string thumbprint:string}]}", func(t *testing.T, b half) reply {
		b.box(t, "box-13@example.com")
		return signIns(t, b, "BOX-13@example.com")
	}},
	{"sign-ins: no person", "400 PERSON_REQUIRED", func(t *testing.T, b half) reply {
		return b.base().get(t, "/v1/person-signins")
	}},
	{"revoke a sign-in: another person's", "404 NOT_FOUND", func(t *testing.T, b half) reply {
		b.box(t, "box-14@example.com")
		return revokeSignIn(t, b, signIns(t, b, "box-14@example.com").ids("signins", "signin_id")[0], "eve@example.com")
	}},
	{"revoke a sign-in", "200 {state:revoked tokens_ended:0}", func(t *testing.T, b half) reply {
		b.box(t, "box-15@example.com")
		return revokeSignIn(t, b, signIns(t, b, "box-15@example.com").ids("signins", "signin_id")[0], "box-15@example.com")
	}},
	{"revoke a sign-in: a second time", "200 {state:revoked tokens_ended:0}", func(t *testing.T, b half) reply {
		b.box(t, "box-16@example.com")
		id := signIns(t, b, "box-16@example.com").ids("signins", "signin_id")[0]
		revokeSignIn(t, b, id, "box-16@example.com")
		return revokeSignIn(t, b, id, "box-16@example.com")
	}},
	{"revoke a sign-in: it leaves the list", "200 {signins:[]}", func(t *testing.T, b half) reply {
		b.box(t, "box-17@example.com")
		revokeSignIn(t, b, signIns(t, b, "box-17@example.com").ids("signins", "signin_id")[0], "box-17@example.com")
		return signIns(t, b, "box-17@example.com")
	}},
	{"revoke a sign-in: an id that is no sign-in's", "400 SIGNIN_ID_INPUT", func(t *testing.T, b half) reply {
		return revokeSignIn(t, b, "sign-in", owner)
	}},
	{"revoke a sign-in: a member there is none of", "400 INVALID_REVOKE", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/person-signins/"+unknownUUID+"/revoke", `{"approver":"`+owner+`"}`)
	}},
	{"revoke a sign-in: no person", "400 PERSON_REQUIRED", func(t *testing.T, b half) reply {
		return revokeSignIn(t, b, unknownUUID, "")
	}},

	{"losses: a person's in a project, a limited person's and a project's", "204 null", func(t *testing.T, b half) reply {
		limited := loss("loser-1@example.com", "")
		limited.Limited = true
		return tell(t, b, loss("loser-1@example.com", "LOST"), limited, loss("", "LOST"))
	}},
	{"losses: told a second time", "204 null", func(t *testing.T, b half) reply {
		one := loss("loser-2@example.com", "LOST")
		tell(t, b, one)
		return tell(t, b, one)
	}},
	{"losses: one that names nobody, under an id that is no UUID", "204 null", func(t *testing.T, b half) reply {
		odd := loss("", "")
		odd.ID = "odd"
		return tell(t, b, odd)
	}},
	{"losses: the most that one request tells", "204 null", func(t *testing.T, b half) reply {
		return tell(t, b, manyLosses(cipherwire.MaxAccessLosses)...)
	}},
	{"losses: one more than the most", "400 INVALID_LOSSES", func(t *testing.T, b half) reply {
		return tell(t, b, manyLosses(cipherwire.MaxAccessLosses+1)...)
	}},
	{"losses: none", "400 INVALID_LOSSES", func(t *testing.T, b half) reply {
		return tell(t, b)
	}},
	{"losses: a member that no loss has", "400 INVALID_LOSSES", func(t *testing.T, b half) reply {
		return b.base().post(t, accessLosses, `{"losses":[{"team":"LOST"}]}`)
	}},
	{"losses: a body that is a list", "400 INVALID_LOSSES", func(t *testing.T, b half) reply {
		return b.base().post(t, accessLosses, `[]`)
	}},
	{"losses: two bodies", "400 INVALID_LOSSES", func(t *testing.T, b half) reply {
		return b.base().post(t, accessLosses, oneLoss+oneLoss)
	}},
	{"losses: a body of the most bytes", "204 null", func(t *testing.T, b half) reply {
		return b.base().post(t, accessLosses, oneLoss+strings.Repeat(" ", mostBytes-len(oneLoss)))
	}},
	{"losses: a body of one byte more", "413 REQUEST_TOO_LARGE", func(t *testing.T, b half) reply {
		return b.base().post(t, accessLosses, oneLoss+strings.Repeat(" ", mostBytes+1-len(oneLoss)))
	}},
	{"losses: no bearer", "401 ACCOUNT_TOKEN_INVALID", func(t *testing.T, b half) reply {
		return server{url: b.base().url}.post(t, accessLosses, oneLoss)
	}},

	{"session token: a session that is no address", "400 SESSION_TOKEN_INVALID", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.Session = ""
		return askSessionToken(t, b, asked)
	}},
	{"session token: an agent token that is no id", "400 SESSION_TOKEN_INVALID", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.AgentToken = "token"
		return askSessionToken(t, b, asked)
	}},
	{"session token: a member that the request has not", "400 SESSION_TOKEN_INVALID", func(t *testing.T, b half) reply {
		return b.base().post(t, "/v1/session-tokens", `{"role":"`+owner+`"}`)
	}},
	{"session token: an agent token past its end", "403 AGENT_TOKEN_ENDED", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.AgentTokenExpiresAt = new(time.Now().Add(-time.Minute))
		return askSessionToken(t, b, asked)
	}},
	{"session token: a proof of another agent token", "400 SESSION_PROOF_INVALID", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.AgentTokenHash = tokenHash("another agent token")
		return askSessionToken(t, b, asked)
	}},
	{"session token: a proof of another session's address", "400 SESSION_PROOF_INVALID", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.Session = "another-outside-agent"
		return askSessionToken(t, b, asked)
	}},
	{"session token: a proof of another route of the session", "400 SESSION_PROOF_INVALID", func(t *testing.T, b half) reply {
		return askSessionToken(t, b, sessionTokenAskedAt(t, newKey(t), "https://dispatch.example/api/v2/agents/outside-agent/envoy-messages"))
	}},
	{"session token: no proof", "400 SESSION_PROOF_INVALID", func(t *testing.T, b half) reply {
		asked := sessionTokenAsked(t, newKey(t))
		asked.Proof = ""
		return askSessionToken(t, b, asked)
	}},
	{"session token: no bearer", "401 ACCOUNT_TOKEN_INVALID", func(t *testing.T, b half) reply {
		return server{url: b.base().url}.post(t, "/v1/session-tokens", "{}")
	}},

	{"metadata", "200 {device_authorization_endpoint:string dpop_signing_alg_values_supported:[ES256] " +
		"grant_types_supported:[urn:ietf:params:oauth:grant-type:device_code refresh_token urn:ietf:params:oauth:grant-type:token-exchange] " +
		"introspection_endpoint:string issuer:string response_types_supported:[] revocation_endpoint:string scopes_supported:[machine dispatch] " +
		"subject_token_types_supported:[urn:envoy:params:oauth:token-type:pane-session urn:envoy:params:oauth:token-type:registered-session " +
		"urn:ietf:params:oauth:token-type:access_token] token_endpoint:string token_endpoint_auth_methods_supported:[none]}", func(t *testing.T, b half) reply {
		document := server{url: b.base().url}.get(t, "/.well-known/oauth-authorization-server")
		// A broker names the token type of each issuer that it is set up with, and base has none.
		members := document.body.(map[string]any)
		types, _ := members["subject_token_types_supported"].([]any)
		members["subject_token_types_supported"] = slices.DeleteFunc(types, func(one any) bool { return one == cipheroauth.SubjectTokenTypeKubernetes })
		return document
	}},
	{"metadata as the client reads it", "200 {device_grant:true dispatch_sign_in:true}", func(t *testing.T, b half) reply {
		capabilities, err := b.base().approver().Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return reply{status: http.StatusOK, body: map[string]any{"device_grant": capabilities.DeviceGrant, "dispatch_sign_in": capabilities.DispatchSignIn}}
	}},

	{"exchange: a daemon's token", "200 {access_token:string authority:{approve_only:false binding_generation:number on_behalf_of:string projects:[EXAMPLE] read_only:false scope:named} " +
		"expires_in:number issued_token_type:urn:ietf:params:oauth:token-type:access_token scope:legion-status token_type:DPoP}", func(t *testing.T, b half) reply {
		key := newKey(t)
		return b.trades().trade(t, ciphertest.PodExchangeForm(b.daemonToken(t), ""), b.trades().proof(t, key))
	}},
	{"exchange: a worker's token", "200 {access_token:string authority:{approve_only:false binding_generation:number on_behalf_of:string projects:[OTHER] read_only:false scope:named} " +
		"expires_in:number issued_token_type:urn:ietf:params:oauth:token-type:access_token scope: token_type:DPoP}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, workerTrade(t, b), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: a session the subject is not", "400 {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, with(workerTrade(t, b), "session", "another-session"), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: a subject token no issuer signed", "400 {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, ciphertest.PodExchangeForm("forged", ""), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: no subject token", "400 {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, with(workerTrade(t, b), "subject_token"), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: a client there is none of", "401 {error:invalid_client error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, with(workerTrade(t, b), "client_id", "another-client"), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: no client", "401 {error:invalid_client error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, with(workerTrade(t, b), "client_id"), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: a grant type there is none of", "400 {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, with(workerTrade(t, b), "grant_type", "password"), b.trades().proof(t, newKey(t)))
	}},
	{"exchange: no proof", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, workerTrade(t, b), "")
	}},
	{"exchange: a proof that is none", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, workerTrade(t, b), "not-a-proof")
	}},
	{"exchange: a proof for another URL", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, workerTrade(t, b), dpop(t, newKey(t), http.MethodPost, b.trades().url+"/v1/oauth/introspect"))
	}},
	{"exchange: a proof for another method", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().trade(t, workerTrade(t, b), dpop(t, newKey(t), http.MethodGet, b.trades().url+"/v1/oauth/token"))
	}},
	{"exchange: a proof that was used", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		proof := b.trades().proof(t, newKey(t))
		b.trades().trade(t, workerTrade(t, b), proof)
		return b.trades().trade(t, workerTrade(t, b), proof)
	}},
	{"exchange: a form that does not parse", "400 REQUEST_INVALID {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		return b.trades().send(t, http.MethodPost, "/v1/oauth/token", "application/x-www-form-urlencoded", "%zz", nil)
	}},

	{"introspect: a daemon's token", "200 " + fmt.Sprintf(introspected, "[EXAMPLE]", "", " scope:legion-status"), func(t *testing.T, b half) reply {
		return b.trades().introspect(t, url.Values{"token": {b.trades().accessToken(t, ciphertest.PodExchangeForm(b.daemonToken(t), ""))}})
	}},
	{"introspect: a worker's token", "200 " + fmt.Sprintf(introspected, "[OTHER]", "", ""), func(t *testing.T, b half) reply {
		return b.trades().introspect(t, url.Values{"token": {b.trades().accessToken(t, workerTrade(t, b))}})
	}},
	{"introspect: a revoked token", "200 {active:false}", func(t *testing.T, b half) reply {
		token := b.trades().accessToken(t, workerTrade(t, b))
		b.revoke(t, token)
		return b.trades().introspect(t, url.Values{"token": {token}})
	}},
	{"introspect: a token there is none of", "200 {active:false}", func(t *testing.T, b half) reply {
		return b.trades().introspect(t, url.Values{"token": {uuid.NewString()}})
	}},
	{"introspect: no token", "400 TOKEN_REQUIRED", func(t *testing.T, b half) reply {
		return b.trades().introspect(t, url.Values{"token": {""}})
	}},
	{"introspect: a form that does not parse", "400 INVALID_REQUEST", func(t *testing.T, b half) reply {
		return b.trades().send(t, http.MethodPost, "/v1/oauth/introspect", "application/x-www-form-urlencoded", "%zz", nil)
	}},
	{"introspect: no bearer", "401 ACCOUNT_TOKEN_INVALID", func(t *testing.T, b half) reply {
		return server{url: b.trades().url}.introspect(t, url.Values{"token": {uuid.NewString()}})
	}},

	{"refresh: a machine login's token", "200 {access_token:string credential_expires_at:string credential_id:string expires_in:number refresh_token:string scope:machine token_type:DPoP}", func(t *testing.T, b half) reply {
		refresh, key := b.refreshToken(t)
		return b.base().trade(t, refreshForm(refresh), b.base().proof(t, key))
	}},
	{"refresh: the token it answers is live", "200 {active:true client_id:agent-secrets-helper exp:number jkt:string scope:machine valid_for:number}", func(t *testing.T, b half) reply {
		refresh, key := b.refreshToken(t)
		token := b.base().trade(t, refreshForm(refresh), b.base().proof(t, key)).member("access_token")
		return b.base().introspect(t, url.Values{"token": {token}})
	}},
	{"refresh: with the token it answered", "200 {access_token:string credential_expires_at:string credential_id:string expires_in:number refresh_token:string scope:machine token_type:DPoP}", func(t *testing.T, b half) reply {
		refresh, key := b.refreshToken(t)
		next := b.base().trade(t, refreshForm(refresh), b.base().proof(t, key)).member("refresh_token")
		return b.base().trade(t, refreshForm(next), b.base().proof(t, key))
	}},
	{"refresh: a used token, soon after", "200 {access_token:string credential_expires_at:string credential_id:string expires_in:number refresh_token:string scope:machine token_type:DPoP}", func(t *testing.T, b half) reply {
		refresh, key := b.refreshToken(t)
		b.base().trade(t, refreshForm(refresh), b.base().proof(t, key))
		return b.base().trade(t, refreshForm(refresh), b.base().proof(t, key))
	}},
	{"refresh: another key", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		refresh, _ := b.refreshToken(t)
		return b.base().trade(t, refreshForm(refresh), b.base().proof(t, newKey(t)))
	}},
	{"refresh: a token there is none of", "400 {error:invalid_grant error_description:string}", func(t *testing.T, b half) reply {
		return b.base().trade(t, refreshForm("forged"), b.base().proof(t, newKey(t)))
	}},
	{"refresh: no proof", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		refresh, _ := b.refreshToken(t)
		return b.base().trade(t, refreshForm(refresh), "")
	}},

	{"delegate: a registered session", "200 {access_token:string authority:{approve_only:false binding_generation:number on_behalf_of:string owner:string projects:[ACME] read_only:false scope:named} " +
		"expires_in:number issued_token_type:urn:ietf:params:oauth:token-type:access_token scope: token_type:DPoP}", func(t *testing.T, b half) reply {
		at, actor, key, session := b.delegation(t)
		return at.trade(t, internalciphertest.DelegationForm(session, actor), at.proof(t, key))
	}},
	{"delegate: the token it answers", "200 {act:{sub:string} active:true authority:{approve_only:false binding_generation:number on_behalf_of:string owner:string projects:[ACME] read_only:false scope:named} " +
		"client_id:dispatch-token-exchange exp:number jkt:string person:string project_scope:delegated projects:[ACME] session:string sub:string valid_for:number}", func(t *testing.T, b half) reply {
		at, actor, key, session := b.delegation(t)
		token := at.trade(t, internalciphertest.DelegationForm(session, actor), at.proof(t, key)).member("access_token")
		return at.introspect(t, url.Values{"token": {token}})
	}},
	{"delegate: a session nobody registered", "400 DELEGATION_SUBJECT_NOT_REGISTERED {error:invalid_grant error_description:string}", func(t *testing.T, b half) reply {
		at, actor, key, _ := b.delegation(t)
		return at.trade(t, internalciphertest.DelegationForm("nobody", actor), at.proof(t, key))
	}},
	{"delegate: the actor's token under another key", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		at, actor, _, session := b.delegation(t)
		return at.trade(t, internalciphertest.DelegationForm(session, actor), at.proof(t, newKey(t)))
	}},
	{"delegate: no proof", "400 {error:invalid_dpop_proof error_description:string}", func(t *testing.T, b half) reply {
		at, actor, _, session := b.delegation(t)
		return at.trade(t, internalciphertest.DelegationForm(session, actor), "")
	}},
	{"delegate: no actor", "400 DELEGATION_ACTOR_NOT_A_DAEMON {error:invalid_grant error_description:string}", func(t *testing.T, b half) reply {
		at, _, key, session := b.delegation(t)
		return at.trade(t, with(internalciphertest.DelegationForm(session, ""), "actor_token"), at.proof(t, key))
	}},
	{"delegate: an actor of no type", "400 DELEGATION_REQUEST_INVALID {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		at, actor, key, session := b.delegation(t)
		return at.trade(t, with(internalciphertest.DelegationForm(session, actor), "actor_token_type"), at.proof(t, key))
	}},
	{"delegate: two session names", "400 DELEGATION_REQUEST_INVALID {error:invalid_request error_description:string}", func(t *testing.T, b half) reply {
		at, actor, key, session := b.delegation(t)
		return at.trade(t, with(internalciphertest.DelegationForm(session, actor), "session", "another"), at.proof(t, key))
	}},
}

const (
	loginRecord = "{approver:string decided:%s dispatch_scopes:%s enrollment:null expires_at:string " +
		"identifiers:[string] kind:launcher_credential lifetime_seconds:number machine_account:null reason:string record_id:string " +
		"requested_at:string rules_version:string service:null session:{enrollment:null request:null} state:%s thumbprint:null}"
	boxRecord = "{approver:string decided:null dispatch_scopes:null enrollment:null expires_at:string identifiers:[] " +
		"kind:person_signin_approve lifetime_seconds:null machine_account:string reason:string record_id:string " +
		"requested_at:string rules_version:string service:null session:{enrollment:null request:null} state:%s thumbprint:string}"
	credentialRow = "{approved_by:string credential_id:string dispatch_scopes:%s expired:false expires_at:string host:string issued_at:string " +
		"person:null reason:string service:%s subject:%s}"
	introspected = "{active:true authority:{approve_only:false binding_generation:number on_behalf_of:string %[2]sprojects:%[1]s read_only:false scope:named} " +
		"client_id:dispatch-token-exchange exp:number jkt:string person:string project_scope:named projects:%[1]s%[3]s session:string valid_for:number}"
)

func inboxRow(t *testing.T, b half, recordID string) reply {
	t.Helper()
	return inbox(t, b, owner).only(recordID)
}

func approvedLogin(t *testing.T, b half, person string) (credentialID string) {
	t.Helper()
	login := b.login(t, person)
	return approve(t, b, login.recordID, decision(person, login.code), false).member("credential_id")
}

func (s server) accessToken(t *testing.T, form url.Values) string {
	t.Helper()
	answer := s.trade(t, form, s.proof(t, newKey(t)))
	if answer.member("access_token") == "" {
		t.Fatalf("the trade answered %s, want an access token", answer)
	}
	return answer.member("access_token")
}

func refreshForm(refresh string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {cipheroauth.ClientID}, "refresh_token": {refresh}}
}
