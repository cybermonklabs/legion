import { expect, test } from "bun:test";
import type { CheckBasis, CheckBlock, CheckCI, CheckResult } from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/check-results";

// A check CI proves, read at two open pull request heads of one issue. Dispatch's `ci` member is
// the read at the newest head, and pass_stands carries the read at each head. These rows hold the
// printed lines to the head each outcome is at: the derived result printed with the check is the
// one its own `ci` read derived, never another head's result beside that read's case, and each
// head a pass must stand at has a line of its own with its pull request, its commit and its state,
// then the pull-request body line Dispatch wrote for that head, which names its run's case. Each
// fixture is in the shape the server answers: a head's `line` names its case, and a pass and a
// fail at one head name both results.

const repo = "acme/widgets";
const run = "unit-tests-2 / test";
const older = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const newer = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const learned_at = { at: "2026-11-28T20:40:25Z", kind: "read_at" } as const;
const learned = `(Dispatch read it ${learned_at.at})`;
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

const block = (rendered: string) => rendered.split("\n").slice(2);

test("a pass at one head prints on that head's line, and the head with no pass is named with its case", () => {
  expect(block(render({})).slice(0, 6)).toEqual([
    `- gone (before_merge): no result: No CI run named ${run} is on ${newer}, the head of ${repo}#8. The unit tests pass.`,
    "  A pass stands: no, as 1 of 2 heads read yes.",
    `  - #8 at ${newer} ${learned}: no, as it holds no result.`,
    `    Pull request line: ${line}`,
    `  - #7 at ${older} ${learned}: yes, from ci. Pass ci-run:9 decides it.`,
    `    Pull request line: - Check gone (before_merge): pass at ${older}, from CI run ${run}.`,
  ]);
});

test("each head with no pass is named with its own commit, pull request and case", () => {
  const notCompleted: CheckCI = {
    ...absentAtNewer,
    case: "not_completed",
    detail: `CI run ${run} is in_progress at ${older}, the head of ${repo}#7, and has not concluded.`,
    line: `- Check gone (before_merge): CI run ${run} has no result (not_completed)`,
    commit: older,
  };
  expect(
    block(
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
    )
  ).toEqual([
    `- gone (before_merge): no result: No CI run named ${run} is on ${newer}, the head of ${repo}#8. The unit tests pass.`,
    "  A pass stands: no, as 0 of 2 heads read yes.",
    `  - #8 at ${newer} ${learned}: no, as it holds no result.`,
    `    Pull request line: ${line}`,
    `  - #7 at ${older} ${learned}: no, as it holds no result.`,
    `    Pull request line: ${notCompleted.line}`,
  ]);
});

test("a head that is not known is named apart from a head with no pass, with the read that did not answer", () => {
  const unreadAtOlder: CheckCI = {
    ...absentAtNewer,
    state: "unread",
    case: "github_unreadable",
    detail: `GitHub could not be read for the check runs of ${repo} at ${older}: 502 Bad Gateway.`,
    line: `- Check gone (before_merge): CI run ${run} has no result (github_unreadable)`,
    commit: older,
  };
  expect(
    block(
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
    ).slice(4)
  ).toEqual([
    `  - #7 at ${older} ${learned}: not known, as Dispatch could not read CI run ${run} there.`,
    `    Pull request line: ${unreadAtOlder.line}`,
  ]);
});

test("a pass and a fail at one head make one reason, named by both results", () => {
  const failAtOlder: CheckResult = {
    ...derivedPass,
    id: "ci-run:10",
    verdict: "fail",
    observed: "conclusion: failure\nhttps://github.com/acme/infra/actions/runs/2/job/10",
    created_at: "2026-11-28T19:01:00Z",
  };
  expect(
    block(
      render({
        compared_with: [olderHead],
        ci: passAtOlder,
        results: [derivedPass, failAtOlder],
        pass_stands: {
          answer: "unknown",
          reason: "pass_and_fail",
          subjects: [
            {
              basis: olderHead,
              answer: "unknown",
              reason: "pass_and_fail",
              results: ["ci-run:9", "ci-run:10"],
              ci: passAtOlder,
            },
          ],
        },
      })
    ).slice(0, 3)
  ).toEqual([
    `- gone (before_merge): pass at ${older} by ci (CI run ${run}, success), that commit is the head of pull request #7. The unit tests pass.`,
    "  A pass stands: not known, as 0 of 1 heads read yes.",
    `  - #7 at ${older} ${learned}: not known, as pass ci-run:9 and fail ci-run:10 count at this commit. A later pass does not end this. A retraction of the wrong one ends it, and so does a change of the check's words. A new head of the pull request gets a state of its own.`,
  ]);
});

