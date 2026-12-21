package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// bootDomainSigningKey is the DISPATCH_SIGNING_KEY of each process the sign-in domain test starts,
// and the key its people rows' refresh tokens are sealed under: the boot's retirement of plain-text
// refresh tokens runs before the check, and would take a token it cannot open as plain text.
const bootDomainSigningKey = "boot-domain-signing-key"

// signInDomainRefusal is the message of the line a Dispatch logs when it refuses to start over its
// DISPATCH_SIGNIN_DOMAIN.
const signInDomainRefusal = "dispatch: check DISPATCH_SIGNIN_DOMAIN against the people rows"

// bootDomainPerson is a people row the test writes before a process boots on its database.
type bootDomainPerson struct {
	email, hostedDomain string
	restricted          bool
}

// The compiled envoy-dispatch under DISPATCH_SIGNIN_DOMAIN does not start while full members' rows
// hold a refresh token and record a Workspace domain, and none records the setting byte for byte,
// as a refresh compares hd (oidc.WorkspaceLogin). It starts when no such row gives it a domain to
// compare, and after envoy-dispatch forget-hosted-domains clears the domains for a new one.
func TestBootRefusesASignInDomainNoFullMemberRecords(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each row starts a Dispatch process against Postgres", storetest.DatabaseURLEnv)
	}
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	boot := func(t *testing.T, database *store.Store, domain string) *dispatchProcess {
		t.Helper()
		return startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			SigningKey: bootDomainSigningKey,
			Env: map[string]string{
				"DISPATCH_SIGNIN_ISSUER":             issuer.URL(),
				"DISPATCH_SIGNIN_CLIENT_ID":          cookieClientID,
				"DISPATCH_SIGNIN_CLIENT_SECRET":      cookieClientSecret,
				"DISPATCH_SIGNIN_DOMAIN":             domain,
				"DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER": "1",
				"DISPATCH_INSECURE_COOKIE":           "1",
			},
			Without: []string{"DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED"},
		})
	}
	fullMembers := func(hostedDomain string) []bootDomainPerson {
		return []bootDomainPerson{{email: "ada@example.com", hostedDomain: hostedDomain}, {email: "bob@example.com", hostedDomain: hostedDomain}}
	}

	for _, row := range []struct {
		name, domain string
		people       []bootDomainPerson
		// refusal holds the words the refusal must carry; a row with none starts and serves.
		refusal []string
		// census is the people census a row that starts logs, when the row names one.
		census string
	}{
		{
			name: "a mistyped domain", domain: "exampel.com", people: fullMembers("example.com"),
			refusal: []string{"exampel.com", "example.com", "envoy-dispatch forget-hosted-domains"},
		},
		{
			name: "rows that record the domain in upper case", domain: "example.com", people: fullMembers("Example.com"),
			refusal: []string{"Example.com"},
		},
		{name: "an empty database", domain: "example.com"},
		{
			name: "the recorded domain", domain: "example.com", people: fullMembers("example.com"),
			census: "checkable=2 held=0 uncheckable=0",
		},
		{name: "full members' rows that record no domain", domain: "example.com", people: fullMembers("")},
		{
			name: "a restricted member's row alone", domain: "example.com",
			people: []bootDomainPerson{{email: "dana@outside.example", hostedDomain: "outside.example", restricted: true}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			writeBootDomainPeople(t, database, row.people)
			process := boot(t, database, row.domain)
			if row.refusal == nil {
				process.waitHealthy(t)
				if row.census != "" && !process.logged(`msg="dispatch: people census"`, row.census) {
					t.Errorf("Dispatch logged no people census with %s:\n%s", row.census, process.Output.String())
				}
				return
			}
			refusal := processBootRefusal(t, process, signInDomainRefusal)
			for _, words := range row.refusal {
				if !strings.Contains(refusal, words) {
					t.Errorf("the refusal does not say %q:\n%s", words, refusal)
				}
			}
		})
	}

	t.Run("a new domain after envoy-dispatch forget-hosted-domains", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		writeBootDomainPeople(t, database, fullMembers("example.com"))
		refusal := processBootRefusal(t, boot(t, database, "new.example"), signInDomainRefusal)
		if !strings.Contains(refusal, "new.example") {
			t.Fatalf("the boot before the domains are forgotten does not refuse new.example:\n%s", refusal)
		}
		forget := func(args ...string) (string, int) {
			home := t.TempDir()
			command := exec.Command(cmdtest.Build(t, "envoy-dispatch"), append([]string{"forget-hosted-domains"}, args...)...)
			command.Dir = home
			command.Env = []string{"HOME=" + home, "DATABASE_URL=" + database.Pool.Config().ConnString()}
			output, err := command.CombinedOutput()
			if command.ProcessState == nil {
				t.Fatalf("start envoy-dispatch forget-hosted-domains: %v", err)
			}
			return string(output), command.ProcessState.ExitCode()
		}
		// The command takes no domain: given one, it refuses, and the next run still finds both
		// rows' domains to clear.
		if output, code := forget("new.example"); code != 2 || !strings.Contains(output, `"new.example"`) {
			t.Fatalf("envoy-dispatch forget-hosted-domains new.example: exit %d, want 2 naming the argument:\n%s", code, output)
		}
		if output, code := forget(); code != 0 || !strings.Contains(output, " 2 ") {
			t.Fatalf("envoy-dispatch forget-hosted-domains: exit %d, want 0 naming the 2 rows it cleared:\n%s", code, output)
		}
		boot(t, database, "new.example").waitHealthy(t)
	})
}

// writeBootDomainPeople signs each of rows in through the people store, under the key the test's
// processes open refresh tokens with, recording its hosted domain, and makes a restricted one's row
// restricted.
func writeBootDomainPeople(t *testing.T, database *store.Store, rows []bootDomainPerson) {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey(bootDomainSigningKey), nil)
	for _, person := range rows {
		if _, err := people.SignInSubject(t.Context(), person.email, "subject-"+person.email, "refresh-"+person.email, "", person.hostedDomain, nil); err != nil {
			t.Fatalf("sign %s in: %v", person.email, err)
		}
		if person.restricted {
			if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = $1`, person.email); err != nil {
				t.Fatalf("make %s a restricted member: %v", person.email, err)
			}
		}
	}
}
