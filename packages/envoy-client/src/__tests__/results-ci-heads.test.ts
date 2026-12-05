import { expect, test } from "bun:test";
import type { CheckBasis, CheckBlock, CheckCI, CheckResult } from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/render-results";

// A check CI proves, read at two open pull request heads of one issue. Dispatch's `ci` member is
// the read at the newest head alone, and pass_stands carries the read at each head. These rows
// hold the printed lines to the head each outcome is at: the case beside a derived result is the
// one at that result's own commit, and the line that says whether a pass stands names each head
// that holds no pass, and each head that is not known in words of its own, with its commit and
// its pull request.

const repo = "acme/widgets";
const run = "unit-tests-2 / test";
const older = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const newer = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const learned_at = { at: "2026-11-28T20:40:25Z", kind: "read_at" } as const;
const olderHead: CheckBasis = { kind: "pull_request", commit: older, pull_request: 7, learned_at };
const newerHead: CheckBasis = { kind: "pull_request", commit: newer, pull_request: 8, learned_at };
const line = `- Check gone (before_merge): CI run ${run} has no result (absent)`;
const absentAtNewer: CheckCI = {
  run,
  state: "no_result",
  case: "absent",
  detail: `No CI run named ${run} is on ${newer}, the head of ${repo}#8.`,
  line,
  commit: newer,
  repo,
};
const passAtOlder: CheckCI = {
  run,
  state: "pass",
  case: "success",
  detail: `CI run ${run} concluded success at ${older}, the head of ${repo}#7.`,
  line: `- Check gone (before_merge): pass at ${older}, from CI run ${run}.`,
  commit: older,
  repo,
  result: "ci-run:9",
};
const derivedPass: CheckResult = {
  id: "ci-run:9",
  issue_key: "DSP-1",
  check_issue_key: "DSP-1",
  check_artifact_id: "verification",
  check_block_id: "gone",
  check_version: 1,
  check_sha256: "digest",
  check_words_moved: false,
  role: "ci",
  verdict: "pass",
  commit_sha: older,
  commit_stands: { answer: "at_basis", basis: olderHead },
  surface: "the test run",
  run,
  observed: `conclusion: success\nhttps://github.com/${repo}/actions/runs/1/job/9`,
  negative_control: "",
  screenshots: [],
  session: "",
  failed: 0,
  skipped: 0,
  excluded: 0,
  actor: { kind: "github_app", id: "github-actions" },
  created_at: "2026-11-28T19:00:00Z",
};
const check: CheckBlock = {
  issue_key: "DSP-1",
  artifact_id: "verification",
  block_id: "gone",
  ref: "dispatch://DSP-1/artifact/verification#b-gone",
  sha256: "digest",
  version: 1,
  when: "before_merge",
  text: "The unit tests pass.",
  negative_control: "",
  run: "",
  surface: "the test run",
  ci_check: run,
  compared_with: [newerHead, olderHead],
  ci: absentAtNewer,
  pass_stands: {
    answer: "no",
    subjects: [
      { basis: newerHead, answer: "no", reason: "no_result", ci: absentAtNewer },
      { basis: olderHead, answer: "yes", roles: ["ci"], results: ["ci-run:9"], ci: passAtOlder },
    ],
  },
  results: [derivedPass],
};

function render(changes: Partial<CheckBlock>): string {
  return formatCheckResults({
    issue: "DSP-1",
    verification_artifact_id: "verification",
    checks: [{ ...check, ...changes }],
  });
}

test("a pass at one head prints its own case, and the head with no pass is named as the one that blocks it", () => {
  expect(render({})).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): pass at ${older} by ci (CI run ${run}, success), that commit is the head of pull request #7. The unit tests pass.`,
      `  A pass stands: no, as this head has no pass: absent at ${newer} (${repo}#8).`,
      `  Pull request line: ${line}`,
      "  Reading: conclusion: success",
      `https://github.com/${repo}/actions/runs/1/job/9`,
    ].join("\n")
  );
});

test("each head with no pass is named with its own case, commit and pull request", () => {
  const notCompleted: CheckCI = {
    ...absentAtNewer,
    case: "not_completed",
    detail: `CI run ${run} is in_progress at ${older}, the head of ${repo}#7, and has not concluded.`,
    commit: older,
  };
  expect(
    render({
      pass_stands: {
        answer: "no",
        subjects: [
          { basis: newerHead, answer: "no", reason: "no_result", ci: absentAtNewer },
          { basis: olderHead, answer: "no", reason: "no_result", ci: notCompleted },
        ],
      },
      results: [],
    })
  ).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): no result: No CI run named ${run} is on ${newer}, the head of ${repo}#8. The unit tests pass.`,
      `  A pass stands: no, as these heads have no pass: absent at ${newer} (${repo}#8), not_completed at ${older} (${repo}#7).`,
      `  Pull request line: ${line}`,
    ].join("\n")
  );
});

