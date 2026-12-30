package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/testwait"
)

const departedWhoami = "/api/v1/whoami"

const departedHoldScale clock.DurationScale = 6

var releaseRealClock = flag.Bool("hold-release-real-clock", false, "use production cache durations in TestASignInReleasesAHold")

func TestTheRigKeepsTheBrokersThirtySecondPersonAnswerUnlessScaled(t *testing.T) {
	if projectaccess.CacheTTL != 30*time.Second {
		t.Fatalf("projectaccess.CacheTTL = %s, want the 30 s the change's cache windows state", projectaccess.CacheTTL)
	}
	if got := (&credentialsRig{}).brokerCacheTTL(); got != projectaccess.CacheTTL {
		t.Fatalf("an unscaled rig's broker keeps a person's answer for %s, want projectaccess.CacheTTL, %s", got, projectaccess.CacheTTL)
	}
	if got := (&credentialsRig{holdScale: departedHoldScale}).brokerCacheTTL(); got != 5*time.Second {
		t.Fatalf("a rig scaled by %d keeps a person's answer for %s, want 5s", departedHoldScale, got)
	}
}

func TestARefusedSignInHoldsTheDispatchTokens(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{})
	ada, bob := r.signIn(rigAda), r.signIn(rigBob)
	for _, p := range []*rigPerson{ada, bob} {
		r.mintPersonalToken(p)
		checkDepartedAnswer(t, p.email+"'s dsp_ token before refusal", r.personalTokenGet(p, departedWhoami), 200, "")
	}
	refuseDepartedSignIn(r, ada)
	r.dateConfirmationBack(bob.email, 2*time.Hour)
	before := r.google.Refreshes()
	checkDepartedAnswer(t, "ada's dsp_ token after Google refused her", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "bob's dsp_ token after Google confirmed him", r.personalTokenGet(bob, departedWhoami), 200, "")
	if got := r.google.Refreshes() - before; got != 2 {
		t.Fatalf("personal token requests reached Google %d times, want one refresh for each person", got)
	}
	checkDepartedAnswer(t, "ada's old browser cookie", r.cookieGet(ada, departedWhoami), 401, "NO_IDENTITY")
	checkDepartedAnswer(t, "bob's browser cookie", r.cookieGet(bob, departedWhoami), 200, "")
}

func TestARefusedSignInHoldsTheBrokerCredentials(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{})
	ada, bob := r.personWithEveryCredential(rigAda), r.personWithEveryCredential(rigBob)
	waitForDepartedCache(r)
	refuseDepartedSignIn(r, ada)
	r.dateConfirmationBack(bob.email, 2*time.Hour)
	refreshes := r.google.Refreshes()
	for _, p := range []*rigPerson{ada, bob} {
		token, answer := r.exchange(p)
		if p == ada {
			checkDepartedAnswer(t, "ada's broker token mint after Google refused her", answer, 400, "membership_held")
			if token != "" {
				t.Fatal("ada's refused exchange minted a token")
			}
		} else {
			checkDepartedAnswer(t, "bob's broker token mint after Google confirmed him", answer, 200, "")
			checkDepartedOwner(t, r.brokerTokenGet(bob, token, departedWhoami), bob.email)
		}
	}
	if got := r.google.Refreshes() - refreshes; got != 2 {
		t.Fatalf("broker requests reached Google %d times, want one refresh for each person", got)
	}

	checkDepartedAnswer(t, "ada's machine login refresh", r.refreshMachineLogin(ada), 200, "")
	checkDepartedAnswer(t, "ada's new enrollment", r.enrollNewSession(ada), 403, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's existing lease renewal", r.renewLease(ada), 200, "")
	checkDepartedAnswer(t, "ada's previously minted broker token at Dispatch", r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), 401, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's agent-tier secret request", r.askSecret(ada, r.agentSecretOf(ada.email)), 403, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's existing agent-tier grant", r.readGrant(ada, ada.agentGrant), 403, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's existing human-tier grant", r.readGrant(ada, ada.humanGrant), 403, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's human-tier secret request", r.askSecret(ada, "TEST_SECRET"), 403, "MEMBERSHIP_HELD")
	checkDepartedExistingBrokerCredentials(t, r, bob)
	checkDepartedNewSession(t, r, bob)
}

