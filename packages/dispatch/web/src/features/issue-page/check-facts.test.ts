import { expect, test } from "bun:test";

import type { CheckBlock, CheckReport, CheckResult } from "@legion/contracts";
import { shortCommit } from "../../lib/commits";
import { checkFacts, resultFacts } from "./check-node-facts";
import { nodeFactLabel, RESULT_STANDS_WORDS, STATE_LINES } from "./page-words";

const RESULT_COMMIT = "c".repeat(40);

function recorded(extra: Partial<CheckResult> = {}): CheckResult {
  return {
    actor: { id: "tester", kind: "session" },
    check_artifact_id: "artifact-verification",
    check_block_id: "c1",
    check_issue_key: "CORE-1",
    check_sha256: "sum",
    check_version: 1,
    check_words_moved: false,
    commit_sha: RESULT_COMMIT,
    commit_stands: { answer: "at_basis" },
    created_at: "2026-11-05T00:00:00Z",
    excluded: 0,
    failed: 0,
    id: "result-1",
    issue_key: "CORE-1",
    negative_control: "Break it and the run fails.",
    observed: "41 passed",
    role: "tester",
    run: "bun test web/src",
    screenshots: [],
    session: "session-1",
    skipped: 0,
    surface: "cli",
    verdict: "pass",
    ...extra,
  };
}

function standsWord(result: CheckResult): string | undefined {
  return resultFacts(result).find((fact) => fact.name === "stands")?.value;
}

test("a result at the commit its check compares with reads as up to date", () => {
  expect(standsWord(recorded())).toBe(RESULT_STANDS_WORDS.at_basis);
  expect(RESULT_STANDS_WORDS.at_basis).toBe("Up to date");
});

test("a result the work has moved past reads as out of date", () => {
  expect(standsWord(recorded({ commit_stands: { answer: "other_commit" } }))).toBe(
    RESULT_STANDS_WORDS.other_commit
  );
  expect(RESULT_STANDS_WORDS.other_commit).toBe("Out of date");
});

test("a result under a check whose words moved since does not read as up to date", () => {
  expect(standsWord(recorded({ check_words_moved: true }))).toBe("Out of date");
  expect(
    standsWord(recorded({ check_words_moved: true, commit_stands: { answer: "unknown" } }))
  ).toBe("Out of date");
});

test("a result at its basis that the server counts for nothing does not read as up to date", () => {
  const notCounted =
    "it names a commit that the current deploy of the program this check reads does not run";
  expect(standsWord(recorded({ not_counted: notCounted }))).toBe("Out of date");
  expect(standsWord(recorded())).toBe("Up to date");
});

test("a result whose commit Dispatch could not place draws no word for where it stands", () => {
  expect(standsWord(recorded({ commit_stands: { answer: "unknown" } }))).toBeUndefined();
  expect(standsWord(recorded({ commit_stands: undefined }))).toBeUndefined();
});

test("a result that counts for nothing says why, and one that counts says nothing of it", () => {
  const reason = "it was recorded before the current deploy of the program this check reads";
  const facts = resultFacts(recorded({ not_counted: reason }));
  expect(facts.map((fact) => fact.name).slice(0, 3)).toEqual(["verdict", "stands", "not_counted"]);
  expect(facts.find((fact) => fact.name === "not_counted")?.value).toBe(reason);
  expect(nodeFactLabel("not_counted")).toBe("counts for nothing");
  for (const counted of [recorded(), recorded({ not_counted: "" })]) {
    expect(resultFacts(counted).some((fact) => fact.name === "not_counted")).toBe(false);
  }
});

test("a result whose session held no role draws that in words", () => {
  const role = (result: CheckResult) =>
    resultFacts(result).find((fact) => fact.name === "role")?.value;
  expect(role(recorded())).toBe("tester");
  expect(role(recorded({ role: "" }))).toBe("no role of this issue");
  expect(role(recorded({ role: "", issue_key: "CORE-2" }))).toBe("no role of CORE-2");
});

