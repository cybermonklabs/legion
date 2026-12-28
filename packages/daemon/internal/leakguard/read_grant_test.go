package leakguard

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

const readGrantStandInCheck = `cat >/dev/null
gh api --hostname github.com repos/invented-org/invented-repo --jq .visibility
exit 0
`

const readGrantStandInGh = `#!/bin/sh
printf 'GH_TOKEN=%s GITHUB_TOKEN=%s GITHUB_READ=%s\n' "${GH_TOKEN-}" "${GITHUB_TOKEN-}" "${GITHUB_READ-unset}" >>"$LEAK_TEST_GH_RECORD"
echo public
`

const readGrantStandInBroker = `#!/bin/sh
asked=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do asked="$asked $1"; shift; done
printf '%s\n' "${asked# }" >>"$LEAK_TEST_BROKER_RECORD"
if [ -n "${LEAK_TEST_BROKER_REFUSES-}" ]; then
	echo 'not a line of the broker'
	echo 'agent-secrets: the broker refused the request' >&2
	exit 1
fi
shift
echo 'agent-secrets: GITHUB_READ from the broker' >&2
GITHUB_READ=` + cipheraddr.PlaceholderPrefix + `read-not-a-secret
export GITHUB_READ
exec "$@"
`

func TestUnderTheAirlockThePushChecksReadsCarryAReadGrantWhenTheCallerHasNoToken(t *testing.T) {
	t.Parallel()
	const (
		target      = "LEAK_CHECK_READ_TARGET=invented-org"
		read        = cipheraddr.PlaceholderPrefix + "read-not-a-secret"
		callers     = "callers-token-not-a-secret"
		wantAsked   = "GITHUB_READ --target invented-org --ttl 5m --wait 20s --reason"
		noGrantLine = ""
		reason      = "Read repository metadata for the public leak check of a push"
		fallback    = "the read grant for the shared check was not had"
	)
	airlock := "HTTPS_PROXY=http://" + cipheraddr.AirlockProxyUser + ":placeholder@127.0.0.1:13381"
	other := "HTTPS_PROXY=http://127.0.0.1:3128"
	for _, tc := range []struct {
		name    string
		extra   []string
		refuses bool
		asked   string
		reason  string
		gh      string
		note    string
	}{
		{
			name:  "no token of the caller's under the airlock",
			extra: []string{airlock, target},
			asked: wantAsked, reason: reason + ".", gh: "GH_TOKEN=" + read + " GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "a worker's issue under the airlock",
			extra: []string{airlock, target, "LEGION_ISSUE=INVENTED-1"},
			asked: wantAsked, reason: reason + " on issue INVENTED-1.", gh: "GH_TOKEN=" + read + " GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "an issue variable that names no issue",
			extra: []string{airlock, target, "LEGION_ISSUE=INVENTED-1 --target other-org"},
			asked: wantAsked, reason: reason + ".", gh: "GH_TOKEN=" + read + " GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "the caller's own GH_TOKEN",
			extra: []string{airlock, target, "GH_TOKEN=" + callers},
			asked: noGrantLine, gh: "GH_TOKEN=" + callers + " GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "the caller's own GITHUB_TOKEN",
			extra: []string{airlock, target, "GITHUB_TOKEN=" + callers},
			asked: noGrantLine, gh: "GH_TOKEN= GITHUB_TOKEN=" + callers + " GITHUB_READ=unset",
		},
		{
			name:  "no target the image sets",
			extra: []string{airlock},
			asked: noGrantLine, gh: "GH_TOKEN= GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "a proxy that is not the airlock",
			extra: []string{other, target},
			asked: noGrantLine, gh: "GH_TOKEN= GITHUB_TOKEN= GITHUB_READ=unset",
		},
		{
			name:  "a broker that refuses the grant",
			extra: []string{airlock, target}, refuses: true,
			asked: wantAsked, gh: "GH_TOKEN= GITHUB_TOKEN= GITHUB_READ=unset",
			note: fallback + "; the check runs with no grant: agent-secrets ran no check: the broker refused the request",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{"gh": readGrantStandInGh, "agent-secrets": readGrantStandInBroker} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ghRecord, brokerRecord := filepath.Join(dir, "gh-record"), filepath.Join(dir, "broker-record")
			extra := slices.Concat([]string{
				"PATH=" + bin + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin",
				"LEAK_TEST_GH_RECORD=" + ghRecord, "LEAK_TEST_BROKER_RECORD=" + brokerRecord,
			}, tc.extra)
			if tc.refuses {
				extra = append(extra, "LEAK_TEST_BROKER_REFUSES=1")
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), readGrantStandInCheck), Public, extra...)
			var noted bytes.Buffer
			guard.opts.Stderr = &noted
			err := guard.Push(bound(t), PushRequest{
				Dir:     t.TempDir(),
				Remote:  "origin",
				URL:     "https://github.com/invented-org/invented-repo.git",
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
			})
			if err != nil {
				t.Fatalf("the push was stopped: %v", err)
			}
			gh, readErr := os.ReadFile(ghRecord)
			if readErr != nil {
				t.Fatalf("the shared check's gh did not run: %v", readErr)
			}
			if got := strings.TrimSuffix(string(gh), "\n"); got != tc.gh {
				t.Errorf("the shared check's gh ran with %q, want one call with %q", got, tc.gh)
			}
			asked, readErr := os.ReadFile(brokerRecord)
			switch {
			case tc.asked == noGrantLine && readErr == nil:
				t.Errorf("the guard asked the broker %q, want no grant asked", asked)
			case tc.asked == noGrantLine:
			case readErr != nil:
				t.Errorf("the guard asked the broker for no grant, want one asked with %q", tc.asked)
			default:
				lines := strings.Split(strings.TrimSuffix(string(asked), "\n"), "\n")
				if len(lines) != 1 || !strings.HasPrefix(lines[0], tc.asked+" ") {
					t.Errorf("the guard asked the broker %q, want one grant asked with %q", lines, tc.asked)
				}
				if tc.reason != "" && !strings.HasSuffix(lines[0], " --reason "+tc.reason) {
					t.Errorf("the guard asked the broker %q, want the reason %q", lines[0], tc.reason)
				}
			}
			switch note := noted.String(); {
			case tc.note == "" && strings.Contains(note, fallback):
				t.Errorf("the guard noted %q, want no fallback note", note)
			case tc.note == "":
			case !strings.Contains(note, tc.note):
				t.Errorf("the guard noted %q, want a line with %q", note, tc.note)
			case strings.Contains(note, "not a line of the broker"):
				t.Errorf("the guard noted %q, which holds a line the broker did not write as its own", note)
			}
		})
	}
}

