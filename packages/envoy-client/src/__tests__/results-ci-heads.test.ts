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

test("a head with no pass whose pull request merged is named as merged", () => {
  const mergedNewer: CheckBasis = { ...newerHead, merged: true };
  expect(
    block(
      render({
        compared_with: [mergedNewer],
        pass_stands: {
          answer: "no",
          subjects: [{ basis: mergedNewer, answer: "no", reason: "no_result", ci: absentAtNewer }],
        },
        results: [],
      })
    )
  ).toEqual([
    `- gone (before_merge): no result: No CI run named ${run} is on ${newer}, the head of ${repo}#8. The unit tests pass.`,
    "  A pass stands: no, as 0 of 1 heads read yes.",
    `  - #8 (merged) at ${newer} ${learned}: no, as it holds no result.`,
    `    Pull request line: ${line}`,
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

// A check a Bazel target proves (ci_target): Dispatch's `ci` names the target in `run` and
// `target`, never a job, and reads the head's state from the reports CI stored at that commit. A
// job check's words on these lines would name the target as if it were a CI run, and a target the
// run did not select would read as a check with no result.

const target = "//example:checks_test";
const targetCase = "TestA/sub";
const targetResultID = `ci-run:target:9:verification:gone:${repo}:${newer}`;
const jobURL = `https://github.com/${repo}/actions/runs/1/job/9`;
const targetCheck: Partial<CheckBlock> = { ci_check: undefined, ci_target: target };

test("a target's derived result names the Bazel target and its evidence in place of a CI run", () => {
  const job = { job_name: run, job_url: jobURL };
  const rows = [
    { name: "bare", source: target },
    {
      name: "executed",
      ci: { execution: ["executed"], ...job },
      source: `${target}; executed; job ${run}; ${jobURL}`,
    },
    {
      name: "local reuse with case and configuration",
      ci: { test: targetCase, execution: ["reused-local"], ...job },
      check: { ci_test: targetCase, ci_config: "race" },
      source: `${target} case "TestA/sub"; configuration race; reused-local; job ${run}; ${jobURL}`,
    },
    {
      name: "remote reuse with an exact configuration set",
      ci: { test: targetCase, execution: ["reused-remote"], ...job },
      check: { ci_test: targetCase, ci_config: "natslive race" },
      source: `${target} case "TestA/sub"; configuration natslive race; reused-remote; job ${run}; ${jobURL}`,
    },
    {
      name: "mixed execution",
      ci: { execution: ["executed", "reused-remote"], ...job },
      source: `${target}; executed, reused-remote; job ${run}; ${jobURL}`,
    },
  ];
  const lines = rows.map((row) => {
    const rendered = render({
      ...targetCheck,
      ...row.check,
      ci: {
        run: target,
        target,
        state: "pass",
        case: "target_pass",
        detail: `Bazel target ${target} passed at ${newer}.`,
        line: `- Check gone (before_merge): pass at ${newer}, from Bazel target ${target}.`,
        commit: newer,
        repo,
        result: targetResultID,
        ...row.ci,
      },
      pass_stands: { answer: "yes", roles: ["ci"] },
      results: [
        { ...derivedPass, id: `${targetResultID}:older` },
        {
          ...derivedPass,
          id: targetResultID,
          commit_sha: newer,
          commit_stands: { answer: "at_basis", basis: newerHead },
        },
      ],
    });
    return [row.name, block(rendered)[0]];
  });
  expect(lines).toEqual(
    rows.map((row) => [
      row.name,
      `- gone (before_merge): pass at ${newer} by ci (Bazel target ${row.source}), that commit is the head of pull request #8. The unit tests pass.`,
    ])
  );
});

const notSelected: CheckCI = {
  run: target,
  target,
  state: "not_selected",
  case: "target_not_selected",
  detail: `the run at ${newer} did not select ${target}; the merge group's run decides it.`,
  line: `- Check gone (before_merge): not due at ${newer}: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`,
  commit: newer,
  repo,
};

// The server answers yes at such a head, with no result, so the gate passes it.
const notSelectedAtNewer: Partial<CheckBlock> = {
  ...targetCheck,
  ci: notSelected,
  pass_stands: { answer: "yes", subjects: [{ basis: newerHead, answer: "yes", ci: notSelected }] },
  results: [{ ...derivedPass, id: `${targetResultID}:older` }],
};

test("a target the pull request's run did not select is not due at that head, never a pass or no result", () => {
  expect(block(render(notSelectedAtNewer))[0]).toBe(
    `- gone (before_merge): not due at ${newer}: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`
  );
});

test("a head whose target the pull request's run did not select reads not due, never yes", () => {
  expect(block(render(notSelectedAtNewer)).slice(2, 4)).toEqual([
    `  - #8 at ${newer} ${learned}: not due: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`,
    `    Pull request line: ${notSelected.line}`,
  ]);
});

test("a target with no result names its target before the reason, not another head's pass", () => {
  const detail = `target ${target} has no unique terminal pass of case "TestA/sub" in every configured run.`;
  const rendered = render({
    ...targetCheck,
    ci_test: targetCase,
    ci_config: "race",
    ci: {
      run: target,
      target,
      test: targetCase,
      state: "no_result",
      case: "target_no_result",
      detail,
      line: `- Check gone (before_merge): no_result at ${newer}, from Bazel target ${target} case "TestA/sub"; configuration race. ${detail}`,
      commit: newer,
      repo,
    },
    results: [{ ...derivedPass, id: `${targetResultID}:older` }],
  });
  expect(block(rendered)[0]).toBe(
    `- gone (before_merge): no result: Bazel target ${target} case "TestA/sub"; configuration race; target ${target} has no unique terminal pass of case "TestA/sub" in every configured run. The unit tests pass.`
  );
});
