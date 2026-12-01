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

// A read at a named commit (`?at=`) reads the check's run at that one commit, in the issue's
// repository, and `ci` is that read. Its headline is the result that read names, or where it names
// none the result `pass_stands` names, and that read's detail where neither names one, never
// `results[0]`, the newest derived result of any head, which a later fail at another head can be.
const failAtNewer: CheckResult = {
  ...derivedPass,
  id: "ci-run:12",
  verdict: "fail",
  commit_sha: newer,
  commit_stands: { answer: "at_basis", basis: newerHead },
  observed: `conclusion: failure\nhttps://github.com/${repo}/actions/runs/2/job/12`,
};

test("a read at a named commit headlines that commit's own result, not a later head's fail", () => {
  const output = formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [
        {
          ...check,
          ci: passAtOlder,
          results: [failAtNewer, derivedPass],
          pass_stands: {
            answer: "yes",
            subjects: [
              {
                basis: olderHead,
                answer: "yes",
                roles: ["ci"],
                results: ["ci-run:9"],
                ci: passAtOlder,
              },
            ],
          },
        },
      ],
    },
    { at: older }
  );
  expect(output).toContain(
    `- gone (before_merge): pass at ${older} by ci (CI run ${run}, success), that commit is the head of pull request #7. The unit tests pass.`
  );
  expect(output).not.toContain(`fail at ${newer}`);
});

test("a read at a named commit with no run of its own headlines that read's detail, not a head's result", () => {
  const output = formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [
        {
          ...check,
          ci: absentAtNewer,
          results: [derivedPass],
          pass_stands: {
            answer: "no",
            subjects: [{ basis: newerHead, answer: "no", reason: "no_result", ci: absentAtNewer }],
          },
        },
      ],
    },
    { at: newer }
  );
  expect(output).toContain(
    `- gone (before_merge): no result: ${absentAtNewer.detail} The unit tests pass.`
  );
  expect(output).not.toContain(`pass at ${older}`);
});

// A read at a named commit the issue's repository holds no run at, while a linked repository's
// pull request has its head there and its run derived a result that counts at the commit
// (results_pass_stands.go derivedAtAnotherHead). `ci` names no result, so `pass_stands.results`
// names the deciding result: the headline is that result, with its reading, not the `no result`
// line of the read that found nothing.
const linkedRepo = "acme/gadgets";
const named = "cccccccccccccccccccccccccccccccccccccccc";
const namedBasis: CheckResult["commit_stands"] = {
  answer: "at_basis",
  basis: { kind: "named", commit: named },
};
const noneAtNamed: CheckCI = {
  run,
  state: "no_result",
  case: "absent",
  detail: `No CI run named ${run} is on ${named} in ${repo}, the commit the read names.`,
  line: `- Check gone (before_merge): CI run ${run} has no result (absent)`,
  commit: named,
  repo,
};
const linkedFail: CheckResult = {
  ...derivedPass,
  id: "ci-run:15",
  verdict: "fail",
  commit_sha: named,
  commit_stands: namedBasis,
  observed: `conclusion: failure\nhttps://github.com/${linkedRepo}/actions/runs/3/job/15`,
};

test("a named read headlines the deciding result a linked repository derived, not the issue repository's empty read", () => {
  const output = formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [
        {
          ...check,
          ci: noneAtNamed,
          results: [linkedFail],
          pass_stands: { answer: "no", reason: "fail", results: ["ci-run:15"], commit: named },
        },
      ],
    },
    { at: named }
  );
  expect(output).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): fail at ${named} by ci (CI run ${run}), that commit is the commit you named. The unit tests pass.`,
      "  A pass stands: no.",
      `  Pull request line: - Check gone (before_merge): CI run ${run} has no result (absent)`,
      "  Reading: conclusion: failure",
      `https://github.com/${linkedRepo}/actions/runs/3/job/15`,
    ].join("\n")
  );
});

// A read at a named commit where the issue resolves to no repository, so Dispatch has no repository
// to read the named commit's runs in and sends `ci` as its real no_head shape: state no_result,
// case no_head, no commit, no repo, no result (results_ci.go ciNamedHead, ciUnconcluded with no
// head). A linked repository's pull request still has its head at the named commit and derives a
// result that `pass_stands` names, so that result is the headline. That read reached no verdict of
// its own, so no case prints beside the result: the `no_head` case is the empty read's, not this
// result's.
const noHeadNamed: CheckCI = {
  run,
  state: "no_result",
  case: "no_head",
  detail: `DSP-1 resolves to no repository, so Dispatch read no check run at ${named}, the commit the read names.`,
  line: `- Check gone (before_merge): CI run ${run} has no result (no_head)`,
};

