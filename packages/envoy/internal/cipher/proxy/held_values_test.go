package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The one secret these rows grant: HELD_TOKEN, shared and agent-tier, so a session is granted it
// at once, behind heldKind by its own proxy tag.
const (
	heldName      = "HELD_TOKEN"
	heldRealValue = "the-real-held-token"
	heldKind      = "held"
	heldAudience  = "broker"
	heldSession   = "sami@example.com"
)

// heldFile is the broker's profiles file: heldKind on the bound host, whose stored values travel
// in Authorization, and no profile.
var heldFile = policytest.KindsFileOf(`[{"name": "` + heldKind + `", "hosts": ["` + boundHost + `"], "headers": ["authorization"], "ways": ["swap"]}]`)

// countedGrants is a broker's request machine as the proxy's grant source, counting each
// connection check (AirlockConnection) and each release (AirlockValues) the proxy asks of it.
type countedGrants struct {
	*requests.Machine
	connections, releases atomic.Int64
}

func (g *countedGrants) AirlockConnection(ctx context.Context, presented string) (requests.AirlockConnection, error) {
	g.connections.Add(1)
	return g.Machine.AirlockConnection(ctx, presented)
}

func (g *countedGrants) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	g.releases.Add(1)
	return g.Machine.AirlockValues(ctx, grantID)
}

// heldBroker is the rig with a broker's request machine behind its proxy: a database of its own,
// the store holding HELD_TOKEN, and one live session of heldSession's.
type heldBroker struct {
	*rig
	st           *store.Store
	local        *memory.Store
	grants       *countedGrants
	enrollmentID string
	key          *ecdsa.PrivateKey
}

func newHeldBroker(t *testing.T) *heldBroker {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(policytest.Proxied(policytest.Secret(heldName, policy.OwnerShared, policy.TierAgent, heldRealValue), heldKind))
	b := &heldBroker{st: st, local: local}
	b.grants = &countedGrants{Machine: b.machine(t, policytest.BoundProfiled(t, local, st, heldFile))}
	b.rig = newRig(t, Options{Grants: b.grants})
	b.enrollmentID, b.key = ciphertest.InsertSession(t, st.Pool, heldSession)
	return b
}

// machine is a broker process over the rig's database and store deciding under current, as
// cmd/cipherd wires one.
func (b *heldBroker) machine(t *testing.T, current *policy.Current) *requests.Machine {
	t.Helper()
	m := &requests.Machine{
		Store: b.st, Policy: current, Secrets: b.local, PendingTTL: 12 * time.Hour,
		Audience: heldAudience, Skew: time.Minute, Replay: replayOnce(b.st),
		AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots: func() string {
			return "-----BEGIN CERTIFICATE-----\nheld-values-airlock-ca\n-----END CERTIFICATE-----\n"
		},
	}
	m.Chain = requests.NewChainVerifier(b.st, heldAudience, time.Minute, current)
	return m
}

// grant is a grant of HELD_TOKEN to the session, which its own release (Values) holds behind the
// proxy: its id, the proxy password and HELD_TOKEN's placeholder.
func (b *heldBroker) grant(t *testing.T) (grantID, password, held string) {
	t.Helper()
	return b.grantFor(t, nil)
}

func (b *heldBroker) grantFor(t *testing.T, lifetime *int) (grantID, password, held string) {
	t.Helper()
	signed, err := record.Sign(b.key, heldAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: heldName, Actions: []string{"inject"}}},
		"call the service through the proxy", "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := b.grants.Create(t.Context(), fixturePrincipal(t, b.grants.Machine, b.enrollmentID), signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a grant at once", heldName, request, err)
	}
	release, err := b.grants.Values(t.Context(), *request.GrantID, b.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want it held behind the proxy", heldName, release, err)
	}
	return *request.GrantID, release.Airlock.ProxyPassword, placeholderOf(t, release.Airlock, heldName, requests.SlotValue)
}

