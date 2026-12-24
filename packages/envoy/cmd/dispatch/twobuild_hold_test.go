//go:build twobuild

package main

import (
	"maps"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twoBuildsErin = "erin@example.com"

func TestTwoBuildsHoldAcrossARoll(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the test starts both builds against Postgres", storetest.DatabaseURLEnv)
	}
	builds := newTwoBuildsOf(t, build)
	google := newProcessGoogle(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, previousBuildSignInEnv(google))
	current := builds.startCurrent(t, domainSignInOptions(google, dispatchOptions{Env: map[string]string{
		"DISPATCH_IDENTITY": "cookie", "DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	}}).Env)
	pool := builds.database.Pool

	t.Run("a sign-in through the previous build ends this tree's hold", func(t *testing.T) {
		token := processMintPersonalToken(t, current, processSignIn(t, current, google, rigAda, googleSubject(rigAda)))
		google.RefuseRefreshOf(rigAda)
		setConfirmationAge(t, pool, rigAda, 2*time.Hour)
		testwait.Eventually(t, "ada's personal token at the current build to answer 401 MEMBERSHIP_HELD once Google refused her refresh", func() bool {
			answer := processBearerGet(t, current, token, "/api/v1/whoami")
			return answer.status == http.StatusUnauthorized && answer.code == "MEMBERSHIP_HELD"
		})
		if row := readTwoBuildsPerson(t, pool, rigAda); !row.Held {
			t.Fatalf("ada's row after the %s held her: %+v, want a recorded hold, held_since after signed_in_at", builds.currentName(), row)
		}

		previousBuildSignIn(t, previous, google, rigAda)
		row := readTwoBuildsPerson(t, pool, rigAda)
		t.Logf("after the %s signed ada in, her row keeps held_since %v (a build that knows the column clears it)", builds.previousName(), row.HeldSince)
		if row.Held {
			t.Fatalf("ada's row after the %s signed her in: %+v, want held_since no later than signed_in_at", builds.previousName(), row)
		}
		if answer := processBearerGet(t, current, token, "/api/v1/whoami"); answer.status != http.StatusOK {
			t.Fatalf("ada's personal token at the %s after the %s signed her in: %s, want 200: her sign-in ends the hold", builds.currentName(), builds.previousName(), answer)
		}
		keepPassOff(t, pool, rigAda)
		setConfirmationAge(t, pool, rigAda, 2*time.Hour)
		if answer := processBearerGet(t, current, token, "/api/v1/whoami"); answer.status != http.StatusOK {
			t.Errorf("ada's personal token at the %s once the confirmation of that sign-in is two hours old: %s, want 200: Standing refreshes with Google, which confirms her, and her row records no hold", builds.currentName(), answer)
		}
		testwait.Eventually(t, "ada's row to record the confirmation of the current build's refresh, and no hold", func() bool {
			row := readTwoBuildsPerson(t, pool, rigAda)
			return row.Confirmed && !row.Held
		})
	})

	t.Run("the previous build's sign-out forgets the token and holds nobody", func(t *testing.T) {
		cookie := processSignIn(t, current, google, rigBob, googleSubject(rigBob))
		token := processMintPersonalToken(t, current, cookie)
		if answer := processCookieSend(t, previous, cookie, http.MethodPost, "/auth/logout", ""); answer.status != http.StatusOK {
			t.Fatalf("bob's sign-out at the %s: %s, want 200", builds.previousName(), answer)
		}
		if row := readTwoBuildsPerson(t, pool, rigBob); row.TokenStored || row.HeldSince != nil {
			t.Fatalf("bob's row after his sign-out at the %s: %+v, want his refresh token forgotten and no hold", builds.previousName(), row)
		}
		if answer := processBearerGet(t, current, token, "/api/v1/whoami"); answer.status != http.StatusOK {
			t.Errorf("bob's personal token at the %s after his sign-out at the %s: %s, want 200: a person with no stored refresh token and no recorded hold is not held", builds.currentName(), builds.previousName(), answer)
		}
	})

	t.Run("the previous build's hourly end of a pool sign-in records no hold", func(t *testing.T) {
		cookie := previousBuildSignIn(t, previous, google, twoBuildsErin)
		token := processMintPersonalToken(t, previous, cookie)
		google.RefuseRefreshOf(twoBuildsErin)
		keepPassOff(t, pool, twoBuildsErin)
		setConfirmationAge(t, pool, twoBuildsErin, 2*time.Hour)
		if body, status := whoami(t, previous, cookie); status != http.StatusUnauthorized {
			t.Fatalf("erin's cookie at the %s once Google refused her refresh: %d %s, want 401: the hourly check ends her sign-in", builds.previousName(), status, body)
		}
		if row := readTwoBuildsPerson(t, pool, twoBuildsErin); row.Subject != "" || row.TokenStored || row.HeldSince != nil {
			t.Fatalf("erin's row after the %s ended her sign-in: %+v, want no Google account, her refresh token forgotten and no hold", builds.previousName(), row)
		}
		if answer := processBearerGet(t, current, token, "/api/v1/whoami"); answer.status != http.StatusOK {
			t.Errorf("erin's personal token at the %s after the %s ended her sign-in: %s, want 200: that end records no hold", builds.currentName(), builds.previousName(), answer)
		}
	})
}

func previousBuildSignInEnv(issuer *oidctest.Issuer) map[string]string {
	return map[string]string{
		"DISPATCH_IDENTITY":                "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
		"DISPATCH_SIGNIN_ISSUER":           issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID":        cookieClientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":    cookieClientSecret,
		"DISPATCH_SIGNIN_GROUP":            cookieGroup,
		"DISPATCH_INSECURE_COOKIE":         "1",
		"DISPATCH_SERVER_URL":              processOrigin,
	}
}

func previousBuildSignIn(t *testing.T, p *dispatchProcess, issuer *oidctest.Issuer, email string) *http.Cookie {
	t.Helper()
	claims := poolPerson(email, googleSubject(email))
	maps.Copy(claims, map[string]any{"email": email, "email_verified": true, "hd": "example.com"})
	issuer.SignInAs(claims)
	return processCodeFlow(t, p, issuer, email)
}

type twoBuildsPerson struct {
	Subject     string
	TokenStored bool
	Held        bool
	HeldSince   *time.Time
	Confirmed   bool
}

func readTwoBuildsPerson(t *testing.T, pool *store.Pool, email string) twoBuildsPerson {
	t.Helper()
	var person twoBuildsPerson
	if err := pool.QueryRow(testwait.Context(t), `
		select coalesce(sub, ''), refresh_token is not null, coalesce(held_since > signed_in_at, false), held_since,
		       coalesce(now() - confirmed_at < interval '1 minute', false)
		from people where email = $1
	`, email).Scan(&person.Subject, &person.TokenStored, &person.Held, &person.HeldSince, &person.Confirmed); err != nil {
		t.Fatalf("read the people row of %s: %v", email, err)
	}
	return person
}

func keepPassOff(t *testing.T, pool *store.Pool, email string) {
	t.Helper()
	if _, err := pool.Exec(testwait.Context(t), `update people set confirm_tried_at = now() where email = $1`, email); err != nil {
		t.Fatalf("date %s's last membership pass attempt now: %v", email, err)
	}
}