test("a head with no pass whose pull request merged is named as merged", () => {
  const mergedNewer: CheckBasis = { ...newerHead, merged: true };
  expect(
    render({
      compared_with: [mergedNewer],
      pass_stands: {
        answer: "no",
        subjects: [{ basis: mergedNewer, answer: "no", reason: "no_result", ci: absentAtNewer }],
      },
      results: [],
    })
  ).toContain(
    `  A pass stands: no, as this head has no pass: absent at ${newer} (merged ${repo}#8).`
  );
});

test("a head that is not known is named apart from a head with no pass", () => {
  const unreadAtOlder: CheckCI = {
    ...absentAtNewer,
    state: "unread",
    case: "github_unreadable",
    detail: `GitHub could not be read for the check runs of ${repo} at ${older}: 502 Bad Gateway.`,
    line: `- Check gone (before_merge): CI run ${run} has no result (github_unreadable)`,
    commit: older,
  };
  expect(
    render({
      pass_stands: {
        answer: "no",
        subjects: [
          { basis: newerHead, answer: "no", reason: "no_result", ci: absentAtNewer },
          { basis: olderHead, answer: "unknown", reason: "read_failed", ci: unreadAtOlder },
        ],
      },
      results: [],
    })
  ).toContain(
    `  A pass stands: no, as this head has no pass: absent at ${newer} (${repo}#8), and this head is not known: github_unreadable at ${older} (${repo}#7).\n`
  );
});

test("a pass and a fail at one head make one reason, named by that reason", () => {
  expect(
    render({
      compared_with: [olderHead],
      ci: passAtOlder,
      pass_stands: {
        answer: "unknown",
        reason: "pass_and_fail",
        subjects: [
          { basis: olderHead, answer: "unknown", reason: "pass_and_fail", ci: passAtOlder },
        ],
      },
    })
  ).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): pass at ${older} by ci (CI run ${run}, success), that commit is the head of pull request #7. The unit tests pass.`,
      `  A pass stands: not known, as this head is not known: pass_and_fail at ${older} (${repo}#7).`,
      `  Pull request line: - Check gone (before_merge): pass at ${older}, from CI run ${run}.`,
      "  Reading: conclusion: success",
      `https://github.com/${repo}/actions/runs/1/job/9`,
    ].join("\n")
  );
});

// A read at a commit (`--at`): Dispatch's `ci` is the read at that commit, and the results hold
// the result derived at each head. The check's line is the result the read at that commit
// derived, or that read's reason for none, and never a result another head derived.

/** The check's own line of a read at `at`. */
function checkLineAt(at: string, changes: Partial<CheckBlock>): string | undefined {
  return formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [{ ...check, compared_with: [{ kind: "named", commit: at }], ...changes }],
    },
    { at }
  ).split("\n")[2];
}

const derivedPassAtNewer: CheckResult = {
  ...derivedPass,
  id: "ci-run:10",
  commit_sha: newer,
  commit_stands: { answer: "other_commit" },
  created_at: "2026-11-28T20:00:00Z",
};

test("a read at one head prints the result derived at that head, not the newer one of another head", () => {
  expect(
    checkLineAt(older, {
      ci: passAtOlder,
      pass_stands: { answer: "yes", roles: ["ci"], results: ["ci-run:9"] },
      results: [derivedPassAtNewer, derivedPass],
    })
  ).toStartWith(`- gone (before_merge): pass at ${older} by ci (CI run ${run}, success), `);
});

test("a read at a commit no head is at prints why it has no result there, not another head's result", () => {
  const elsewhere = "dddddddddddddddddddddddddddddddddddddddd";
  const notDerivedAt: CheckCI = {
    run,
    state: "no_result",
    case: "not_derived_at",
    detail: `Dispatch holds no result of this check at ${elsewhere}, since it derives the check only at ${newer}, the head of ${repo}#8 and at ${older}, the head of ${repo}#7.`,
    line: `- Check gone (before_merge): CI run ${run} has no result (not_derived_at)`,
    commit: elsewhere,
  };
  expect(
    checkLineAt(elsewhere, {
      ci: notDerivedAt,
      pass_stands: { answer: "no" },
      results: [{ ...derivedPass, commit_stands: { answer: "other_commit" } }],
    })
  ).toBe(`- gone (before_merge): no result: ${notDerivedAt.detail} The unit tests pass.`);
});