func TestAirlockBasicCredentialDoesNotWrap(t *testing.T) {
	b := newHeldBroker(t)
	grantID, _, held := b.grant(t)
	password := "airlock-" + strings.Repeat("A", 32)
	tag, err := b.st.Pool.Exec(t.Context(), `insert into airlock_placeholders
		(placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select $1, $2, id, $3, '~proxy-password', expires_at from grants where id = $4`,
		placeholder.Hash(password), password, heldName, grantID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant a compact credential for the live grant: %v, %v", tag, err)
	}
	const target = boundHost + ":443"
	const header = "Proxy-Authorization: Basic "

	mime := func(credential string) string {
		encoded := base64.StdEncoding.EncodeToString([]byte(credential))
		var lines []string
		for len(encoded) > 76 {
			lines = append(lines, encoded[:76])
			encoded = encoded[76:]
		}
		return strings.Join(append(lines, encoded), "\n")
	}
	for _, prefix := range []string{
		"agent-secrets-placeholder-",
		"agent-secrets-placeholder-result-",
		"agent-secrets-placeholder-approve-",
	} {
		old := cipheraddr.AirlockProxyUser + ":" + prefix + strings.Repeat("A", 32)
		wrapped := mime(old)
		if !strings.Contains(wrapped, "\n") {
			t.Fatalf("old %d-byte password did not wrap", len(old)-len(cipheraddr.AirlockProxyUser)-1)
		}
		answer, _ := b.requestRaw(http.MethodConnect, target, target, header+wrapped+"\r\n")
		if answer.StatusCode != http.StatusBadRequest {
			t.Errorf("wrapped credential answered %d; want 400", answer.StatusCode)
		}
		answer, _ = b.requestRaw(http.MethodConnect, target, target, header+strings.ReplaceAll(wrapped, "\n", "")+"\r\n")
		if answer.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("same unwrapped credential answered %d; want 407", answer.StatusCode)
		}
	}

	legacy := cipheraddr.AirlockProxyUser + ":" + held
	legacyAnswer, legacyConn, _ := b.connectRaw(target, header+base64.StdEncoding.EncodeToString([]byte(legacy))+"\r\n")
	legacyConn.Close()
	if legacyAnswer.StatusCode != http.StatusOK {
		t.Fatalf("unwrapped application placeholder answered %d; want 200", legacyAnswer.StatusCode)
	}

	credential := cipheraddr.AirlockProxyUser + ":" + password
	encoded := mime(credential)
	if len(credential) > 57 || strings.Contains(encoded, "\n") {
		t.Fatalf("compact %d-byte credential; want at most 57 bytes and one Base64 line", len(credential))
	}
	answer, conn, _ := b.connectRaw(target, header+encoded+"\r\n")
	conn.Close()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("compact credential answered %d; want 200", answer.StatusCode)
	}
	client := b.client(password)
	b.call(client, held).served(t, "separate proxy password and application placeholder")
	const route = "https://" + boundHost + "/v1/things"
	for _, row := range []struct {
		name, url string
		headers   []string
	}{
		{name: "query", url: route + "?probe=before" + password},
		{name: "decoded Basic header", url: route, headers: []string{
			"X-Proxy-Canary", "Basic " + base64.StdEncoding.EncodeToString([]byte("user:before"+password)),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(b.requests())
			fields := append([]string{"Authorization", "Bearer " + held}, row.headers...)
			resp, _ := b.get(client, row.url, fields...)
			if resp.StatusCode != http.StatusForbidden || resp.Header.Get(codeHeader) != codePlaceholderLeft || len(b.requests()) != before {
				t.Fatalf("the proxy let a credential reach the service or gave the wrong refusal: status=%d code=%s upstream=%d",
					resp.StatusCode, resp.Header.Get(codeHeader), len(b.requests())-before)
			}
		})
	}

	last := byte('A')
	if password[len(password)-1] == last {
		last = 'B'
	}
	wrong := cipheraddr.AirlockProxyUser + ":" + password[:len(password)-1] + string(last)
	answer, _ = b.requestRaw(http.MethodConnect, target, target, header+mime(wrong)+"\r\n")
	if answer.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("one-byte-different credential answered %d; want 407", answer.StatusCode)
	}
}

