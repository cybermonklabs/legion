package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

type daemonDelegationRefusal struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
	Code        string `json:"code"`
}

func delegationTokenCounts(t *testing.T, r *ciphertest.Rig) [2]int {
	t.Helper()
	var counts [2]int
	if err := r.Store.Pool.QueryRow(testwait.Context(t),
		`select (select count(*) from oauth_access_tokens), (select count(*) from oauth_refresh_tokens)`).Scan(&counts[0], &counts[1]); err != nil {
		t.Fatal(err)
	}
	return counts
}

func requireDelegationRefusal(t *testing.T, r *ciphertest.Rig, capture *logtest.Recorder, baseURL string, key *ecdsa.PrivateKey, form url.Values, oauthError, code, actor string, causes ...string) daemonDelegationRefusal {
	t.Helper()
	before, seen := delegationTokenCounts(t, r), len(capture.Records())
	response := ciphertest.TokenForm(t, baseURL, key, form)
	got := decode[daemonDelegationRefusal](t, response.Body)
	if response.Status != http.StatusBadRequest || got.Error != oauthError || (code != "" && got.Code != code) {
		t.Errorf("delegation refusal = %d %s, want 400 %s %s", response.Status, response.Body, oauthError, code)
	}
	if code == "" && strings.HasPrefix(got.Code, "DELEGATION_") {
		t.Errorf("proof/library failure was replaced with delegation authorization code %q", got.Code)
	}
	for _, cause := range causes {
		if !strings.Contains(strings.ToLower(got.Description), strings.ToLower(cause)) {
			t.Errorf("refusal description %q does not identify %q", got.Description, cause)
		}
	}
	body := decode[map[string]any](t, response.Body)
	for _, name := range []string{"access_token", "refresh_token"} {
		if _, present := body[name]; present {
			t.Errorf("refused delegation returned %s", name)
		}
	}
	if after := delegationTokenCounts(t, r); after != before {
		t.Errorf("refused delegation changed token counts from %v to %v", before, after)
	}
	loggedCode := code
	if loggedCode == "" {
		loggedCode = oauthError
	}
	matched := false
	for _, record := range capture.Records()[seen:] {
		fields := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
		if fields["code"] == loggedCode && fields["actor"] == actor && fields["subject"] == form.Get("subject_token") {
			matched = true
		}
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if token := form.Get("actor_token"); token != "" && strings.Contains(string(encoded), token) {
			t.Error("refusal log exposed the actor token")
		}
		for _, forbidden := range []string{"actor_token", "subject_token", "proof", "DPoP", "private_key"} {
			if _, present := fields[forbidden]; present {
				t.Errorf("refusal log includes credential field %s", forbidden)
			}
		}
	}
	if !matched {
		t.Errorf("no refusal log names code=%s actor=%s subject=%s", loggedCode, actor, form.Get("subject_token"))
	}
	return got
}

func delegationEvidence(t *testing.T, r *ciphertest.Rig, session string) string {
	t.Helper()
	var evidence string
	if err := r.Store.Pool.QueryRow(testwait.Context(t),
		`select registrar || ' ' || coalesce(verified_account, '<missing>') from pod_session_registrars where session_name = $1`, session).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	return evidence
}

