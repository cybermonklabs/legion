package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/testexec"
)

var stubDispatch = `#!/bin/sh
if [ "$CI_REPORT_STUB_MODE" = hang ]; then echo "the write went out" >&2; fi
calls="$CI_REPORT_STUB_DIR"
n=0
while [ -e "$calls/$n.args" ]; do n=$((n + 1)); done
printf '%s\0' "$@" > "$calls/$n.args"
cat > "$calls/$n.stdin"
printf '%s' "${DISPATCH_RESULTS_TOKEN-unset}" > "$calls/$n.token"
env | sed -n 's/^\(ACTIONS_ID_TOKEN_[A-Za-z0-9_]*\)=.*/\1/p' > "$calls/$n.oidc"
check=
commit=
while [ $# -gt 0 ]; do
  if [ "$1" = --check ]; then check=$2; fi
  if [ "$1" = --commit ]; then commit=$2; fi
  shift
done
case $CI_REPORT_STUB_MODE in
refuse) printf '%s\n' ` + shellWord(airlockLine(403, "NO_PLACEHOLDER", noPlaceholderLine)) + `; exit 1 ;;
grant-ended) printf '%s\n' ` + shellWord(airlockLine(407, grantNotLive, tunnelRefused407Line)) + `; exit 1 ;;
ends-after-first) if [ "$n" -ge 1 ]; then printf '%s\n' ` + shellWord(airlockLine(407, grantNotLive, tunnelRefused407Line)) + `; exit 1; fi ;;
grant-refused) printf '%s\n' ` + shellWord(airlockLine(407, grantNotLive, grantRefusedLine)) + `; exit 1 ;;
grant-ended-unknown) echo '{"write_outcome_unknown":"GRANT_NOT_LIVE"}'; exit 1 ;;
tunnel-unknown) echo '{"write_outcome_unknown":"AIRLOCK_TUNNEL_REFUSED"}'; exit 1 ;;
tunnel-503) printf '%s\n' ` + shellWord(airlockLine(503, "GRANT_UNREADABLE", tunnelRefused503Line)) + `; exit 1 ;;
tunnel-407-other) printf '%s\n' ` + shellWord(airlockLine(407, "PROXY_CREDENTIAL", tunnelRefused407Line)) + `; exit 1 ;;
landed) echo '{"landed_without_answer":"` + contracts.IdempotencyKeyCommitted + `"}'; exit 0 ;;
answer-lost) echo '{"landed_without_answer":"` + answerLost + `"}'; exit 0 ;;
no-id) echo '{"landed_without_answer":""}'; exit 0 ;;
unknown) echo '{"write_outcome_unknown":"ECONNRESET"}'; exit 1 ;;
unknown-exit-0) echo '{"write_outcome_unknown":"ECONNRESET"}'; exit 0 ;;
unknown-status) printf '{"write_outcome_unknown":"FIRST_QUOTA","status":429,"read_back":"dispatch api --path \\"/api/v1/projects/ACME/results?commit=%s&check=%s\\""}\n' "$commit" "$check"; exit 1 ;;
unknown-detail) printf '{"write_outcome_unknown":"SPEC_FILES_REFUSED","status":409,"detail":"The first spec problem was reported for credential %s."}\n' "$DISPATCH_RESULTS_TOKEN"; exit 1 ;;
interrupted) kill -TERM "$$" ;;
quote-token) printf '%s%s%s\n' ` + shellWord(quotedTokenBefore) + ` "$DISPATCH_RESULTS_TOKEN" ` + shellWord(quotedTokenAfter) + ` >&2; printf '%s\n' ` + shellWord(quotedTokenRefusal) + `; exit 1 ;;
hang) sh -c 'echo $$ > "$1"; exec sleep 3600' sh "$calls/$n.held" & if [ -n "$CI_REPORT_STUB_READY" ]; then echo ready > "$CI_REPORT_STUB_READY"; fi; exec sleep 3600 ;;
store-held) sh -c 'echo $$ > "$1"; exec sleep 3600' sh "$calls/$n.held" & ;;
esac
cat <<EOF
{
  "id": "row-$check",
  "seq": $n,
  "kind": "run",
  "attestation": {
    "_type": "https://in-toto.io/Statement/v1",
    "predicate": {
      "project": "ACME",
      "check": "$check",
      "recorder": {
        "session": "` + recorderSession + `",
        "principal": "workflow-results:example-org/example-repo/.github/workflows/ci-results.yaml"
      }
    }
  }
}
EOF
`

