package api_test

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // logtest.SetDefault captures the missing-evidence refusal after sweep.
func TestDaemonDelegationTradeAfterPodStops(t *testing.T) {
	for _, state := range []string{"released", "expired", "swept"} {
		t.Run(state, func(t *testing.T) {
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			f := ciphertest.NewDelegationRig(t)
			podForm := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, f.Subject.Account, f.Subject.PodUID), f.Subject.Session)
			pod := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, podForm)
			if pod.Status != http.StatusOK || pod.AccessToken == "" {
				t.Fatalf("ordinary pod before %s = %d %s, want 200", state, pod.Status, pod.Body)
			}
			requireDaemonDelegationToken(t, f.Response)
			if state == "released" {
				releaseDelegationSubject(t, f)
			} else {
				delegationExec(t, f.Broker, `update oauth_pod_sessions set expires_at = now() - interval '1 second' where session = $1`, f.Subject.Session)
				if state == "swept" {
					if err := oauthstore.New(f.Broker.Store.Pool).Sweep(testwait.Context(t)); err != nil {
						t.Fatal(err)
					}
				}
			}
			var transient int
			if err := f.Broker.Store.Pool.QueryRow(testwait.Context(t),
				`select count(*) from oauth_pod_sessions where session = $1`, f.Subject.Session).Scan(&transient); err != nil {
				t.Fatal(err)
			}
			wantTransient := 1
			if state == "swept" {
				wantTransient = 0
			}
			if transient != wantTransient {
				t.Errorf("transient registrations after %s = %d, want %d", state, transient, wantTransient)
			}
			if got, want := delegationEvidence(t, f.Broker, f.Subject.Session),
				ciphertest.DelegationDaemonAccount+" "+ciphertest.DelegationAccount+" "+f.Broker.PodIssuerURL(); got != want {
				t.Fatalf("permanent evidence after %s = %q, want %q", state, got, want)
			}
			response := f.Trade(t, f.Subject.Session)
			requireDaemonDelegationToken(t, response)
			assertDaemonDelegationIdentity(t, f, f.Subject, response, time.Now())
			if state == "swept" {
				delegationExec(t, f.Broker, `update pod_session_registrars set verified_account = null where session_name = $1`, f.Subject.Session)
				requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, f.Daemon.Key,
					ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), "invalid_grant", "DELEGATION_SUBJECT_EVIDENCE_MISSING",
					ciphertest.DelegationDaemonSession, "register", "verified", "pod")
				delegationExec(t, f.Broker, `update pod_session_registrars set verified_account = $2 where session_name = $1`, f.Subject.Session, f.Subject.Account)
				requireDaemonDelegationToken(t, f.Trade(t, f.Subject.Session))
			}
		})
	}
}

func TestDaemonDelegationReleasedPodExchange(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t)
	form := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, f.Subject.Account, f.Subject.PodUID), f.Subject.Session)
	before := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, form)
	if before.Status != http.StatusOK || before.AccessToken == "" {
		t.Fatalf("ordinary pod before release = %d %s, want 200", before.Status, before.Body)
	}
	releaseDelegationSubject(t, f)
	beforeCounts := delegationTokenCounts(t, f.Broker)
	after := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, form)
	refusal := decode[daemonDelegationRefusal](t, after.Body)
	if after.Status != http.StatusBadRequest || refusal.Error != "invalid_grant" ||
		after.AccessToken != "" || after.RefreshToken != "" || !strings.Contains(refusal.Description, f.Subject.Session) ||
		strings.HasPrefix(refusal.Description, oauthwire.PodSessionNotRegistered+":") {
		t.Fatalf("released pod's own exchange = %d %s, want permanent invalid_grant naming the released session", after.Status, after.Body)
	}
	if afterCounts := delegationTokenCounts(t, f.Broker); afterCounts != beforeCounts {
		t.Errorf("released pod exchange changed token rows from %v to %v", beforeCounts, afterCounts)
	}
	if got := decode[map[string]any](t, f.Broker.RawIntrospect(t, before.AccessToken)); got["active"] != true {
		t.Errorf("release revoked an already-issued pod token: %v", got)
	}
}