// heldAnswer is what one call of the bound host through the proxy came back with: its status, the
// proxy's code where the proxy answered it, its body, and the requests it reached the service with.
type heldAnswer struct {
	status     int
	code, body string
	seen       []seenRequest
}

// call is one GET of the bound host on client, carrying held in Authorization as the session's
// command carries it.
func (b *heldBroker) call(client *http.Client, held string) heldAnswer {
	b.t.Helper()
	seen := len(b.requests())
	answer, body := b.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+held)
	return heldAnswer{status: answer.StatusCode, code: answer.Header.Get(codeHeader), body: body, seen: b.requests()[seen:]}
}

// served fails t unless c reached the service once, with HELD_TOKEN's value swapped in.
func (c heldAnswer) served(t *testing.T, what string) {
	t.Helper()
	if c.status != http.StatusOK || len(c.seen) != 1 || c.seen[0].Header.Get("Authorization") != "Bearer "+heldRealValue {
		t.Fatalf("%s answered %d %s %q and reached the service %d times; want it carried once with HELD_TOKEN's value", what, c.status, c.code, c.body, len(c.seen))
	}
}

// grantUsed is how many grant.used rows grantID has: one for each release.
func (b *heldBroker) grantUsed(t *testing.T, grantID string) int {
	t.Helper()
	var n int
	if err := b.st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&n); err != nil {
		t.Fatalf("count grant %s's grant.used rows: %v", grantID, err)
	}
	return n
}

// requireUnrevoked fails t unless grantID is unrevoked, with no grant.revoked row.
func (b *heldBroker) requireUnrevoked(t *testing.T, grantID, when string) {
	t.Helper()
	var revoked bool
	var rows int
	if err := b.st.Pool.QueryRow(t.Context(), `select revoked_at is not null, (select count(*) from audit where kind='grant.revoked' and grant_id=$1) from grants where id=$1`, grantID).Scan(&revoked, &rows); err != nil {
		t.Fatalf("read grant %s: %v", grantID, err)
	}
	if revoked || rows != 0 {
		t.Fatalf("%s grant %s is revoked=%t with %d grant.revoked rows; want it live, with none", when, grantID, revoked, rows)
	}
}

// holdHead begins a transaction of the test's that holds the policy head for update, as a
// revision's commit takes it (store.CommitPolicyRevision): every read of the head for share,
// which each fenced release makes first, waits behind it until let goes.
func (b *heldBroker) holdHead(t *testing.T) (letGo func()) {
	t.Helper()
	tx, err := b.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the head's holder: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
		t.Fatalf("hold the policy head: %v", err)
	}
	return func() {
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("let the head go: %v", err)
		}
	}
}