// A pass-and-fail head whose answer names no result. No server sends such an answer (subjectState
// names the newest pass and the newest fail), and the head's line then says what holds without
// the ids, as the yes and no paths of subjectStateWords do.
test("a pass and a fail at one head that names no result read as both, with no id", () => {
  const lines = block(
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
  );
  expect(lines[2]).toBe(
    `  - #7 at ${older} ${learned}: not known, as a pass and a fail count at this commit. A later pass does not end this. A retraction of the wrong one ends it, and so does a change of the check's words. A new head of the pull request gets a state of its own.`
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

const target = "//example:checks_test";
const targetCase = "TestA/sub";
const targetResultID = `ci-run:target:report:verification:gone:${repo}:${newer}`;
const terminal = "cccccccccccccccccccccccccccccccccccccccc";
const jobURL = `https://github.com/${repo}/actions/runs/1/job/9`;

for (const row of [
  { name: "executed", execution: ["executed"], source: `${target}; executed` },
  {
    name: "local reuse with case and configuration",
    execution: ["reused-local"],
    test: targetCase,
    configuration: "race",
    source: `${target} case "TestA/sub"; configuration race; reused-local`,
  },
  {
    name: "remote reuse with an exact configuration set",
    execution: ["reused-remote"],
    test: targetCase,
    configuration: "natslive race",
    source: `${target} case "TestA/sub"; configuration natslive race; reused-remote`,
  },
  {
    name: "mixed execution",
    execution: ["executed", "reused-remote"],
    source: `${target}; executed, reused-remote`,
  },
  {
    name: "a base pass with a different terminal source",
    execution: ["executed"],
    base: older,
    terminal,
    source: `${target}; selection base ${older}; terminal source ${terminal}; executed`,
  },
]) {
  test(`a target result prints ${row.name} and its reporting job at the exact head`, () => {
    const rendered = render({
      ci: {
        ...passAtOlder,
        case: "target_pass",
        commit: newer,
        target,
        test: row.test,
        execution: row.execution,
        selection_base: row.base,
        source_commit: row.terminal ?? newer,
        job_name: run,
        job_url: jobURL,
        result: targetResultID,
      },
      ci_check: undefined,
      ci_target: "@@//example:checks_test",
      ci_test: row.test,
      ci_config: row.configuration,
      pass_stands: { answer: "yes", roles: ["ci"] },
      results: [
        { ...derivedPass, id: `${targetResultID}:older` },
        {
          ...derivedPass,
          id: targetResultID,
          commit_sha: newer,
          commit_stands: { answer: "at_basis", basis: newerHead },
          observed: "The target's own Bazel records establish the pass.",
        },
      ],
    });
    expect(block(rendered)[0]).toBe(
      `- gone (before_merge): pass at ${newer} by ci (Bazel target ${row.source}; job ${run}; ${jobURL}), that commit is the head of pull request #8. The unit tests pass.`
    );
  });
}

test("an unproved target prints its selectors and reason instead of another head's pass", () => {
  const detail = 'target //example:checks_test has no unique terminal pass of case "TestA/sub"';
  const rendered = render({
    ci: {
      ...absentAtNewer,
      case: "target_no_result",
      target,
      test: targetCase,
      detail,
      line: `- Check gone (before_merge): no_result at ${newer}, from Bazel target ${target}. ${detail}`,
    },
    ci_check: undefined,
    ci_target: target,
    ci_test: targetCase,
    ci_config: "race",
    results: [{ ...derivedPass, id: `${targetResultID}:older`, observed: "Older target pass." }],
  });
  expect(block(rendered)[0]).toBe(
    `- gone (before_merge): no result: Bazel target ${target} case "TestA/sub"; configuration race; ${detail} The unit tests pass.`
  );
});