function check(extra: Partial<CheckBlock> = {}): CheckBlock {
  return {
    artifact_id: "artifact-verification",
    block_id: "c-ci",
    compared_with: [],
    issue_key: "CORE-1",
    negative_control: "Break the list and the run fails.",
    pass_stands: { answer: "no" },
    ref: "dispatch://CORE-1/artifact/verification-md#b-c-ci",
    results: [],
    run: "bun test web/src",
    sha256: "sum",
    surface: "cli",
    text: "Every check of the document is listed.",
    version: 1,
    when: "before_merge",
    ...extra,
  };
}

function ciRead(extra: Partial<NonNullable<CheckBlock["ci"]>> = {}): NonNullable<CheckBlock["ci"]> {
  return {
    case: "success",
    detail: `CI run contracts concluded success at ${RESULT_COMMIT}, the head of acme/widgets#7.`,
    line: `- Check c-ci (before_merge): pass at ${RESULT_COMMIT}, from CI run contracts. Check c-ci`,
    run: "contracts",
    state: "pass",
    ...extra,
  };
}

function factsByName(block: CheckBlock): Record<string, string> {
  return Object.fromEntries(checkFacts(block).map((fact) => [fact.name, fact.value]));
}

test("check facts name the branches and say when none has a pull request of the issue", () => {
  const facts = factsByName(
    check({
      branches: ["legion/ACME-1-p1", "legion/ACME-1-p2"],
      compared_nothing: "no_pull_request_on_branches",
      pass_stands: { answer: "no", reason: "no_pull_request_on_branches" },
    })
  );
  expect(facts.branches).toBe("legion/ACME-1-p1, legion/ACME-1-p2");
  expect(facts.compared_nothing).toBe(STATE_LINES.no_pull_request_on_branches);
  expect(factsByName(check()).branches).toBeUndefined();
});

test("check facts say Dispatch has no GitHub reader where it compared nothing for that, and nothing more where a read failed", () => {
  const noReader = factsByName(
    check({
      when: "default_branch",
      compared_nothing: "no_github_reader",
      pass_stands: { answer: "unknown", reason: "read_failed" },
    })
  );
  expect(noReader.compared_nothing).toBe(
    "Dispatch has no GitHub reader configured, so it read no repository."
  );
  const failedRead = factsByName(
    check({
      when: "default_branch",
      compared_nothing: "read_failed",
      pass_stands: { answer: "unknown", reason: "read_failed" },
    })
  );
  expect(failedRead.compared_nothing).toBeUndefined();
});

test("a check CI proves names the CI run that proves it", () => {
  const derived = recorded({ id: "ci-run:9001", role: "ci", run: "contracts" });
  const facts = factsByName(
    check({ ci: ciRead(), ci_check: "contracts", results: [derived], run: "" })
  );
  expect(facts.ci_check).toBe("contracts");
  expect(nodeFactLabel("ci_check")).toBe("CI check");
  expect(facts.ci_unproved).toBeUndefined();
  expect(Object.keys(facts)).toEqual(["when", "surface", "run", "ci_check", "negative_control"]);
});

test("a check CI proves with no result says why its run proved nothing", () => {
  const detail = `CI run contracts concluded skipped at ${RESULT_COMMIT}, the head of acme/widgets#7, which proves nothing.`;
  const facts = factsByName(
    check({
      ci: ciRead({ case: "skipped", detail, state: "no_result" }),
      ci_check: "contracts",
      run: "",
    })
  );
  expect(facts.ci_check).toBe("contracts");
  expect(facts.ci_unproved).toBe(detail);
  expect(nodeFactLabel("ci_unproved")).toBe("why no result");
});

const OTHER_HEAD = "d".repeat(40);

