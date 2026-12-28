package requests

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestASecondReleaseOverTheSameInstallationLogsNoLeftOutLineAgain holds the left-out line to a
// change of state, not a beat: a github-app profile whose installation does not
// hold two of its permissions is released twice, the installation unchanged between the two, and
// the machine writes one ProfilePermissionLeftOutMessage line for each (profile, account,
// permission), at the first release, and none at the second. Each release's answer still names
// every entry it left out (Release.GitHubLeftOut), since that answer is the caller's own and no
// log line.
// If this test fails because it is brittle, delete it.
func TestASecondReleaseOverTheSameInstallationLogsNoLeftOutLineAgain(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "APP_KEY")
	capture := captureRecords(machine)
	retag(t, machine, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub == nil {
				return secrets.Minted{}, fmt.Errorf("%w: no scope", secrets.ErrMintRefused)
			}
			return secrets.Minted{Value: "token", Accounts: []string{"ada"}, LeftOut: map[string][]string{"ada": {"contents:write", "members"}}}, nil
		}},
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read", "APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant", request, err)
	}
	leftOut := map[string]map[string][]string{"APP_KEY": {"ada": {"contents:write", "members"}}}
	for _, release := range []string{"the first release", "a second release over the same installation"} {
		got, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
		if err != nil || got.Values["APP_KEY"] != "token" {
			t.Fatalf("%s: Values = %v, %v; want APP_KEY's token", release, got.Values, err)
		}
		if !reflect.DeepEqual(got.GitHubLeftOut, leftOut) {
			t.Fatalf("%s: the answer's left-out entries = %v, want %v on every release", release, got.GitHubLeftOut, leftOut)
		}
	}
	lines := linesOf(capture, leftOutLine)
	if len(lines) != 2 {
		t.Fatalf("two releases over an unchanged installation wrote %d %q lines, want 2, one for each entry at the first release and none at the second:\n%s",
			len(lines), leftOutLine, loggedText(capture))
	}
	for i, entry := range []string{"contents:write", "members"} {
		if line := lines[i]; line["name"] != "APP_KEY" || line["account"] != "ada" || line["permission"] != entry {
			t.Fatalf("line %d = %v; want one naming APP_KEY, ada and %s", i, line, entry)
		}
	}
}
