package main

import (
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The compiled envoy-dispatch under Identity-Aware Proxy's settings exits before it serves: under
// IAP it holds no Google refresh token, so it cannot see Google refuse a person who left, and that
// person's tokens would keep working. The IAP row carries what envoy-infra's gcp:Dispatch renders
// behind its IAP door (DISPATCH_IDENTITY=iap, DISPATCH_IAP_AUDIENCE and DISPATCH_SIGNIN_DOMAIN).
// The refusal is judged before every other setting, so this row gets it and not the refusal of a
// setting a release removed. The cookie row, the domain sign-in against a fake issuer in Google's
// place (DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER) with no IAP setting, starts and answers a sign-in,
// so the IAP row's exit is the refusal's and not a start that fails for another reason.
func TestDispatchRefusesToStartUnderIAP(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each row starts a Dispatch process against Postgres", storetest.DatabaseURLEnv)
	}
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	domainSignIn := map[string]string{
		"DISPATCH_SIGNIN_ISSUER":             issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID":          cookieClientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":      cookieClientSecret,
		"DISPATCH_SIGNIN_DOMAIN":             "example.com",
		"DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER": "1",
		"DISPATCH_INSECURE_COOKIE":           "1",
	}
	staleAudience := maps.Clone(domainSignIn)
	staleAudience["DISPATCH_IAP_AUDIENCE"] = "/projects/123456789012/global/backendServices/9876543210"
	const wantIAPRefusal = "DISPATCH_IDENTITY=iap is not supported: Dispatch does not run behind Identity-Aware Proxy. " +
		"Under IAP it keeps no Google refresh token, so it cannot see Google refuse a person's sign-in, " +
		"and that person's personal tokens and broker credentials would keep working. " +
		"Use DISPATCH_IDENTITY=cookie with DISPATCH_SIGNIN_DOMAIN. INFRA-7005 removes the staging IAP entrance."

	ran := map[string]bool{}
	for _, row := range []struct {
		name        string
		env         map[string]string
		refusal     string
		refusalHead string
	}{
		{
			name: "the IAP door's settings",
			env: map[string]string{
				"DISPATCH_IDENTITY":      "iap",
				"DISPATCH_IAP_AUDIENCE":  "/projects/123456789012/global/backendServices/9876543210",
				"DISPATCH_SIGNIN_DOMAIN": "example.com",
			},
			refusal: wantIAPRefusal,
		},
		{
			name:        "the stale audience with cookie sign-in",
			env:         staleAudience,
			refusalHead: "DISPATCH_IAP_AUDIENCE is no longer read and must be unset",
		},
		{name: "the cookie domain sign-in", env: domainSignIn},
	} {
		t.Run(row.name, func(t *testing.T) {
			ran[row.name] = true
			// What a deployment renders: no header identity, which the harness sets by default, and
			// DISPATCH_IDENTITY only where the row names it.
			without := []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}
			if _, named := row.env["DISPATCH_IDENTITY"]; !named {
				without = append(without, "DISPATCH_IDENTITY")
			}
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: row.env, Without: without})
			if row.refusal == "" && row.refusalHead == "" {
				process.waitHealthy(t)
				requireDomainSignInStarts(t, process, issuer)
				return
			}
			line := processBootRefusal(t, process, "dispatch: resolve boot config")
			refusal, ok := horizontest.Field(line, "error")
			if !ok {
				t.Fatalf("the boot log has no error field: %s", line)
			}
			if row.refusal != "" && refusal != row.refusal {
				t.Errorf("boot refusal = %q; want the full R9 refusal %q", refusal, row.refusal)
			}
			if row.refusalHead != "" && !strings.HasPrefix(refusal, row.refusalHead) {
				t.Errorf("boot refusal = %q; want it to start with %q", refusal, row.refusalHead)
			}
		})
	}
	for _, name := range []string{"the IAP door's settings", "the stale audience with cookie sign-in", "the cookie domain sign-in"} {
		if !ran[name] {
			t.Errorf("required startup row did not run: %s", name)
		}
	}
}

// processBootRefusal waits for process to exit before it serves, and answers the error its boot
// logged under message. It fails the test when the process serves first, exits 0, or logs no
// such refusal.
func processBootRefusal(t *testing.T, process *dispatchProcess, message string) string {
	t.Helper()
	exited := testwait.Until(t, "Dispatch to exit before it serves", func() (withOutput[bool], bool) {
		select {
		case <-process.Exited:
			return readWith(true, process.Output), true
		default:
		}
		return readWith(false, process.Output), strings.Contains(process.Output.String(), process.listeningLine())
	})
	if !exited.read {
		t.Fatalf("Dispatch served, want a boot refusal before it serves:\n%s", process.Output.String())
	}
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Fatalf("Dispatch exited 0, want a boot refusal:\n%s", process.Output.String())
	}
	lines := process.logLines(`msg="` + message + `"`)
	if len(lines) != 1 {
		t.Fatalf("Dispatch logged %d boot refusals, want one:\n%s", len(lines), process.Output.String())
	}
	return lines[0]
}

// requireDomainSignInStarts requires the process to send a browser that starts a sign-in to
// issuer's authorization endpoint for the Workspace domain example.com, once the process has read
// the issuer's discovery document in the background.
func requireDomainSignInStarts(t *testing.T, process *dispatchProcess, issuer *oidctest.Issuer) {
	t.Helper()
	testwait.Until(t, "GET /auth/start to send the browser to the issuer for example.com", func() (string, bool) {
		response := browserGet(t, process.url("/auth/start"), nil)
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		location, err := url.Parse(response.Header.Get("Location"))
		reading := response.Status + " " + response.Header.Get("Location") + " " + string(body)
		return reading, response.StatusCode == http.StatusFound && err == nil &&
			strings.HasPrefix(location.String(), issuer.URL()+"/") && location.Query().Get("hd") == "example.com"
	})
}