func delegationExec(t *testing.T, r *ciphertest.Rig, query string, args ...any) {
	t.Helper()
	if _, err := r.Store.Pool.Exec(testwait.Context(t), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestDaemonDelegationRefusals(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the provider's and token route's refusal logs.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := ciphertest.NewDelegationRig(t)
	refuse := func(t *testing.T, form url.Values, key *ecdsa.PrivateKey, code, actor string, causes ...string) {
		t.Helper()
		requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, key, form, "invalid_grant", code, actor, causes...)
	}

	t.Run("own_registration", func(t *testing.T) {
		requireDaemonDelegationToken(t, f.Response)
	})
	t.Run("unheld_name", func(t *testing.T) {
		subject := f.RegisterSubject(t, "acme-unheld-agent", ciphertest.DelegationAccount)
		requireDaemonDelegationToken(t, f.Trade(t, subject.Session))
	})
	t.Run("same_account_held_name", func(t *testing.T) {
		subject := f.RegisterSubject(t, "acme-already-owned-agent", ciphertest.DelegationAccount)
		pod := ciphertest.TokenForm(t, f.Broker.URL, subject.Key,
			ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
		if pod.Status != http.StatusOK || pod.AccessToken == "" {
			t.Fatalf("ordinary subject claim = %d %s, want 200", pod.Status, pod.Body)
		}
		requireDaemonDelegationToken(t, f.Trade(t, subject.Session))
	})
	t.Run("pod_actor", func(t *testing.T) {
		pod := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key,
			ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, f.Subject.Account, f.Subject.PodUID), f.Subject.Session))
		if pod.Status != http.StatusOK || pod.AccessToken == "" {
			t.Fatalf("ordinary pod actor control = %d %s, want 200", pod.Status, pod.Body)
		}
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, pod.AccessToken), f.Subject.Key,
			"DELEGATION_ACTOR_NOT_A_DAEMON", f.Subject.Session, "daemon")
	})
	t.Run("person_actor", func(t *testing.T) {
		machine := newDeviceMachine(t, f.Broker)
		authorization := machine.login(t)
		f.Broker.DecideMachineLogin(t, authorization.UserCode, true)
		token := machine.poll(t, authorization)
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, token.AccessToken), machine.key,
			"DELEGATION_ACTOR_NOT_A_DAEMON", "unverified", "daemon")
	})
	t.Run("missing_actor", func(t *testing.T) {
		form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
		form.Del("actor_token")
		form.Del("actor_token_type")
		refuse(t, form, f.Daemon.Key, "DELEGATION_ACTOR_NOT_A_DAEMON", "unverified", "daemon")
	})
	t.Run("invalid_actor", func(t *testing.T) {
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, "not-an-issued-broker-token"), f.Daemon.Key,
			"DELEGATION_ACTOR_NOT_A_DAEMON", "unverified", "daemon")
	})
	t.Run("inactive_actor", func(t *testing.T) {
		delegationExec(t, f.Broker, `update oauth_access_tokens set active = false`)
		t.Cleanup(func() { delegationExec(t, f.Broker, `update oauth_access_tokens set active = true`) })
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_ACTOR_NOT_A_DAEMON", "unverified", "daemon")
	})
	t.Run("read_only_daemon_actor", func(t *testing.T) {
		key := newSigningKey(t)
		form := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, ciphertest.DelegationDaemonAccount, "acme-read-daemon"), "")
		form.Set("scope", "read")
		read := ciphertest.TokenForm(t, f.Broker.URL, key, form)
		if read.Status != http.StatusOK || read.AccessToken == "" {
			t.Fatalf("read-only daemon control = %d %s, want 200", read.Status, read.Body)
		}
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, read.AccessToken), key,
			"DELEGATION_ACTOR_NOT_A_DAEMON", ciphertest.DelegationDaemonSession, "daemon")
	})
	t.Run("another_daemons_subject", func(t *testing.T) {
		subject := f.Subject
		subject.Session, subject.PodUID, subject.Registrar = "acme-foreign-registered", "acme-foreign-pod", ciphertest.DelegationOtherDaemonAccount
		status, body := f.Broker.RegisterDelegationSubject(t, subject)
		if status != http.StatusOK {
			t.Fatalf("foreign registrar's own registration = %d %s, want 200", status, body)
		}
		refuse(t, ciphertest.DelegationForm(subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_NOT_REGISTERED", ciphertest.DelegationDaemonSession, "register")
	})
	t.Run("unregistered_subject", func(t *testing.T) {
		refuse(t, ciphertest.DelegationForm("acme-never-registered", f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_NOT_REGISTERED", ciphertest.DelegationDaemonSession, "register")
	})
	t.Run("other_project_under_same_registrar", func(t *testing.T) {
		subject := f.RegisterSubject(t, "other-under-acme-registrar", ciphertest.DelegationOtherAccount)
		refuse(t, ciphertest.DelegationForm(subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_PROJECT_MISMATCH", ciphertest.DelegationDaemonSession, "project")
	})
	for _, row := range []struct {
		name, replace, code, cause string
	}{
		{"current_entry_removed", "", "DELEGATION_SUBJECT_ACCOUNT_UNLISTED", "account"},
		{"current_project_changed", ciphertest.DelegationAccount + "=OTHER=" + ciphertest.DelegationPerson, "DELEGATION_SUBJECT_PROJECT_MISMATCH", "project"},
	} {
		t.Run(row.name, func(t *testing.T) {
			accounts := strings.Replace(ciphertest.DelegationAccounts,
				ciphertest.DelegationAccount+"=ACME="+ciphertest.DelegationPerson, row.replace, 1)
			baseURL := f.Broker.DelegationReplica(t, accounts)
			requireDelegationRefusal(t, f.Broker, capture, baseURL, f.Daemon.Key,
				ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), "invalid_grant", row.code,
				ciphertest.DelegationDaemonSession, row.cause)
		})
	}
	t.Run("current_subject_owner", func(t *testing.T) {
		accounts := strings.Replace(ciphertest.DelegationAccounts,
			ciphertest.DelegationAccount+"=ACME="+ciphertest.DelegationPerson,
			ciphertest.DelegationAccount+"=ACME=current-owner@example.com", 1)
		baseURL := f.Broker.DelegationReplica(t, accounts)
		response := ciphertest.TokenForm(t, baseURL, f.Daemon.Key, ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken))
		requireDaemonDelegationToken(t, response)
		subject := f.Subject
		subject.Person = "current-owner@example.com"
		assertDaemonDelegationIdentity(t, f, subject, response, time.Now())
	})
	t.Run("actor_current_entry_no_longer_daemon", func(t *testing.T) {
		accounts := strings.Replace(ciphertest.DelegationAccounts, "="+ciphertest.DelegationDaemonSession, "=acme-not-a-daemon", 1)
		baseURL := f.Broker.DelegationReplica(t, accounts)
		requireDelegationRefusal(t, f.Broker, capture, baseURL, f.Daemon.Key,
			ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), "invalid_grant", "DELEGATION_ACTOR_NOT_A_DAEMON",
			"unverified", "daemon")
	})
	t.Run("held_name", func(t *testing.T) {
		subject := f.RegisterSubject(t, "acme-name-held-by-other", ciphertest.DelegationOtherAccount)
		other := ciphertest.TokenForm(t, f.Broker.URL, subject.Key,
			ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
		if other.Status != http.StatusOK || other.AccessToken == "" {
			t.Fatalf("other principal's name claim = %d %s, want 200", other.Status, other.Body)
		}
		f.RegisterSubject(t, subject.Session, ciphertest.DelegationAccount)
		refuse(t, ciphertest.DelegationForm(subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_NAME_HELD", ciphertest.DelegationDaemonSession, "name")
	})
	t.Run("reserved_name", func(t *testing.T) {
		subject := f.RegisterSubject(t, ciphertest.DelegationReservedSession, ciphertest.DelegationAccount)
		refuse(t, ciphertest.DelegationForm(subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_NAME_HELD", ciphertest.DelegationDaemonSession, "name")
	})
	t.Run("legacy_missing_evidence_and_verified_cure", func(t *testing.T) {
		requireDaemonDelegationToken(t, f.Response)
		delegationExec(t, f.Broker, `update pod_session_registrars set verified_account = null where session_name = $1`, f.Subject.Session)
		refuse(t, ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), f.Daemon.Key,
			"DELEGATION_SUBJECT_EVIDENCE_MISSING", ciphertest.DelegationDaemonSession, "register", "verified", "pod")
		status, body := f.Broker.RegisterDelegationSubject(t, f.Subject)
		if status != http.StatusOK {
			t.Fatalf("verified re-registration cure = %d %s, want 200", status, body)
		}
		requireDaemonDelegationToken(t, f.Trade(t, f.Subject.Session))
	})
	t.Run("only_applied_registration_changes_evidence", func(t *testing.T) {
		requireDaemonDelegationToken(t, f.Response)
		before := delegationEvidence(t, f.Broker, f.Subject.Session)
		ignored := f.Subject
		ignored.Account, ignored.Key = ciphertest.DelegationOtherAccount, newSigningKey(t)
		ignored.Generation--
		foreign := f.Subject
		foreign.Account, foreign.Registrar = ciphertest.DelegationOtherAccount, ciphertest.DelegationOtherDaemonAccount
		for _, row := range []struct {
			name    string
			subject ciphertest.DelegationSubject
			status  int
			code    string
		}{
			{"ignored_lower_generation", ignored, http.StatusOK, ""},
			{"refused_foreign_registrar", foreign, http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR"},
		} {
			t.Run(row.name, func(t *testing.T) {
				status, body := f.Broker.RegisterDelegationSubject(t, row.subject)
				if status != row.status {
					t.Fatalf("registration = %d %s, want %d", status, body, row.status)
				}
				if row.code != "" && decode[wireError](t, body).Code != row.code {
					t.Errorf("registration refusal = %s, want %s", body, row.code)
				}
				if row.status == http.StatusOK {
					stored := decode[wirePodSession](t, body)
					if stored.Generation == nil || *stored.Generation != f.Subject.Generation || stored.Thumbprint != thumbprintOf(t, f.Subject.Key) {
						t.Errorf("ignored write answered changed generation/key: %s", body)
					}
				}
				if after := delegationEvidence(t, f.Broker, f.Subject.Session); after != before {
					t.Errorf("unapplied registration changed evidence from %q to %q", before, after)
				}
				requireDaemonDelegationToken(t, f.Trade(t, f.Subject.Session))
			})
		}
		status, body := f.Broker.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
			map[string]string{"Authorization": "Bearer " + f.Broker.MintAccountToken(t, ciphertest.DelegationDaemonAccount, time.Hour)},
			map[string]any{"session": f.Subject.Session, "pod_token": "not-a-verified-pod-token"})
		if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "POD_TOKEN_INVALID" {
			t.Errorf("invalid-token registration = %d %s, want 401 POD_TOKEN_INVALID", status, body)
		}
		if after := delegationEvidence(t, f.Broker, f.Subject.Session); after != before {
			t.Errorf("invalid registration changed evidence from %q to %q", before, after)
		}
		requireDaemonDelegationToken(t, f.Trade(t, f.Subject.Session))
	})
	t.Run("wrong_proof_key", func(t *testing.T) {
		requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, newSigningKey(t),
			ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), "invalid_dpop_proof", "", "unverified", "proof")
	})
	t.Run("missing_proof", func(t *testing.T) {
		requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, nil,
			ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken), "invalid_dpop_proof", "", "unverified", "proof")
	})
	for _, row := range []struct{ name, field, value string }{
		{"scope_read", "scope", "read"}, {"scope_person", "scope", "person"}, {"scope_approve", "scope", "approve"},
		{"projects", "projects", "ACME"}, {"historical_cut", "as_of", "2026-01-01T00:00:00Z"},
		{"approve", "approve", "true"}, {"launcher", "launcher_credential", "true"},
		{"placeholder_output", "requested_token_type", "urn:envoy:params:oauth:token-type:proxy-placeholder"},
		{"refresh_output", "requested_token_type", "urn:ietf:params:oauth:token-type:refresh_token"},
		{"conflicting_session", "session", "another-session"},
		{"wrong_actor_type", "actor_token_type", "urn:envoy:params:oauth:token-type:machine"},
		{"wrong_client", "client_id", oauthwire.ClientID},
		{"empty_subject", "subject_token", ""},
		{"invalid_subject", "subject_token", "not a session"},
	} {
		t.Run("profile/"+row.name, func(t *testing.T) {
			form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
			form.Set(row.field, row.value)
			requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, f.Daemon.Key, form,
				"invalid_request", "DELEGATION_REQUEST_INVALID", ciphertest.DelegationDaemonSession, row.field)
		})
	}
	t.Run("profile/duplicate_subject", func(t *testing.T) {
		form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
		form.Add("subject_token", "another-session")
		requireDelegationRefusal(t, f.Broker, capture, f.Broker.URL, f.Daemon.Key, form,
			"invalid_request", "DELEGATION_REQUEST_INVALID", ciphertest.DelegationDaemonSession, "subject_token")
	})
	t.Run("omitted_optional_fields", func(t *testing.T) {
		form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
		form.Del("requested_token_type")
		requireDaemonDelegationToken(t, ciphertest.TokenForm(t, f.Broker.URL, f.Daemon.Key, form))
	})
	t.Run("matching_session", func(t *testing.T) {
		form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
		form.Set("session", f.Subject.Session)
		requireDaemonDelegationToken(t, ciphertest.TokenForm(t, f.Broker.URL, f.Daemon.Key, form))
	})
	t.Run("actor_beside_other_subject_type", func(t *testing.T) {
		before := delegationTokenCounts(t, f.Broker)
		form := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, f.Subject.Account, f.Subject.PodUID), f.Subject.Session)
		form.Set("actor_token", f.Daemon.AccessToken)
		form.Set("actor_token_type", "urn:ietf:params:oauth:token-type:access_token")
		response := ciphertest.TokenForm(t, f.Broker.URL, f.Daemon.Key, form)
		got := decode[daemonDelegationRefusal](t, response.Body)
		if response.Status != http.StatusBadRequest || got.Error == "" || response.AccessToken != "" || response.RefreshToken != "" {
			t.Errorf("pod subject with access-token actor = %d %s, want refusal without tokens", response.Status, response.Body)
		}
		if after := delegationTokenCounts(t, f.Broker); after != before {
			t.Errorf("unsupported actor/subject pair changed token rows from %v to %v", before, after)
		}
	})
}

