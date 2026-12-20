import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

// The Claude backend proofs' implementer checkpoint, assert_implementer_handoff, and the read of the
// implementer's handoff their stall check makes, implementer_handoff through handoff_recorded, taken
// from lib/claude-transcript.sh by name with lib/workflow.sh's assert_round_handoff, and run under
// the proofs' own `set -Eeuo pipefail` against stand-ins for the rig: a daemon whose issue LEG-1
// stands in $PHASE until wait_for_phase moves it and whose implementer reported the commit $HANDOFF
// (none when empty) at review round 0, and a GitHub whose only open pull requests are $OPEN_PRS on
// legion/LEG-1 of sjawhar/legion-smoke. A stand-in the checkpoint calls for its effect writes its
// call on fd 3, the run's stdout, so a row reads what the checkpoint asked of the rig and in what
// order.
const transcriptLib = join(import.meta.dir, "claude-transcript.sh");
const workflowLib = join(import.meta.dir, "workflow.sh");
const fromTranscript = scriptFunctions(transcriptLib);
const fromWorkflow = scriptFunctions(workflowLib);

function run(body: string, rig: { phase: string; handoff: string; openPrs: number }) {
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -Eeuo pipefail
${nameMissingHelpers(transcriptLib, workflowLib)}
exec 3>&1
fail() { printf 'FAIL %s\\n' "$*" >&2; exit 1; }
issue=LEG-1 repo=sjawhar/legion-smoke transcript=/claude/LEG-1.jsonl phase=$PHASE
wait_for_phase() { printf 'wait_for_phase %s\\n' "$*" >&3; phase=$2; }
# role_handoff ISSUE ROLE [PHASE...], as lib/workflow.sh's reads the daemon's rows: the commit
# LEG-1's implementer reported, while the issue stands in one of the PHASEs (in any when none is named).
role_handoff() {
  local p
  [ "$1 $2" = "LEG-1 implementer" ] && [ -n "$HANDOFF" ] || return 0
  shift 2
  [ "$#" -gt 0 ] || { printf '%s\\n' "$HANDOFF"; return 0; }
  for p in "$@"; do
    if [ "$p" = "$phase" ]; then printf '%s\\n' "$HANDOFF"; fi
  done
}
review_round() { printf '0\\n'; }
assert_handoff_record() { printf 'assert_handoff_record %s\\n' "$*" >&3; }
smoke_commit_files() { printf 'smoke_commit_files %s\\n' "$*" >&3; printf 'README.md\\n'; }
# gh answers the count of open pull requests on legion/LEG-1 of sjawhar/legion-smoke, and none for
# a list of another repository, state or branch.
gh() {
  local want
  for want in "-R sjawhar/legion-smoke" "pr list" "--state open" "--head legion/LEG-1"; do
    case " $* " in *" $want "*) ;; *) printf '0\\n'; return 0 ;; esac
  done
  printf '%s\\n' "$OPEN_PRS"
}
legion_handoff_in() { :; }
${fromWorkflow("assert_round_handoff")}
${fromTranscript("implementer_handoff")}
${fromTranscript("handoff_recorded")}
${fromTranscript("assert_implementer_handoff")}
${body}
`,
    ],
    {
      env: {
        PATH: process.env.PATH,
        PHASE: rig.phase,
        HANDOFF: rig.handoff,
        OPEN_PRS: String(rig.openPrs),
      },
    }
  );
  const stdout = result.stdout.toString();
  const stderr = result.stderr.toString();
  expectNoMissingHelpers(stdout, stderr);
  return { code: result.exitCode, calls: stdout.trim().split("\n"), stderr: stderr.trim() };
}

describe("assert_implementer_handoff", () => {
  for (const bound of [900, 1200]) {
    test(`with one pull request open, waits ${bound}s for testing and reads the handoff there`, () => {
      const { code, calls, stderr } = run(
        `assert_implementer_handoff ${bound}\nprintf 'commit %s\\n' "$commit"`,
        { phase: "implementing", handoff: "c0ffee", openPrs: 1 }
      );
      expect(stderr).toBe("");
      expect(code).toBe(0);
      expect(calls).toEqual([
        `wait_for_phase LEG-1 testing ${bound}`,
        "assert_handoff_record LEG-1 implementer implementing 0",
        "smoke_commit_files c0ffee",
        "commit c0ffee",
      ]);
    });
  }

  for (const open of [0, 2]) {
    test(`fails naming the ${open} pull requests open on the issue branch, not exactly 1`, () => {
      const { code, stderr } = run("assert_implementer_handoff 900", {
        phase: "implementing",
        handoff: "c0ffee",
        openPrs: open,
      });
      expect(code).toBe(1);
      expect(stderr).toContain(`has ${open} open pull requests on legion/LEG-1`);
    });
  }

  test("fails when the issue reached testing with no handoff of the implementer's round", () => {
    const { code, stderr } = run("assert_implementer_handoff 900", {
      phase: "implementing",
      handoff: "",
      openPrs: 1,
    });
    expect(code).toBe(1);
    expect(stderr).toContain(
      "LEG-1 reached testing without the implementer's implementing round 0"
    );
  });
});

describe("handoff_recorded", () => {
  for (const phase of ["implementing", "testing"]) {
    test(`holds on the implementer's handoff with the issue in ${phase}`, () => {
      const { code, stderr } = run("handoff_recorded", { phase, handoff: "c0ffee", openPrs: 0 });
      expect(stderr).toBe("");
      expect(code).toBe(0);
    });
  }
});