test("a check CI proves whose read derived nothing says why, whatever other result it holds", () => {
  const detail = `CI run contracts is in_progress at ${RESULT_COMMIT}, the head of acme/widgets#8, and has not concluded.`;
  const unproved = ciRead({
    case: "not_completed",
    commit: RESULT_COMMIT,
    detail,
    repo: "acme/widgets",
    state: "no_result",
  });
  const atOtherHead = recorded({
    commit_sha: OTHER_HEAD,
    id: "ci-run:701",
    role: "ci",
    run: "contracts",
  });
  const unprovedFacts = factsByName(
    check({ ci: unproved, ci_check: "contracts", results: [atOtherHead], run: "" })
  );
  expect(unprovedFacts.ci_unproved).toBe(detail);

  const derived = recorded({ id: "ci-run:802", role: "ci", run: "contracts" });
  const proved = ciRead({ commit: RESULT_COMMIT, repo: "acme/widgets", result: "ci-run:802" });
  const facts = factsByName(
    check({
      ci: proved,
      ci_check: "contracts",
      results: [atOtherHead, derived],
      run: "",
    })
  );
  expect(facts.ci_unproved).toBeUndefined();
});

test("a check the server gives no ci draws no CI fact", () => {
  for (const block of [
    check({ ci_check: "contracts", results: [recorded()], run: "" }),
    check({ ci_check: "contracts", run: "" }),
  ]) {
    expect(Object.keys(factsByName(block))).toEqual(["when", "surface", "run", "negative_control"]);
  }
});

const RUN_URL = "https://github.com/acme/widgets/actions/runs/9001/attempts/2";

test("a check its test reports decide names the run attempt, the workflow, the tested commit and each test with its outcome", () => {
  const report: CheckReport = {
    commit: RESULT_COMMIT,
    missing_tests: ["//web:missing_test"],
    pull_request: 7,
    reason: "at least one declaring test failed",
    run_attempt: 2,
    run_id: 9001,
    run_kind: "pull_request",
    run_url: RUN_URL,
    state: "fail",
    tested_commit: RESULT_COMMIT,
    tests: [
      { freshness: "fresh", outcome: "pass", revision: 1, test_id: "//web:passing_test" },
      { freshness: "stale", outcome: "fail", revision: 0, test_id: "//web:failing_test" },
      { freshness: "fresh", outcome: "not_run", revision: 1, test_id: "//web:unrun_test" },
    ],
    workflow: "CI",
  };
  const facts = checkFacts(check({ report }));

  expect(facts.slice(3, -1).map((fact) => [fact.name, fact.value])).toEqual([
    ["report_run", "9001"],
    ["report_attempt", "2"],
    ["workflow", "CI"],
    ["tested_commit", shortCommit(RESULT_COMMIT)],
    ["test_pass", "//web:passing_test"],
    ["test_fail", "//web:failing_test"],
    ["test_not_run", "//web:unrun_test"],
    ["stale_tests", "//web:failing_test"],
    ["missing_tests", "//web:missing_test"],
    ["report_reason", "at least one declaring test failed"],
  ]);
  expect(facts.find((fact) => fact.name === "report_run")?.href).toBe(RUN_URL);
  expect(facts.filter((fact) => fact.href !== undefined)).toHaveLength(1);
  expect(facts.at(-1)?.name).toBe("negative_control");
  const labelled = ["report_run", "report_attempt", "test_fail", "missing_tests"];
  expect(labelled.map(nodeFactLabel)).toEqual([
    "test run",
    "attempt",
    "failing test",
    "tests missing from the report",
  ]);
});

test("a check no test report declares yet names its declaring tests as missing, and no run", () => {
  const facts = factsByName(
    check({
      report: {
        commit: RESULT_COMMIT,
        missing_tests: ["//web:a_test", "//web:b_test"],
        pull_request: 7,
        reason: "no report in this basis declares the check",
        state: "none",
        tests: [],
      },
    })
  );

  expect(Object.keys(facts)).toEqual([
    "when",
    "surface",
    "run",
    "missing_tests",
    "report_reason",
    "negative_control",
  ]);
  expect(facts.missing_tests).toBe("//web:a_test, //web:b_test");
});