test("a named read whose issue resolves to no repository headlines a linked result with no case beside it", () => {
  const output = formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [
        {
          ...check,
          ci: noHeadNamed,
          results: [linkedFail],
          pass_stands: { answer: "no", reason: "fail", results: ["ci-run:15"], commit: named },
        },
      ],
    },
    { at: named }
  );
  expect(output).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): fail at ${named} by ci (CI run ${run}), that commit is the commit you named. The unit tests pass.`,
      "  A pass stands: no.",
      `  Pull request line: - Check gone (before_merge): CI run ${run} has no result (no_head)`,
      "  Reading: conclusion: failure",
      `https://github.com/${linkedRepo}/actions/runs/3/job/15`,
    ].join("\n")
  );
});

// The issue's repository and a linked repository each hold a run at the named commit, one a pass
// and one a fail, so a pass and a fail count there (R4): `pass_stands.results` names both. The
// issue's own pass is the headline, and each other result it names prints on a line of its own
// with its reading, in the style of a recorded result's line.
const passAtNamed: CheckCI = {
  run,
  state: "pass",
  case: "success",
  detail: `CI run ${run} concluded success at ${named} in ${repo}.`,
  line: `- Check gone (before_merge): pass at ${named}, from CI run ${run}.`,
  commit: named,
  repo,
  result: "ci-run:14",
};
const passNamed: CheckResult = {
  ...derivedPass,
  id: "ci-run:14",
  verdict: "pass",
  commit_sha: named,
  commit_stands: namedBasis,
  observed: `conclusion: success\nhttps://github.com/${repo}/actions/runs/4/job/14`,
};

test("a named read a pass and a fail count at prints both: the issue's pass as the headline and the linked fail on its own line", () => {
  const output = formatCheckResults(
    {
      issue: "DSP-1",
      verification_artifact_id: "verification",
      checks: [
        {
          ...check,
          ci: passAtNamed,
          results: [passNamed, linkedFail],
          pass_stands: {
            answer: "unknown",
            reason: "pass_and_fail",
            results: ["ci-run:14", "ci-run:15"],
            commit: named,
          },
        },
      ],
    },
    { at: named }
  );
  expect(output).toBe(
    [
      "Checks of DSP-1:",
      "",
      `- gone (before_merge): pass at ${named} by ci (CI run ${run}, success), that commit is the commit you named. The unit tests pass.`,
      "  A pass stands: not known.",
      `  Pull request line: - Check gone (before_merge): pass at ${named}, from CI run ${run}.`,
      "  Reading: conclusion: success",
      `https://github.com/${repo}/actions/runs/4/job/14`,
      `  - fail by ci at ${named}. That commit is the commit you named. The check's words did not move after this result (result version 1, check version 1). Recorded 2026-11-28T19:00:00Z. Result ci-run:15.`,
      "    Reading: conclusion: failure",
      `https://github.com/${linkedRepo}/actions/runs/3/job/15`,
    ].join("\n")
  );
});

// A read at a commit (`--at`): `ci` is the read at that commit, and the check's line is the result
// that read derived, or that read's reason for none, and never a result another head derived.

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

test("a read at a commit no head is at prints that commit's own empty read, not another head's result", () => {
  const elsewhere = "dddddddddddddddddddddddddddddddddddddddd";
  const absentAtElsewhere: CheckCI = {
    run,
    state: "no_result",
    case: "absent",
    detail: `No CI run named ${run} is on ${elsewhere} in ${repo}, the commit the read names.`,
    line: `- Check gone (before_merge): CI run ${run} has no result (absent)`,
    commit: elsewhere,
    repo,
  };
  expect(
    checkLineAt(elsewhere, {
      ci: absentAtElsewhere,
      pass_stands: { answer: "no" },
      results: [{ ...derivedPass, commit_stands: { answer: "other_commit" } }],
    })
  ).toBe(`- gone (before_merge): no result: ${absentAtElsewhere.detail} The unit tests pass.`);
});