func releaseDelegationSubject(t *testing.T, f *ciphertest.DelegationRig) {
	t.Helper()
	status, body := f.Broker.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions/release",
		map[string]string{"Authorization": "Bearer " + f.Broker.MintAccountToken(t, f.Subject.Registrar, time.Hour)},
		map[string]any{"sessions": []string{f.Subject.Session}})
	got := decode[map[string]any](t, body)
	if status != http.StatusOK || got["sessions"] != float64(1) || got["released"] != float64(1) {
		t.Fatalf("release = %d %s, want one session and one released registration", status, body)
	}
}

func TestDaemonDelegationTradeSubjectService(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"ACME": {Visibility: "public", Owner: ciphertest.DelegationDaemonPerson},
	}, nil)
	clock := &gateClock{}
	f := ciphertest.NewDelegationRig(t, ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, clock.now))
	subject := f.RegisterSubject(t, "acme-service-agent", ciphertest.DelegationServiceAccount)
	dispatch.SetDown(true)
	clock.pastCache()
	ordinary := ciphertest.TokenForm(t, f.Broker.URL, subject.Key,
		ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
	if ordinary.Status != http.StatusOK || ordinary.AccessToken == "" {
		t.Fatalf("personless job's ordinary exchange = %d %s, want 200", ordinary.Status, ordinary.Body)
	}
	control := decode[map[string]any](t, f.Broker.RawIntrospect(t, ordinary.AccessToken))
	if control["service"] != ciphertest.DelegationServiceAccount || control["person"] != nil {
		t.Fatalf("ordinary personless subject identity = %v, want its service account and no person", control)
	}
	response := f.Trade(t, subject.Session)
	requireDaemonDelegationToken(t, response)
	assertDaemonDelegationIdentity(t, f, subject, response, time.Now())
}

func TestDaemonDelegationTradeShorterConfiguredLifetime(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t, ciphertest.WithAccessLifetime(2*time.Minute))
	requireDaemonDelegationToken(t, f.Response)
	if f.Response.ExpiresIn > 120 {
		t.Errorf("delegation lives %d seconds with a 120-second access lifetime", f.Response.ExpiresIn)
	}
}

//nolint:paralleltest // logtest.SetDefault captures the delegated-token-as-actor refusal.
func TestDaemonDelegationTradeCannotEscalate(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := ciphertest.NewDelegationRig(t)
	requireDaemonDelegationToken(t, f.Response)
	for _, row := range []struct {
		name string
		form url.Values
	}{
		{"refresh", url.Values{"grant_type": {"refresh_token"}, "client_id": {oauthwire.ExchangeClientID}, "refresh_token": {f.Response.AccessToken}}},
		{"ordinary_access_token_subject", url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
			"subject_token": {f.Response.AccessToken}, "subject_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
			"session": {f.Subject.Session},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := delegationTokenCounts(t, f.Broker)
			response := ciphertest.TokenForm(t, f.Broker.URL, f.Daemon.Key, row.form)
			got := decode[daemonDelegationRefusal](t, response.Body)
			if response.Status < 400 || response.Status >= 500 || got.Error == "" || response.AccessToken != "" || response.RefreshToken != "" {
				t.Errorf("delegated token %s = %d %s, want refusal without credentials", row.name, response.Status, response.Body)
			}
			if after := delegationTokenCounts(t, f.Broker); after != before {
				t.Errorf("refused %s changed token rows from %v to %v", row.name, before, after)
			}
		})
	}
	t.Run("redelegation", func(t *testing.T) {
		subject := f.RegisterSubject(t, "acme-no-delegation-chain", ciphertest.DelegationAccount)
		requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, f.Daemon.Key,
			ciphertest.DelegationForm(subject.Session, f.Response.AccessToken), "invalid_grant", "DELEGATION_ACTOR_NOT_A_DAEMON", f.Subject.Session, "daemon")
	})
}

