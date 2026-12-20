import { afterEach, beforeAll, expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import type { CheckBlock, CheckResult } from "../../api/types";
import { successText } from "../../theme/classes";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  check,
  ciCheck,
  ciResult,
  commit,
  head,
  otherCommit,
  renderTab,
  result,
  verification,
} from "./verification-tab-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

/** The Bazel target the target checks below select. */
const target = "//example:checks_test";

/** The job that reported the deciding target report: GitHub's address of a job names its
 *  workflow run (9001) and its check run (77). */
const jobUrl = "https://github.com/acme/widgets/actions/runs/9001/job/77";

/** A check a Bazel target proves, as the server answers one: `ci_target` names the target, it
 *  carries no `run` of its own, and `ci` is the read of the target's reports at the head
 *  `commit`, a pass unless `ci` says otherwise. */
function targetCheck(
  blockId: string,
  ci: Partial<NonNullable<CheckBlock["ci"]>>,
  results: CheckResult[],
  overrides: Partial<CheckBlock> = {}
) {
  return check(blockId, results, {
    ci: {
      case: "target_pass",
      commit,
      detail: "The target passed from its Bazel records.",
      line: "",
      run: target,
      state: "pass",
      target,
      ...ci,
    },
    ci_target: target,
    pass_stands: { answer: "yes", roles: ["ci"] },
    run: "",
    ...overrides,
  });
}

/** The label a fact of a check draws beside its value. */
function factLabel(value: HTMLElement): string | null | undefined {
  return value.previousElementSibling?.textContent;
}