func TestARevocationIsAnsweredBeforeAHold(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{})
	ada := r.signIn(rigAda)
	r.mintPersonalToken(ada)
	r.mintMachineLogin(ada)
	r.mintBrokerToken(ada)

	expired := *ada
	expiredDSP, expiredID := departedMintedToken(t, r.cookieSend(ada, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"expired"}`))
	expired.dsp = expiredDSP
	if updated, err := r.people.pool.Exec(t.Context(), `update agent_tokens
		set expires_at = clock_timestamp() - interval '1 second' where id = $1`, expiredID); err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("expire ada's token %s: %v (%v)", expiredID, updated, err)
	}
	bob := r.signIn(rigBob)
	r.mintPersonalToken(bob)

	revoked := *ada
	minted := r.cookieSend(ada, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"revoked"}`)
	revokedDSP, revokedID := departedMintedToken(t, minted)
	revoked.dsp = revokedDSP
	checkDepartedAnswer(t, "revoke ada's second dsp_ token", r.cookieSend(ada, http.MethodDelete, "/api/v1/me/agent-tokens/"+revokedID, ""), 204, "")
	r.mintMachineLogin(&revoked)
	token, answer := r.tokenRequest(revoked.machineKey, departedExchangeForm(revoked.token.AccessToken, "ada-revoked"))
	checkDepartedAnswer(t, "mint ada's second broker token", answer, 200, "")
	status, body := r.broker.UI(t, http.MethodPost, "/v1/launcher-credentials/"+revoked.credential+"/revoke-by-approver", map[string]any{"approver": ada.email})
	checkDepartedAnswer(t, "revoke ada's second broker login", answerOf(status, body), 200, "")

	refuseDepartedSignIn(r, ada)
	checkDepartedAnswer(t, "ada's live dsp_ token", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's revoked dsp_ token", r.personalTokenGet(&revoked, departedWhoami), 401, "TOKEN_REVOKED")
	checkDepartedAnswer(t, "ada's expired dsp_ token while held", r.personalTokenGet(&expired, departedWhoami), 401, "TOKEN_EXPIRED")
	checkDepartedOwner(t, r.personalTokenGet(bob, departedWhoami), bob.email)
	checkDepartedAnswer(t, "ada's revoked broker token", r.brokerTokenGet(&revoked, token.AccessToken, departedWhoami), 401, "BROKER_TOKEN_NOT_ACTIVE")
	checkDepartedAnswer(t, "ada's live broker token under the wrong key", r.brokerTokenGet(&revoked, ada.brokerToken, departedWhoami), 401, "BROKER_TOKEN_KEY_MISMATCH")
	checkDepartedAnswer(t, "ada's live broker token under its own key", r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), 401, "MEMBERSHIP_HELD")
}

func TestAnHourlyEndOfAFullMemberRevokesNothing(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{})
	ada := r.signIn(rigAda)
	r.mintPersonalToken(ada)
	r.mintMachineLogin(ada)
	r.mintBrokerToken(ada)
	checkDepartedOwner(t, r.personalTokenGet(ada, departedWhoami), ada.email)

	refuseDepartedSignIn(r, ada)
	checkDepartedAnswer(t, "hourly browser check", r.cookieGet(ada, "/auth/whoami"), 401, "NO_IDENTITY")
	checkDepartedAnswer(t, "ada's dsp_ token after the hourly end", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")
	checkDepartedAnswer(t, "ada's broker token after the hourly end", r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), 401, "MEMBERSHIP_HELD")
	r.signInAs(ada, ada.subject)
	checkDepartedOwner(t, r.personalTokenGet(ada, departedWhoami), ada.email)
	checkDepartedOwner(t, r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), ada.email)
}

func refuseDepartedSignIn(r *credentialsRig, p *rigPerson) {
	r.t.Helper()
	r.google.RefuseRefreshOf(p.email)
	r.dateConfirmationBack(p.email, 2*time.Hour)
}

