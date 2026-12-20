import { describe, expect, test } from "bun:test";
import { workflowHarness } from "./workflow-harness";

// close_run_pull_requests (lib/workflow.sh) under workflow-harness.ts, against a fake gh that
// refuses every call whose first argument is an option, as the devbox shim's leak check can: so
// each gh call of the lib is held to naming its command before -R. The fake logs each call, each
// argument as a shell word (printf %q), so one argument holding spaces does not read as several.
// It answers `pr list` with FAKE_GH_PRS, the open pull requests as run_pull_requests' --jq leaves
// them. For FAKE_GH_BRANCH_KEPT, a pull request whose close leaves its branch, the close exits 1
// and `pr view` answers CLOSED.
const run = workflowHarness(
  "run-pull-requests-test",
  `#!/usr/bin/env bash
call=$(printf ' %q' "$@")
printf '%s\\n' "\${call# }" >>"$FAKE_GH_LOG"
case $1 in
-*)
  printf 'LEAK CHECK: refusing gh %s %s: its options come before the command. Nothing was sent. Put the options after the command.\\n' "$1" "$2" >&2
  exit 1
  ;;
esac
kept=\${FAKE_GH_BRANCH_KEPT:--}
case " $* " in
*" pr list "*) printf '%s\\n' $FAKE_GH_PRS ;;
*" pr close $kept "*)
  printf 'could not delete branch legion/S3TEST-1\\n' >&2
  exit 1
  ;;
*" pr view $kept "*) printf 'CLOSED\\n' ;;
esac
`
);

// The close runs as the Claude Code proof's teardown runs it: cleanup() in
// claude-backend-tmux.sh turns set -e off and sets this ERR trap of its own.
const teardown = `set +e
trap 'printf "cleanup warning: line %s exited %s\\n" "$LINENO" "$?" >&2' ERR
close_run_pull_requests`;

describe("close_run_pull_requests", () => {
  test("closes each of the run's open pull requests with its branch", () => {
    const r = run(teardown, { FAKE_GH_PRS: "7 9" });
    expect(r.stdout).toBe(
      "closed sjawhar/legion-smoke#7 and deleted its branch\nclosed sjawhar/legion-smoke#9 and deleted its branch\n"
    );
    expect(r.stderr).toBe("");
    expect(r.status).toBe(0);
    expect(r.calls[0]).toStartWith("pr list -R sjawhar/legion-smoke ");
    expect(r.calls.slice(1)).toEqual([
      "pr close 7 -R sjawhar/legion-smoke --delete-branch",
      "pr close 9 -R sjawhar/legion-smoke --delete-branch",
    ]);
  });

  test("reads back a pull request whose close left its branch, and reports it closed", () => {
    const r = run(teardown, { FAKE_GH_PRS: "7", FAKE_GH_BRANCH_KEPT: "7" });
    expect(r.stdout).toBe(
      "closed sjawhar/legion-smoke#7; its branch was not deleted: could not delete branch legion/S3TEST-1\n"
    );
    expect(r.stderr).toBe("");
    expect(r.status).toBe(0);
    expect(r.calls.slice(1)).toEqual([
      "pr close 7 -R sjawhar/legion-smoke --delete-branch",
      "pr view 7 -R sjawhar/legion-smoke --json state --jq .state",
    ]);
  });
});