// A target check names its target under "Bazel target", in place of a CI job's name under "CI
// check": the case, the configuration the check names, how CI got the records, and the job that
// reported, whose address names its run and check run. The control: a job check keeps its label.
test("target checks name their Bazel target, its case, configuration, execution kinds and job", async () => {
  const executions = [
    ["executed"],
    ["reused-local"],
    ["reused-remote"],
    ["executed", "reused-remote"],
  ];
  const { getIssueResults, view } = renderTab(verification, [
    ...executions.map((execution, index) =>
      targetCheck(
        `target-${index}`,
        {
          check_run_id: 77,
          execution,
          job_name: "unit-tests / test",
          job_url: jobUrl,
          result: `ci-run:target:${index}`,
          run_id: 9001,
          test: "TestA/sub",
        },
        [result({ id: `ci-run:target:${index}`, role: "ci" })],
        { ci_config: "natslive race", ci_test: "TestA/sub" }
      )
    ),
    ciCheck("c-job", { case: "success", detail: "", line: "", run: "contracts", state: "pass" }, [
      ciResult(),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const cards = await screen.findAllByTestId("verification-check");
  for (const [index, execution] of executions.entries()) {
    const card = within(cards[index] as HTMLElement);
    const fact = card.getByTestId("verification-check-ci");
    expect(factLabel(fact)).toBe("Bazel target");
    expect(fact.textContent).toBe(
      `${target} case "TestA/sub"; configuration natslive race; ${execution.join(", ")}; job unit-tests / test; ${jobUrl}`
    );
    expect(within(fact).getByRole("link", { name: jobUrl }).getAttribute("href")).toBe(jobUrl);
    expect(card.queryByTestId("verification-check-ci-unproved")).toBeNull();
  }
  const job = within(cards[executions.length] as HTMLElement).getByTestId("verification-check-ci");
  expect(factLabel(job)).toBe("CI check");
  expect(job.textContent).toBe("contracts");
});

test("an unproved target shows the current head's reason beside an older target pass", async () => {
  const detail = "selected target has no report at the current head";
  const older = result({
    commit_sha: otherCommit,
    id: "ci-run:target:older",
    observed: "The older head's target passed.",
    role: "ci",
  });
  const { getIssueResults, view } = renderTab(verification, [
    targetCheck(
      "target",
      { case: "target_no_result", detail, state: "no_result", test: "TestA/sub" },
      [older],
      { ci_test: "TestA/sub", pass_stands: { answer: "no" } }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const card = within(await screen.findByTestId("verification-check"));
  expect(card.getByTestId("verification-check-ci").textContent).toBe(`${target} case "TestA/sub"`);
  expect(card.getByTestId("verification-check-ci-unproved").textContent).toBe(detail);
  expect(card.getByTestId("verification-result-commit").textContent).toBe(otherCommit);
});

// A target the pull request's run did not select is not due at that head: the server answers yes
// there with no result, and the merge group's run decides it. Catches: the pill reading "A pass
// stands" in the pass colour, and the head's row reading "yes.", for a target no run tested. The
// control: a target that passed at the head reads "A pass stands" in that colour.
test("a target the pull request's run did not select reads Not due at this head, never a pass", async () => {
  const notSelected = {
    case: "target_not_selected",
    detail: `the run at ${commit} did not select ${target}; the merge group's run decides it.`,
    line: `- Check c-not-due (before_merge): not due at ${commit}: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`,
    state: "not_selected",
  } as const;
  const notDue = targetCheck("c-not-due", notSelected, []);
  notDue.pass_stands = {
    answer: "yes",
    subjects: [{ answer: "yes", basis: head, ci: notDue.ci }],
  };
  const { getIssueResults, view } = renderTab(verification, [
    notDue,
    targetCheck("c-passed", { result: "ci-run:target:77" }, [
      result({ id: "ci-run:target:77", role: "ci" }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const [notDueCard, passedCard] = (await screen.findAllByTestId("verification-check")).map(
    (card) => within(card)
  );
  if (notDueCard === undefined || passedCard === undefined) {
    throw new Error("Expected both target checks to render");
  }
  const pill = notDueCard.getByTestId("verification-check-pass-stands");
  expect(pill.textContent).toBe("Not due at this head");
  expect(pill.className).toContain(textMutedOnSurfaceMuted);
  expect(pill.className).not.toContain(successText);
  expect(notDueCard.getByTestId("verification-check-head").textContent).toBe(
    `#7 at ${commit}: not due: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`
  );
  const fact = notDueCard.getByTestId("verification-check-ci");
  expect(factLabel(fact)).toBe("Bazel target");
  expect(fact.textContent).toBe(target);
  expect(notDueCard.getByTestId("verification-check-ci-unproved").textContent).toBe(
    notSelected.detail
  );

  const passedPill = passedCard.getByTestId("verification-check-pass-stands");
  expect(passedPill.textContent).toBe("A pass stands");
  expect(passedPill.className).toContain(successText);
});

test("a not-due head does not hide another head without a result", async () => {
  const notDue = targetCheck(
    "c-multiple-heads",
    { case: "target_not_selected", state: "not_selected" },
    []
  );
  if (notDue.ci === undefined) throw new Error("Expected the first head's CI read");
  notDue.pass_stands = {
    answer: "no",
    subjects: [
      { answer: "yes", basis: head, ci: notDue.ci },
      {
        answer: "no",
        reason: "no_result",
        basis: { kind: "pull_request", pull_request: 8, commit: otherCommit },
        ci: { ...notDue.ci, case: "target_no_result", state: "no_result", commit: otherCommit },
      },
    ],
  };
  const { getIssueResults, view } = renderTab(verification, [notDue]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  expect((await screen.findByTestId("verification-check-pass-stands")).textContent).toBe(
    "No pass stands"
  );
});

// A job's page is what CI's report names, so the tab follows it only as an http or https address
// (`safeExternalHref`): any other, a `javascript:` URL among them, shows as its text and no link.
// The control: the first target row's https page is a link.
test("a job page that is no http or https address shows as its text, never as a link", async () => {
  const unsafe = "javascript:alert(1)";
  const { getIssueResults, view } = renderTab(verification, [
    targetCheck(
      "target",
      { job_name: "unit-tests / test", job_url: unsafe, result: "ci-run:target:1" },
      [result({ id: "ci-run:target:1", role: "ci" })]
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const card = within(await screen.findByTestId("verification-check"));
  const fact = card.getByTestId("verification-check-ci");
  expect(fact.textContent).toBe(`${target}; job unit-tests / test; ${unsafe}`);
  expect(within(fact).queryByRole("link")).toBeNull();
});