func TestASignInReleasesAHold(t *testing.T) {
	t.Parallel()
	scale := departedHoldScale
	if *releaseRealClock {
		scale = 0
		t.Logf("production release timing: broker person cache %s", projectaccess.CacheTTL)
	}
	t.Run("same credentials work within forty seconds", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, rigOptions{machineSignIn: true, holdTimingScale: scale})
		ada := r.personWithEveryCredential(rigAda)
		readOnly := *ada
		readOnly.dsp, _ = departedMintedToken(t, r.cookieSend(ada, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"read only","scopes":["read","person"]}`))
		checkDepartedOwner(t, r.personalTokenGet(&readOnly, departedWhoami), ada.email)
		checkDepartedAnswer(t, "ada's first machine sign-in trade", r.signInOnMachine(ada), 200, "")
		before := departedSnapshot(t, r)

		refuseDepartedSignIn(r, ada)
		checkDepartedAnswer(t, "ada's dsp_ token establishes the recorded hold", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")
		checkDepartedAnswer(t, "ada's read-only dsp_ token is held", r.personalTokenGet(&readOnly, departedWhoami), 401, "MEMBERSHIP_HELD")
		checkDepartedSnapshot(t, before, departedSnapshot(t, r), false)
		waitForDepartedCache(r)
		old, held := departedMachineTrade(r, ada)
		checkDepartedAnswer(t, "ada's machine sign-in trade while held", held, 400, "membership_held")
		if old.AccessToken != "" {
			t.Fatal("a held machine trade minted an access token")
		}

		start := time.Now()
		r.signInAs(ada, ada.subject)
		deadline := start.Add(r.releaseBound())
		departedAwait(t, deadline, "ada's machine sign-in trade after sign-in", func() credentialAnswer {
			token, answer := departedMachineTrade(r, ada)
			if answer.status == 200 && (token.CredentialID != ada.signInCredential || token.AccessToken == "") {
				t.Fatal("the released trade did not give a token of the original machine sign-in")
			}
			return answer
		})
		checkDepartedAnswer(t, "ada's new browser cookie", r.cookieGet(ada, departedWhoami), 200, "")
		checkDepartedAnswer(t, "ada's old browser cookie is not restored", r.cookieGet(&readOnly, departedWhoami), 401, "NO_IDENTITY")
		checkDepartedOwner(t, r.personalTokenGet(ada, departedWhoami), ada.email)
		checkDepartedOwner(t, r.personalTokenGet(&readOnly, departedWhoami), ada.email)
		newToken, answer := r.exchange(ada)
		checkDepartedAnswer(t, "ada's broker token mint after sign-in", answer, 200, "")
		checkDepartedOwner(t, r.brokerTokenGet(ada, newToken, departedWhoami), ada.email)
		checkDepartedExistingBrokerCredentials(t, r, ada)
		checkDepartedSnapshot(t, before, departedSnapshot(t, r), true)
		checkDepartedNewSession(t, r, ada)
		checkDepartedBound(r, start, "sign-in")
	})
	t.Run("refusal of the earlier refresh arrives after sign-in", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, rigOptions{})
		ada := r.signIn(rigAda)
		r.mintPersonalToken(ada)
		refuseDepartedSignIn(r, ada)
		refreshes := r.google.Refreshes()

		fake := clocktest.New(time.Now())
		r.google.DelayTokenOn(fake, time.Second)
		finished := make(chan credentialAnswer, 1)
		oldSession := *ada
		go func() { finished <- r.cookieGet(&oldSession, "/auth/whoami") }()
		fake.AwaitArmed(t, "the old refresh reached Google's token endpoint", 1)
		r.google.DelayTokenOn(fake, 0)
		r.signInAs(ada, ada.subject)
		fake.Advance(time.Second)
		select {
		case <-finished:
		case <-testwait.Context(t).Done():
			t.Fatal("the earlier refresh did not finish")
		}
		if r.google.Refreshes() != refreshes+1 {
			t.Fatal("the earlier refresh did not receive Google's refusal")
		}
		checkDepartedOwner(t, r.personalTokenGet(ada, departedWhoami), ada.email)
		checkDepartedAnswer(t, "ada's new browser cookie after the earlier refusal", r.cookieGet(ada, departedWhoami), 200, "")
	})
	t.Run("a confirmation releases a hold after a Google outage", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, rigOptions{holdTimingScale: scale})
		ada := r.signIn(rigAda)
		r.mintPersonalToken(ada)
		r.mintMachineLogin(ada)
		r.mintBrokerToken(ada)
		waitForDepartedCache(r)
		r.dateConfirmationBack(ada.email, 25*time.Hour)
		r.google.FailRefreshOf(ada.email, 503)
		_, held := r.exchange(ada)
		checkDepartedAnswer(t, "ada's broker token mint after 25 hours without confirmation", held, 400, "membership_held")
		checkDepartedAnswer(t, "ada's dsp_ token during the outage", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")
		checkDepartedAnswer(t, "ada's existing broker token during the outage", r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), 401, "MEMBERSHIP_HELD")

		r.google.FailRefreshOf(ada.email, 0)
		start := time.Now()
		refreshes := r.google.Refreshes()
		checkDepartedAnswer(t, "first confirmation after Google returns", r.cookieGet(ada, "/auth/whoami"), 200, "")
		if r.google.Refreshes() != refreshes+1 {
			t.Fatal("the cookie did not trigger the first successful refresh after the outage")
		}
		deadline := start.Add(r.releaseBound())
		departedAwait(t, deadline, "ada's broker token mint after Google confirms her", func() credentialAnswer {
			_, answer := r.exchange(ada)
			return answer
		})
		checkDepartedOwner(t, r.personalTokenGet(ada, departedWhoami), ada.email)
		checkDepartedOwner(t, r.brokerTokenGet(ada, ada.brokerToken, departedWhoami), ada.email)
		checkDepartedBound(r, start, "confirmation after the outage")
	})
	t.Run("an expired sign-in on a machine needs its next trade", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, rigOptions{machineSignIn: true, holdTimingScale: scale})
		ada := r.signIn(rigAda)
		r.mintPersonalToken(ada)
		checkDepartedAnswer(t, "ada's sign-in on a machine", r.signInOnMachine(ada), 200, "")
		ada.enrollment, ada.sessionKey = r.client.EnrollSession(t, ada.boxKey, ada.signInCredential, "ada-sign-in-session")
		checkDepartedAnswer(t, "renewal while the sign-in credential is live", r.renewLease(ada), 200, "")
		refuseDepartedSignIn(r, ada)
		checkDepartedAnswer(t, "ada's dsp_ token establishes the hold", r.personalTokenGet(ada, departedWhoami), 401, "MEMBERSHIP_HELD")

		if _, err := r.people.pool.Exec(t.Context(), `update people
			set signed_in_at = now() - interval '2 hours', held_since = now() - interval '61 minutes' where email = $1`, ada.email); err != nil {
			t.Fatalf("date the recorded hold to over an hour ago: %v", err)
		}
		tag, err := r.broker.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, ada.signInCredential)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("expire ada's original machine sign-in credential: %v, %d rows", err, tag.RowsAffected())
		}
		lapsed := r.renewLease(ada)
		checkDepartedAnswer(t, "renewal after the machine sign-in expired", lapsed, 401, "ENROLLMENT_NOT_LIVE")
		if !strings.Contains(lapsed.body, enroll.ErrSignInCredentialEnded.Error()) {
			t.Fatalf("renewal did not fail because the sign-in credential ended: %s", lapsed.body)
		}
		waitForDepartedCache(r)
		_, held := departedMachineTrade(r, ada)
		checkDepartedAnswer(t, "the expired sign-in cannot trade while held", held, 400, "membership_held")
		start := time.Now()
		r.signInAs(ada, ada.subject)
		deadline := start.Add(r.releaseBound())
		departedAwait(t, deadline, "ada's next trade of the expired machine sign-in", func() credentialAnswer {
			token, answer := departedMachineTrade(r, ada)
			if answer.status == 200 && (token.CredentialID != ada.signInCredential || token.AccessToken == "") {
				t.Fatal("the next trade did not renew the original machine sign-in")
			}
			return answer
		})
		checkDepartedAnswer(t, "renewal of the original enrollment after the next trade", r.renewLease(ada), 200, "")
		checkDepartedAnswer(t, "the original enrollment can ask for a secret again", r.askSecret(ada, r.agentSecretOf(ada.email)), 200, "granted")
		checkDepartedBound(r, start, "sign-in with an expired machine credential")
	})
}

func (r *credentialsRig) brokerCacheTTL() time.Duration {
	return r.holdScale.Duration(projectaccess.CacheTTL)
}

func (r *credentialsRig) releaseBound() time.Duration {
	return min(r.brokerCacheTTL()+10*time.Second, 40*time.Second)
}

func checkDepartedBound(r *credentialsRig, start time.Time, trigger string) {
	r.t.Helper()
	elapsed := time.Since(start)
	r.t.Logf("credentials served %s after %s began", elapsed, trigger)
	if bound := r.releaseBound(); elapsed > bound {
		r.t.Fatalf("credentials were not all served within %s of %s", bound, trigger)
	}
}

func waitForDepartedCache(r *credentialsRig) {
	r.t.Helper()
	timer := time.NewTimer(r.brokerCacheTTL() + time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("test ended before the broker's cached answer expired")
	}
}

func departedAwait(t *testing.T, deadline time.Time, what string, use func() credentialAnswer) {
	t.Helper()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		answer := use()
		if time.Now().After(deadline) {
			t.Fatalf("%s answered %s at its bound, want 200", what, answer)
		}
		if answer.status == 200 {
			return
		}
		checkDepartedAnswer(t, what+" while waiting for release", answer, 400, "membership_held")
		<-tick.C
	}
}

func departedExchangeForm(token, session string) url.Values {
	return url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {token}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		oauthwire.FormSession: {session},
	}
}

func departedMachineTrade(r *credentialsRig, p *rigPerson) (tokenAnswer, credentialAnswer) {
	r.t.Helper()
	now := time.Now()
	identity := func(subject, audience, email string) string {
		return r.google.Mint(r.t, r.googleKey, map[string]any{
			"iss": r.google.URL(), "sub": subject, "aud": audience, "email": email,
			"email_verified": true, "hd": "example.com", "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
		})
	}
	return r.tokenRequest(p.boxKey, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token":       {identity(p.subject, ciphertest.GooglePersonAudience, p.email)},
		"subject_token_type":  {oauthwire.SubjectTokenTypePerson},
		"actor_token":         {identity("machine-"+ciphertest.GoogleMachineAccount, ciphertest.GoogleMachineAudience, ciphertest.GoogleMachineAccount)},
		"actor_token_type":    {oauthwire.ActorTokenTypeMachine},
		oauthwire.FormSession: {strings.Split(p.email, "@")[0] + "-box"},
	})
}

type departedTableSnapshot struct {
	table string
	rows  []map[string]json.RawMessage
}

type departedSnapshotDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func departedSnapshot(t *testing.T, r *credentialsRig) []departedTableSnapshot {
	t.Helper()
	var snapshot []departedTableSnapshot
	for _, source := range []struct {
		db    departedSnapshotDB
		table string
	}{
		{r.broker.Store.Pool, "launcher_credentials"},
		{r.broker.Store.Pool, "enrollments"},
		{r.broker.Store.Pool, "grants"},
		{r.broker.Store.Pool, "person_signins"},
		{r.people.pool, "agent_tokens"},
		{r.people.pool, "agent_read_tokens"},
	} {
		var raw []byte
		query := fmt.Sprintf(`select jsonb_agg(to_jsonb(credential) order by id) from %s credential`, source.table)
		if err := source.db.QueryRow(t.Context(), query).Scan(&raw); err != nil {
			t.Fatalf("snapshot %s: %v", source.table, err)
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
			t.Fatalf("snapshot %s has no readable credential rows: %v", source.table, err)
		}
		snapshot = append(snapshot, departedTableSnapshot{source.table, rows})
	}
	return snapshot
}

func checkDepartedSnapshot(t *testing.T, before, after []departedTableSnapshot, afterUse bool) {
	t.Helper()
	for i, previous := range before {
		current := after[i]
		if len(previous.rows) != len(current.rows) {
			t.Fatalf("%s held %d rows before the hold and %d afterward", previous.table, len(previous.rows), len(current.rows))
		}
		for j, row := range previous.rows {
			for column, value := range row {
				if afterUse && (column == "last_used_at" ||
					previous.table == "launcher_credentials" && column == "expires_at" ||
					previous.table == "enrollments" && column == "lease_expires_at") {
					continue
				}
				if !slices.Equal(value, current.rows[j][column]) {
					t.Fatalf("%s.%s changed for row %s across the hold", previous.table, column, row["id"])
				}
			}
		}
	}
}

func checkDepartedAnswer(t *testing.T, what string, got credentialAnswer, status int, code string) {
	t.Helper()
	if got.status != status || got.code != code {
		t.Fatalf("%s answered %s, want %d %s", what, got, status, code)
	}
}

func checkDepartedOwner(t *testing.T, got credentialAnswer, owner string) {
	t.Helper()
	checkDepartedAnswer(t, owner+"'s token at Dispatch", got, 200, "")
	if !strings.Contains(got.body, `"owner":"`+owner+`"`) {
		t.Fatalf("Dispatch's whoami did not name %s as the token owner", owner)
	}
}

func departedMintedToken(t *testing.T, got credentialAnswer) (token, id string) {
	t.Helper()
	checkDepartedAnswer(t, "mint a dsp_ token", got, 201, "")
	var minted struct{ Token, ID string }
	if err := json.Unmarshal([]byte(got.body), &minted); err != nil || !strings.HasPrefix(minted.Token, "dsp_") || minted.ID == "" {
		t.Fatalf("mint did not return a dsp_ token and id: %v", err)
	}
	return minted.Token, minted.ID
}

func checkDepartedExistingBrokerCredentials(t *testing.T, r *credentialsRig, p *rigPerson) {
	t.Helper()
	checkDepartedAnswer(t, p.email+"'s machine login refresh", r.refreshMachineLogin(p), 200, "")
	checkDepartedAnswer(t, p.email+"'s existing lease renewal", r.renewLease(p), 200, "")
	checkDepartedOwner(t, r.brokerTokenGet(p, p.brokerToken, departedWhoami), p.email)
	agentName := r.agentSecretOf(p.email)
	checkDepartedGrantValue(t, r, p, "existing agent-tier grant", p.agentGrant, agentName, strings.ToLower(agentName)+"-v1")
	checkDepartedGrantValue(t, r, p, "existing human-tier grant", p.humanGrant, "TEST_SECRET", "test-secret-v1")
}

func checkDepartedNewSession(t *testing.T, r *credentialsRig, p *rigPerson) {
	t.Helper()

	fresh := *p
	fresh.enrollment, fresh.sessionKey = r.client.EnrollSession(t, p.machineKey, p.credential, p.email+"-new-session")
	agentName := r.agentSecretOf(p.email)
	agent := r.client.AskForAgentSecret(t, fresh.sessionKey, fresh.enrollment, "after the membership check", agentName)
	if agent.Status != 200 || agent.State != "granted" || agent.GrantID == nil {
		t.Fatalf("%s's new session did not receive its agent-tier grant: %d %s", p.email, agent.Status, agent.Body)
	}
	checkDepartedGrantValue(t, r, &fresh, "new agent-tier grant", *agent.GrantID, agentName, strings.ToLower(agentName)+"-v1")
	human := r.client.AskForAgentSecret(t, fresh.sessionKey, fresh.enrollment, "after the membership check", "TEST_SECRET")
	if human.Status != 200 || human.State != "pending" || human.Approver == nil || *human.Approver != rigAda {
		t.Fatalf("%s's new human-tier request did not wait for ada's approval: %d %s", p.email, human.Status, human.Body)
	}
}

func checkDepartedGrantValue(t *testing.T, r *credentialsRig, p *rigPerson, what, grant, name, value string) {
	t.Helper()
	status, body := r.client.Session(t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/grants/"+grant+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("%s's %s for %s answered HTTP %d, want 200", p.email, what, name, status)
	}
	var reply struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatalf("%s's %s for %s returned an unreadable values response", p.email, what, name)
	}
	if got, ok := reply.Values[name]; !ok || got != value {
		t.Fatalf("%s's %s did not return the fixture value for %s", p.email, what, name)
	}
}