func TestAPushTheCheckRefusesUnderTheReadGrantReportsTheChecksLinesAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(readGrantStandInBroker), 0o755); err != nil {
		t.Fatal(err)
	}
	brokerRecord := filepath.Join(dir, "broker-record")
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), refuses), Public,
		"PATH="+bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin",
		"LEAK_TEST_BROKER_RECORD="+brokerRecord,
		"HTTPS_PROXY=http://"+cipheraddr.AirlockProxyUser+":placeholder@127.0.0.1:13381",
		"LEAK_CHECK_READ_TARGET=invented-org")
	err := guard.Push(bound(t), PushRequest{
		Dir:     t.TempDir(),
		Remote:  "origin",
		URL:     "https://github.com/invented-org/invented-repo.git",
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: noSHA, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
	})
	refused := refusal(t, err)
	if refused.By != bySharedCheck {
		t.Errorf("the push was refused by %q, want the shared check", refused.By)
	}
	if want := []string{"LEAK CHECK: refusing: one of ours"}; !slices.Equal(refused.Lines, want) {
		t.Errorf("the report is %q, want the check's own lines %q", refused.Lines, want)
	}
	if _, err := os.Stat(brokerRecord); err != nil {
		t.Errorf("the guard asked the broker for no grant: %v", err)
	}
}
