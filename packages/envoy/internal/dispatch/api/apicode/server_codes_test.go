package apicode

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestTheServerCodesAreDeclared(t *testing.T) {
	t.Parallel()
	declared := All()
	for _, want := range []struct {
		code   Code
		name   string
		status int
	}{
		{SigninStartFailed, "SIGNIN_START_FAILED", http.StatusInternalServerError},
		{AuthParamsInvalid, "AUTH_PARAMS_INVALID", http.StatusBadRequest},
		{AuthStateInvalid, "AUTH_STATE_INVALID", http.StatusBadRequest},
		{SigninFailed, "SIGNIN_FAILED", http.StatusBadGateway},
		{SigninRecordFailed, "SIGNIN_RECORD_FAILED", http.StatusInternalServerError},
		{SessionFailed, "SESSION_FAILED", http.StatusInternalServerError},
		{SigninSuperseded, "SIGNIN_SUPERSEDED", http.StatusConflict},
		{SigninUnconfigured, "SIGNIN_UNCONFIGURED", http.StatusServiceUnavailable},
		{EventHeadUnavailable, "EVENT_HEAD_UNAVAILABLE", http.StatusServiceUnavailable},
		{EventHeadReadFailed, "EVENT_HEAD_READ_FAILED", http.StatusServiceUnavailable},
		{DevSigninForbidden, "DEV_SIGNIN_FORBIDDEN", http.StatusForbidden},
		{DevSigninInput, "DEV_SIGNIN_INPUT", http.StatusBadRequest},
		{DashboardNotBuilt, "DASHBOARD_NOT_BUILT", http.StatusNotFound},
		{StaticNotFound, "STATIC_NOT_FOUND", http.StatusNotFound},
		{StaticReadFailed, "STATIC_READ_FAILED", http.StatusInternalServerError},
		{AssetStoreUnavailable, "ASSET_STORE_UNAVAILABLE", http.StatusBadGateway},
		{AssetStoreBusy, "ASSET_STORE_BUSY", http.StatusServiceUnavailable},
		{MethodNotAllowed, "METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed},
		{GitHubPathRefused, "GITHUB_PATH_REFUSED", http.StatusNotFound},
		{GitHubTokenUnavailable, "GITHUB_TOKEN_UNAVAILABLE", http.StatusServiceUnavailable},
		{GitHubUpstream, "GITHUB_UPSTREAM", http.StatusBadGateway},
		{GitHubRateLimited, "GITHUB_RATE_LIMITED", http.StatusServiceUnavailable},
		{TestHookTimeout, "TEST_HOOK_TIMEOUT", http.StatusGatewayTimeout},
		{TestHookUnavailable, "TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable},
	} {
		t.Run("server "+want.name, func(t *testing.T) {
			t.Parallel()
			code := want.code
			if !code.IsServer() || code.ServerName() != want.name || code.ServerStatus() != want.status {
				t.Errorf("%s is server=%t %q %d, want a server code %s %d", code, code.IsServer(), code.ServerName(), code.ServerStatus(), want.name, want.status)
			}
			if code.InV1() || code.InV2() {
				t.Errorf("%s: InV1 %t, InV2 %t, want neither: no API version answers a server code", code, code.InV1(), code.InV2())
			}
			if code.IsFrame() || code.IsRelayed() || code.IsZero() || code.StatusFromCall() {
				t.Errorf("%s is also a frame, relayed, zero or call-status code", code)
			}
			if code.Name() != "" || code.V1Name() != "" || code.Status() != 0 || code.V1Status() != 0 || code.FrameName() != "" || code.RelayedName() != "" {
				t.Errorf("%s carries a name or status of another kind", code)
			}
			if !slices.Contains(declared, code) {
				t.Errorf("All() does not declare %s", want.name)
			}
			if got, text := code.String(), fmt.Sprintf("server %s %d", want.name, want.status); got != text {
				t.Errorf("String() = %q, want %q", got, text)
			}
		})
	}

	for _, want := range []struct {
		code Code
		name string
	}{
		{InvalidFrame, "INVALID_FRAME"},
		{TooManySubscriptions, "TOO_MANY_SUBSCRIPTIONS"},
	} {
		t.Run("frame "+want.name, func(t *testing.T) {
			t.Parallel()
			code := want.code
			if !code.IsFrame() || code.FrameName() != want.name {
				t.Errorf("%s is frame=%t %q, want a frame code %s", code, code.IsFrame(), code.FrameName(), want.name)
			}
			if code.ServerName() != "" || code.ServerStatus() != 0 {
				t.Errorf("%s: ServerName %q, ServerStatus %d, want none: a frame has no status", code, code.ServerName(), code.ServerStatus())
			}
			if code.InV1() || code.InV2() {
				t.Errorf("%s: InV1 %t, InV2 %t, want neither", code, code.InV1(), code.InV2())
			}
			if code.IsServer() || code.IsRelayed() || code.IsZero() || code.StatusFromCall() || code.Name() != "" || code.V1Name() != "" {
				t.Errorf("%s is also a server, relayed, zero or API code", code)
			}
			if !slices.Contains(declared, code) {
				t.Errorf("All() does not declare %s", want.name)
			}
			if got, text := code.String(), "frame "+want.name; got != text {
				t.Errorf("String() = %q, want %q", got, text)
			}
		})
	}

	// The two codes a server code beside them already had a declaration for: both versions answer
	// them, so no new declaration is made.
	for _, want := range []struct {
		code   Code
		name   string
		status int
	}{
		{TestHookFailed, "TEST_HOOK_FAILED", http.StatusInternalServerError},
		{StreamUnavailable, "STREAM_UNAVAILABLE", http.StatusServiceUnavailable},
	} {
		t.Run("reused "+want.name, func(t *testing.T) {
			t.Parallel()
			code := want.code
			if !code.InV1() || !code.InV2() {
				t.Errorf("%s: InV1 %t, InV2 %t, want both", code, code.InV1(), code.InV2())
			}
			if code.Name() != want.name || code.Status() != want.status || code.V1Name() != want.name || code.V1Status() != want.status {
				t.Errorf("%s answers v2 %s %d and v1 %s %d, want %s %d on both", code, code.Name(), code.Status(), code.V1Name(), code.V1Status(), want.name, want.status)
			}
			if code.IsServer() || code.IsFrame() || code.IsRelayed() {
				t.Errorf("%s is also a server, frame or relayed code", code)
			}
			if !slices.Contains(declared, code) {
				t.Errorf("All() does not declare %s", want.name)
			}
		})
	}
}

// sharedServerNames are the names two server codes carry on purpose, each with why.
var sharedServerNames = map[string]string{
	"GITHUB_LINK_FAILED": "one name the GitHub link answered at two statuses, 500 for a link it could not record and " +
		"502 for a GitHub that did not answer, and a refusal off the API keeps its bytes",
}

// serverNameClashes names each server or frame code of codes whose name an API code answers under
// either version, or another server or frame code carries but for sharedServerNames, and each name
// sharedServerNames admits that fewer than two codes carry.
func serverNameClashes(codes []Code) []string {
	owners := make(map[string]Code)
	for _, code := range codes {
		for _, name := range []string{code.Name(), code.V1Name()} {
			if name != "" {
				owners[name] = code
			}
		}
	}
	var clashes []string
	seen := make(map[string]Code)
	carriers := make(map[string]int)
	for _, code := range codes {
		name := code.ServerName() + code.FrameName()
		if name == "" {
			continue
		}
		carriers[name]++
		if other, taken := seen[name]; taken && sharedServerNames[name] == "" {
			clashes = append(clashes, fmt.Sprintf("%s names %s, which %s names too", code, name, other))
		}
		seen[name] = code
		if other, taken := owners[name]; taken {
			clashes = append(clashes, fmt.Sprintf("%s names %s, which the API code %s answers", code, name, other))
		}
	}
	for name, why := range sharedServerNames {
		if carriers[name] < 2 {
			clashes = append(clashes, fmt.Sprintf("sharedServerNames admits %s (%s), which %d server or frame code carries", name, why, carriers[name]))
		}
	}
	return clashes
}

// A name a server or a frame code carries names one code: no other declared code answers it under
// either version, and no two such codes share it but where sharedServerNames says why, so a client
// that reads a name reads one meaning.
func TestAServerOrFrameNameIsNoOtherCodes(t *testing.T) {
	t.Parallel()
	for _, clash := range serverNameClashes(All()) {
		t.Error(clash)
	}
	t.Run("a second code of a name, or an API code's name, fails it", func(t *testing.T) {
		scratch := []Code{
			{kind: serverKind, otherName: SigninFailed.ServerName(), otherStatus: http.StatusInternalServerError},
			{kind: frameKind, otherName: IssueNotFound.Name()},
		}
		if clashes := serverNameClashes(append(All(), scratch...)); len(clashes) != 2 {
			t.Fatalf("a scratch server code SIGNIN_FAILED 500 and a scratch frame code ISSUE_NOT_FOUND: clashes %q, want two", clashes)
		}
	})
}

func TestARelayedCodeIsMadeAtTheCallAndDeclaredNowhere(t *testing.T) {
	t.Parallel()
	before := len(All())
	code := Relayed("PROOF_INVALID", http.StatusForbidden)
	if len(All()) != before || slices.Contains(All(), code) {
		t.Errorf("Relayed added a code to All(): %d codes before, %d after", before, len(All()))
	}
	if !code.IsRelayed() || code.RelayedName() != "PROOF_INVALID" || code.RelayedStatus() != http.StatusForbidden {
		t.Errorf("%s is relayed=%t %q %d, want a relayed code PROOF_INVALID 403", code, code.IsRelayed(), code.RelayedName(), code.RelayedStatus())
	}
	if code.InV1() || code.InV2() || code.IsServer() || code.IsFrame() || code.IsZero() || code.StatusFromCall() {
		t.Errorf("%s is also an API, server, frame, zero or call-status code", code)
	}
	if code.Name() != "" || code.V1Name() != "" || code.ServerName() != "" || code.FrameName() != "" || code.ServerStatus() != 0 {
		t.Errorf("%s carries a name or status of another kind", code)
	}
	if got, want := code.String(), "relayed PROOF_INVALID 403"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if Relayed("PROOF_INVALID", http.StatusForbidden) != code {
		t.Error("two relayed codes of one name and status differ")
	}
	if Relayed("PROOF_INVALID", http.StatusBadGateway) == code {
		t.Error("two relayed codes of one name and two statuses are equal")
	}
	if got := Relayed("secret token: abc", http.StatusBadGateway).String(); strings.Contains(got, "secret") {
		t.Errorf("String() = %q, which holds a name that has no code's shape", got)
	}
	var other Code
	if other.RelayedName() != "" || other.RelayedStatus() != 0 || other.IsRelayed() {
		t.Error("the zero Code is relayed")
	}
}

func TestIsValidCodeShape(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		valid bool
	}{
		{"A", true},
		{"INTERNAL", true},
		{"PROOF_INVALID", true},
		{"ERROR_404", true},
		{"A_", true},
		{"A1", true},
		{strings.Repeat("A", 64), true},
		{strings.Repeat("A", 63) + "_", true},
		{strings.Repeat("A", 65), false},
		{strings.Repeat("A", 200), false},
		{"", false},
		{"1ABC", false},
		{"_ABC", false},
		{"abc", false},
		{"Abc", false},
		{"ABC-DEF", false},
		{"ABC DEF", false},
		{"ABC.DEF", false},
		{"ABC\n", false},
		{"ABC\x00", false},
		{`ABC"`, false},
		{"ÀBC", false},
		{"ABÇ", false},
		// KELVIN SIGN folds to a k, but is no upper-case ASCII letter.
		{"\u212a", false},
		// 64 bytes of two-byte runes, and 62 letters before one.
		{strings.Repeat("É", 32), false},
		{strings.Repeat("A", 62) + "É", false},
	} {
		if got := IsValidCodeShape(test.name); got != test.valid {
			t.Errorf("IsValidCodeShape(%q) = %t, want %t", test.name, got, test.valid)
		}
	}
}