// TestACachedValueIsNotANewRelease: the first call of a grant through the proxy reads its values
// through the broker's release, AirlockValues, once, which writes one grant.used row. With the
// policy head then held for update, so that any fenced read of it would wait, two more calls on the
// same connection are answered from the pod's cache: each completes, reads no head, runs no
// release and writes no grant.used row, while the connection check (AirlockConnection) still runs
// for each of them. A revoke of the grant then commits, and the next call on that connection is
// refused 407 GRANT_NOT_LIVE by the connection check without reaching the service, whatever the
// pod still holds.
func TestACachedValueIsNotANewRelease(t *testing.T) {
	b := newHeldBroker(t)
	grantID, password, held := b.grant(t)
	client := b.client(password)
	used := b.grantUsed(t, grantID)
	b.call(client, held).served(t, "the first call of the grant")
	if got := b.grants.releases.Load(); got != 1 {
		t.Fatalf("the first call ran AirlockValues %d times; want once", got)
	}
	if got := b.grantUsed(t, grantID); got != used+1 {
		t.Fatalf("the first call wrote %d grant.used rows; want the one of its release", got-used)
	}
	letGo := b.holdHead(t)
	connections := b.grants.connections.Load()
	for i := range 2 {
		b.call(client, held).served(t, fmt.Sprintf("cached call %d, with the policy head held for update", i+1))
	}
	letGo()
	if got := b.grants.releases.Load(); got != 1 {
		t.Fatalf("the cached calls ran AirlockValues %d more times; want none", got-1)
	}
	if got := b.grantUsed(t, grantID); got != used+1 {
		t.Fatalf("the cached calls wrote %d grant.used rows; want none", got-used-1)
	}
	if err := b.grants.RevokeGrant(t.Context(), grantID, b.enrollmentID, nil); err != nil {
		t.Fatalf("revoke the grant: %v", err)
	}
	if after := b.call(client, held); after.status != http.StatusProxyAuthRequired || after.code != codeGrantNotLive || len(after.seen) != 0 {
		t.Fatalf("the call after the grant's revoke committed answered %d %s %q and reached the service %d times; want 407 %s and nothing carried", after.status, after.code, after.body, len(after.seen), codeGrantNotLive)
	}
	if got := b.grants.connections.Load() - connections; got < 3 {
		t.Fatalf("the two cached calls and the one after the revoke ran the connection check %d times; want it run for each", got)
	}
}

// TestAGenerationActivationAloneRevokesNoGrant: the proxy holds a grant's values on a pod whose
// broker serves profile generation 0, and another process activates generation 1 of the same
// file, which this pod's broker cannot reach. Nothing revokes the grant: the pod's next call of it
// is answered from the values it holds, with no head read, the grant has no grant.revoked row,
// and the process at the head releases it.
func TestAGenerationActivationAloneRevokesNoGrant(t *testing.T) {
	b := newHeldBroker(t)
	grantID, password, held := b.grant(t)
	client := b.client(password)
	b.call(client, held).served(t, "the first call of the grant")
	activated := policytest.Roll(t, b.grants.Policy, b.local, b.st, heldFile)
	b.call(client, held).served(t, "the call after another process activated the next generation")
	if got := b.grants.releases.Load(); got != 1 {
		t.Fatalf("the pod ran AirlockValues %d times; want the first call's alone", got)
	}
	b.requireUnrevoked(t, grantID, "after another process activated the next generation,")
	release, err := b.machine(t, activated).Values(t.Context(), grantID, b.enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("the release of the grant on the process at the head = %+v, %v; want it released", release, err)
	}
	b.requireUnrevoked(t, grantID, "after the process at the head released it,")
}

// TestAStaleReleaseAtTheProxyAnswers503PolicyStale: a grant the session released, whose values
// the proxy has not read, on a pod whose broker serves profile generation 0, once another process
// has activated generation 1, which this pod's broker cannot reach. The proxy's first call of it
// runs the release (AirlockValues), whose fence refuses policy.ErrPolicyStale: the call is answered
// 503 POLICY_STALE, the code the API port answers, never the 403 a refusal of the grant is; nothing
// reaches the service, no grant.used row is written, and the grant is not revoked.
func TestAStaleReleaseAtTheProxyAnswers503PolicyStale(t *testing.T) {
	b := newHeldBroker(t)
	grantID, password, held := b.grant(t)
	policytest.Roll(t, b.grants.Policy, b.local, b.st, heldFile)
	used := b.grantUsed(t, grantID)
	stale := b.call(b.client(password), held)
	if stale.status != http.StatusServiceUnavailable || stale.code != codePolicyStale || len(stale.seen) != 0 || strings.Contains(stale.body, heldRealValue) {
		t.Fatalf("the proxy's release on a broker behind the committed generation answered %d %s %q and reached the service %d times; want 503 %s and nothing carried", stale.status, stale.code, stale.body, len(stale.seen), codePolicyStale)
	}
	if got := b.grants.releases.Load(); got != 1 {
		t.Fatalf("the call ran AirlockValues %d times; want once", got)
	}
	if got := b.grantUsed(t, grantID); got != used {
		t.Fatalf("the refused release wrote %d grant.used rows; want none", got-used)
	}
	b.requireUnrevoked(t, grantID, "after the stale release,")
}