const stubModes = "store refuse grant-ended ends-after-first grant-refused grant-ended-unknown tunnel-unknown tunnel-503 tunnel-407-other landed answer-lost no-id unknown unknown-exit-0 unknown-status unknown-detail interrupted quote-token hang store-held"

func airlockLine(status int, code, said string) string {
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	refused := struct {
		Status int    `json:"status"`
		Code   string `json:"code"`
		Said   string `json:"said"`
	}{status, code, said}
	if err := encoder.Encode(map[string]any{"airlock_refused": refused}); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(line.String(), "\n")
}

func shellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const noPlaceholderLine = "NO_PLACEHOLDER: airlock: a request to this host carries the grant's [redacted] as its one Authorization header, DPoP ; this one does not…; nothing was stored"

const tunnelRefused407Line = "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (407 Proxy Authentication Required); nothing was sent to Dispatch"

const tunnelRefused503Line = "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (503 Service Unavailable); nothing was sent to Dispatch"

const grantRefusedLine = "GRANT_NOT_LIVE: airlock: grant is expired, revoked, or its session ended (answer 7f3a); nothing was stored"

const (
	quotedTokenBefore  = "warning: the request carried the credential "
	quotedTokenAfter   = " and Dispatch refused it"
	quotedTokenRefusal = "UNAUTHORIZED: the results token was refused; nothing was stored"
)

const answerLost = "ANSWER_LOST"

const recorderSession = "ci-results:example-org/example-repo/.github/workflows/ci-results.yaml"

type call struct {
	args         []string
	stdin, token string
	oidc         []string
}

type stub struct {
	path, dir string
}

func newStub(t *testing.T) stub {
	t.Helper()
	root := t.TempDir()
	s := stub{path: filepath.Join(root, "dispatch"), dir: filepath.Join(root, "calls")}
	if err := os.Mkdir(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(s.path, []byte(stubDispatch), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		held, _ := filepath.Glob(filepath.Join(s.dir, "*.held"))
		for _, file := range held {
			text, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			if pid, err := strconv.Atoi(strings.TrimSpace(string(text))); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	return s
}

func (s stub) env(mode string) []string {
	if !slices.Contains(strings.Fields(stubModes), mode) {
		panic("the stub has no mode " + mode)
	}
	return []string{"CI_REPORT_STUB_DIR=" + s.dir, "CI_REPORT_STUB_MODE=" + mode}
}

func (s stub) calls(t *testing.T) []call {
	t.Helper()
	var calls []call
	for n := 0; ; n++ {
		args, err := os.ReadFile(filepath.Join(s.dir, fmt.Sprintf("%d.args", n)))
		if errors.Is(err, os.ErrNotExist) {
			return calls
		} else if err != nil {
			t.Fatal(err)
		}
		read := func(part string) string {
			t.Helper()
			content, err := os.ReadFile(filepath.Join(s.dir, fmt.Sprintf("%d.%s", n, part)))
			if err != nil {
				t.Fatal(err)
			}
			return string(content)
		}
		calls = append(calls, call{
			args:  strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00"),
			stdin: read("stdin"), token: read("token"),
			oidc: strings.Fields(read("oidc")),
		})
	}
}

func equalCall(a, b call) bool {
	return slices.Equal(a.args, b.args) && a.stdin == b.stdin && slices.Equal(a.oidc, b.oidc)
}