//nolint:paralleltest // logtest.SetDefault captures the edge gate's refusal from the process-wide logger.
func TestDaemonDelegationEdgeRefusal(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := ciphertest.NewDelegationRig(t, ciphertest.WithEdge())
	seen := len(capture.Records())
	assertDelegationEdgeRefusal(t, f.Broker, ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken))
	matched := false
	for _, record := range capture.Records()[seen:] {
		fields := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
		if fields["code"] == "EDGE_GRANT_REFUSED" && fields["actor"] == "unverified" && fields["subject"] == f.Subject.Session {
			matched = true
		}
		for _, value := range fields {
			if text, ok := value.(string); ok && strings.Contains(text, f.Daemon.AccessToken) {
				t.Error("edge refusal log exposed the actor token")
			}
		}
	}
	if !matched {
		t.Error("edge refusal log lacks code EDGE_GRANT_REFUSED, actor unverified and the requested subject session")
	}
}

// TestDaemonDelegationEdgeRefusesQuietlyWhatIsNoDelegation: the edge's gate refusals stay as
// quiet as before but for a delegation the gate can identify. A token request refused before
// its form parses, for its caller's address, its body's type or a form that does not parse,
// writes no delegation refusal line, even when its body carries delegation fields; a parsed form
// of a grant the edge does not trade writes none when it carries no delegation field; and a
// parsed form of any grant that carries one writes the line, naming EDGE_GRANT_REFUSED, no actor,
// and the subject only where the form names a registered session. No line holds the request's
// token bytes.
//
//nolint:paralleltest // logtest.SetDefault captures every line the edge writes to the process-wide logger.
func TestDaemonDelegationEdgeRefusesQuietlyWhatIsNoDelegation(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	r := ciphertest.NewRig(t, ciphertest.WithEdge())
	const formType = "application/x-www-form-urlencoded"
	client := forwardedFor("", "203.0.113.91")
	delegation := ciphertest.DelegationForm("acme-edge-agent", "not-logged-actor-token").Encode()
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {oauthwire.ClientID}, "refresh_token": {"not-logged-refresh-token"}}
	refreshWithActorType := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {oauthwire.ClientID}, "refresh_token": {"not-logged-refresh-token"},
		"actor_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
	}
	podTrade := ciphertest.PodExchangeForm("not-logged-subject-token", "acme-edge-agent")
	for _, row := range []struct {
		name, body, contentType, forwarded, code string
		// subject is the delegation refusal line's subject, "" for a refusal that writes none.
		subject string
	}{
		{"delegation_without_a_client_address", delegation, formType, "", "REQUEST_INVALID", ""},
		{"delegation_of_another_body_type", delegation, "text/plain", client, "REQUEST_INVALID", ""},
		{"delegation_form_that_does_not_parse", delegation + "&broken=%ZZ", formType, client, "REQUEST_INVALID", ""},
		{"refresh_form_that_does_not_parse", refresh.Encode() + "&broken=%ZZ", formType, client, "REQUEST_INVALID", ""},
		{"grant_the_edge_does_not_trade", url.Values{"grant_type": {"client_credentials"}, "client_id": {oauthwire.ClientID}}.Encode(), formType, client, "EDGE_GRANT_REFUSED", ""},
		{"pod_trade", podTrade.Encode(), formType, client, "EDGE_GRANT_REFUSED", ""},
		{"refresh_with_an_actor_token_type", refreshWithActorType.Encode(), formType, client, "EDGE_GRANT_REFUSED", "unavailable"},
		{"registered_session_delegation", delegation, formType, client, "EDGE_GRANT_REFUSED", "acme-edge-agent"},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen := len(capture.Records())
			headers := map[string]string{"Content-Type": row.contentType}
			if row.forwarded != "" {
				headers["X-Forwarded-For"] = row.forwarded
			}
			got := send(t, http.DefaultClient, request(t, http.MethodPost, r.EdgeURL+"/v1/oauth/token", strings.NewReader(row.body), headers))
			if refusal := decode[daemonDelegationRefusal](t, got.body); got.status != http.StatusBadRequest || refusal.Code != row.code {
				t.Fatalf("edge token request = %d %s, want 400 %s", got.status, got.body, row.code)
			}
			lines := delegationRefusalLines(capture, seen)
			switch {
			case row.subject == "" && len(lines) != 0:
				t.Errorf("a refusal that identifies no delegation wrote the delegation's refusal line %v", lines)
			case row.subject != "" && (len(lines) != 1 || lines[0]["code"] != "EDGE_GRANT_REFUSED" || lines[0]["actor"] != "unverified" || lines[0]["subject"] != row.subject):
				t.Errorf("a refused delegation wrote %v, want one line naming EDGE_GRANT_REFUSED, actor unverified and subject %s", lines, row.subject)
			}
			for _, record := range capture.Records()[seen:] {
				record.Attrs(func(attr slog.Attr) bool {
					if text, ok := attr.Value.Any().(string); ok && strings.Contains(text, "not-logged-") {
						t.Errorf("a line of the refused edge request exposed token bytes: %s=%s", attr.Key, text)
					}
					return true
				})
			}
		})
	}
}