const roleReaderGroup = "reader-team@example.com"

func newRoleReaderBroker(t *testing.T) (*heldBroker, *groupstest.Directory) {
	t.Helper()
	const account = "reader-box@sample-project.iam.gserviceaccount.com"
	const role = "engineering"
	st := storetest.Open(t)
	directory := groupstest.New()
	directory.Set(roleReaderGroup, heldSession)
	name := policytest.TypeSecret(heldName, "group:"+roleReaderGroup, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	name.Tags[policy.TagRequesterRole] = role
	local := memory.New(policytest.Proxied(name, heldKind))
	loader := policytest.Loader(local)
	loader.Groups = directory
	loader.Profiles = policytest.Profiles(t, strings.Replace(heldFile, `["swap"]`, `["mint"]`, 1))
	b := &heldBroker{st: st, local: local}
	m := b.machine(t, policytest.Bound(t, loader, st, nil))
	m.Groups, m.Chain.Groups = directory, directory
	provider, err := google.New(google.Config{})
	if err != nil {
		t.Fatal(err)
	}
	m.Subjects, err = identity.NewRegistry([]identity.Provider{provider}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.BoxRequesterRoles = map[identity.Account]string{{Kind: google.Kind, Address: account}: role}
	m.Minters = map[string]requests.TypeMinter{
		policy.TypeGoogleServiceAccount: {
			Metadata: func(_ context.Context, req secrets.MintRequest) (secrets.Metadata, error) {
				_, err := secrets.ParseValue(req.Type, req.Value)
				return secrets.Metadata{}, err
			},
			Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				return secrets.Minted{Value: heldRealValue, Expires: time.Now().Add(time.Hour)}, nil
			},
		},
	}
	b.enrollmentID, b.key = ciphertest.InsertSession(t, st.Pool, heldSession)
	ctx := t.Context()
	var thumbprint string
	if err := st.Pool.QueryRow(ctx, `select c.key_thumbprint from launcher_credentials c
  join enrollments e on e.launcher_credential_id=c.id where e.id=$1`, b.enrollmentID).Scan(&thumbprint); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `update launcher_credentials set subject=$2, service=$3
  where id=(select launcher_credential_id from enrollments where id=$1)`, b.enrollmentID,
		google.PersonSubject(heldSession, account, thumbprint), "devbox"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into person_signins (person, thumbprint, machine_account, issuer, subject)
  values ($1,$2,$3,$4,$5)`, heldSession, thumbprint, account, "https://accounts.example.com", "test-account-id"); err != nil {
		t.Fatal(err)
	}
	b.grants = &countedGrants{Machine: m}
	b.rig = newRig(t, Options{Grants: b.grants, Clock: clocktest.New(time.Now())})
	return b, directory
}

func TestRoleReaderAirlockDistinguishesAnUnreadGroupFromRevocation(t *testing.T) {
	for _, scenario := range []string{"unread requester group", "revoked grant"} {
		t.Run(scenario, func(t *testing.T) {
			b, directory := newRoleReaderBroker(t)
			grantID, password, placeholder := b.grantFor(t, new(600))
			stand := newSocketStand(b.rig)
			dialer := websocket.Dialer{
				Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", password), Host: b.addr}),
				TLSClientConfig: &tls.Config{RootCAs: b.trust},
			}
			headers := http.Header{"Authorization": {"Bearer " + placeholder}}
			socket, upgraded, err := dialer.DialContext(testwait.Context(t), "wss://"+boundHost+socketPath, headers)
			if err != nil {
				if upgraded != nil {
					t.Fatalf("open the role reader WebSocket: HTTP %d: %v", upgraded.StatusCode, err)
				}
				t.Fatalf("open the role reader WebSocket: %v", err)
			}
			t.Cleanup(func() { _ = socket.Close() })
			exchange(t, socket, websocket.TextMessage, "the grant is live")
			entry := heldEntry(b.proxy, grantID)
			if entry == nil {
				t.Fatal("the proxy did not cache the live grant")
			}
			const target = boundHost + ":443"
			before := len(b.requests())
			if scenario == "unread requester group" {
				directory.MarkStale(roleReaderGroup)
				answer, body := b.requestRaw(http.MethodConnect, target, target, basic(password))
				if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != "ROSTER_UNAVAILABLE" ||
					!strings.Contains(body, roleReaderGroup) || !strings.Contains(body, "try again") || len(b.requests()) != before {
					t.Errorf("new CONNECT with an unread requester group = %d %s %q, reached service %d times; want 503 ROSTER_UNAVAILABLE naming the group and asking for a retry, and no upstream calls",
						answer.StatusCode, answer.Header.Get(codeHeader), body, len(b.requests())-before)
				}
				b.watchTick(t)
				survived := testwait.Until(t, "the open call watch to read the paused grant", func() (bool, bool) {
					watch := b.proxy.carried
					watch.mu.Lock()
					defer watch.mu.Unlock()
					grant := watch.watches[grantID]
					if grant == nil {
						return false, true
					}
					if grant.latest == nil {
						return false, false
					}
					return grant.latest.cut == nil, true
				})
				if !survived {
					testwait.Receive(t, "the upstream WebSocket to close after the unread-group watch", stand.ended)
					joins := b.logs.linesAtLeast(t, joinMessage, 1)
					t.Fatalf("the watch ended the open call with status %v while its requester group was unread; want it to keep carrying the call", joins[0].fields["status"])
				}
				exchange(t, socket, websocket.TextMessage, "the requester group is unread")
				if heldEntry(b.proxy, grantID) != entry || cleared(entry) {
					t.Fatal("the pause evicted the live grant")
				}
				b.requireUnrevoked(t, grantID, "with the requester group unread,")
				directory.Set(roleReaderGroup, heldSession)
				b.call(b.client(password), placeholder).served(t, "a new call when the requester group recovers")
				return
			}
			if err := b.grants.RevokeGrant(t.Context(), grantID, b.enrollmentID, nil); err != nil {
				t.Fatalf("revoke the role grant: %v", err)
			}
			_, err = b.grants.AirlockConnection(t.Context(), password)
			var ended *requests.EndedGrantError
			if !errors.As(err, &ended) || ended.GrantID != grantID {
				t.Fatalf("read the revoked grant: %v; want EndedGrantError for the grant", err)
			}
			b.watchTick(t)
			testwait.Receive(t, "the upstream WebSocket to close after the real revoke", stand.ended)
			joins := b.logs.linesAtLeast(t, joinMessage, 1)
			if joins[0].fields["status"] != int64(http.StatusProxyAuthRequired) || joins[0].fields["grant"] != grantID {
				t.Fatalf("the watch logged %v after revocation; want 407 for the grant", joins[0].fields)
			}
			if heldEntry(b.proxy, grantID) != nil || !cleared(entry) {
				t.Fatal("the revoked grant still has held values")
			}
			answer, body := b.requestRaw(http.MethodConnect, target, target, basic(password))
			refusedEnded(t, "new CONNECT after revoke", answer, body, "")
			if len(b.requests()) != before {
				t.Fatal("the revoked grant reached the upstream service")
			}
		})
	}
}