func TestDaemonDelegationPrehandlerRefusals(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the pre-provider refusal from the process-wide logger.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	adjust := withOAuth(t, func(context.Context, url.Values, string) error { return nil })
	ts := newTestServerWith(t, func(d *api.Deps) {
		adjust(d)
		d.TokenLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1}
	})
	form := ciphertest.DelegationForm("acme-early-agent", "not-logged-actor-token")
	for _, row := range []struct {
		name, body, code, subject string
		status                    int
	}{
		{"malformed_form", form.Encode() + "&broken=%ZZ", "REQUEST_INVALID", "acme-early-agent", http.StatusBadRequest},
		{"rate_before_form", form.Encode(), "RATE_LIMITED", "unavailable", http.StatusTooManyRequests},
		{"ordinary_subject_is_not_logged", url.Values{
			"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
			"subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
			"subject_token":      {"not-logged-subject-token"},
		}.Encode(), "RATE_LIMITED", "unavailable", http.StatusTooManyRequests},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen := len(capture.Records())
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, ts.URL+"/v1/oauth/token", strings.NewReader(row.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("DPoP", "not-logged-proof")
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var body daemonDelegationRefusal
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != row.status || body.Error != "invalid_request" || body.Code != row.code {
				t.Fatalf("prehandler refusal = %d %+v, want %d %s", response.StatusCode, body, row.status, row.code)
			}
			if row.status == http.StatusTooManyRequests && response.Header.Get("Retry-After") == "" {
				t.Error("rate-limited token request lost Retry-After")
			}
			matched := false
			for _, record := range capture.Records()[seen:] {
				fields := map[string]any{}
				record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
				if fields["code"] == row.code && fields["actor"] == "unverified" && fields["subject"] == row.subject {
					matched = true
				}
				for _, value := range fields {
					if text, ok := value.(string); ok && (strings.Contains(text, "not-logged-actor-token") ||
						strings.Contains(text, "not-logged-subject-token") || strings.Contains(text, "not-logged-proof")) {
						t.Error("prehandler refusal log exposed token or proof bytes")
					}
				}
			}
			if !matched {
				t.Errorf("prehandler refusal log lacks code=%s actor=unverified subject=%s", row.code, row.subject)
			}
		})
	}
}