// Kept apart from TestDaemonDelegationEdgeRefusesDelegationFieldsOnEveryGrant: this refusal
// predates delegation and must also hold on a broker without it.
func TestDaemonDelegationEdgeRefusesActorTokenGrant(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts(), ciphertest.WithEdge())
	daemon := r.DelegationDaemon(t, ciphertest.DelegationDaemonAccount)
	assertDelegationEdgeRefusal(t, r, ciphertest.DelegationForm("acme-agent", daemon.AccessToken))
}

func TestDaemonDelegationEdgeRefusesDelegationFieldsOnEveryGrant(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts(), ciphertest.WithEdge())
	daemon := r.DelegationDaemon(t, ciphertest.DelegationDaemonAccount)
	t.Run("refresh_token", func(t *testing.T) {
		form := ciphertest.DelegationForm("acme-agent", daemon.AccessToken)
		form.Set("grant_type", "refresh_token")
		assertDelegationEdgeRefusal(t, r, form)
	})
	for _, row := range []struct{ field, value string }{
		{"actor_token", daemon.AccessToken},
		{"actor_token_type", "urn:ietf:params:oauth:token-type:access_token"},
		{"subject_token_type", "urn:envoy:params:oauth:token-type:registered-session"},
	} {
		t.Run("refresh_"+row.field, func(t *testing.T) {
			form := url.Values{"grant_type": {"refresh_token"}, "client_id": {oauthwire.ExchangeClientID}}
			form.Set(row.field, row.value)
			assertDelegationEdgeRefusal(t, r, form)
		})
	}
}

func assertDelegationEdgeRefusal(t *testing.T, r *ciphertest.Rig, form url.Values) {
	t.Helper()
	before := delegationTokenCounts(t, r)
	status, body := postEdge(t, r.EdgeURL, "/v1/oauth/token", form,
		map[string]string{"X-Forwarded-For": forwardedFor("", "203.0.113.90")})
	if status != http.StatusBadRequest || body["error"] != "unsupported_grant_type" || body["code"] != "EDGE_GRANT_REFUSED" ||
		body["access_token"] != nil || body["refresh_token"] != nil {
		t.Errorf("registered-session delegation through edge = %d %v, want unchanged EDGE_GRANT_REFUSED and no tokens", status, body)
	}
	if after := delegationTokenCounts(t, r); after != before {
		t.Errorf("edge refusal changed token rows from %v to %v", before, after)
	}
}
