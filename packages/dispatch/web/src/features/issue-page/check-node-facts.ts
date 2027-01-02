import type { CheckBlock, CheckReport, CheckReportTest, CheckResult } from "@legion/contracts";
import { derivedResult } from "@legion/contracts/check-results-words";
import { shortCommit } from "../../lib/commits";
import { resultRoleWords } from "./check-facts";
import type { NodeFact } from "./issue-tree";
import {
  CHECK_WHEN_WORDS,
  NODE_STATE_WORDS,
  RESULT_STANDS_WORDS,
  RESULT_VERDICT_WORDS,
  STATE_LINES,
} from "./page-words";
import { speaksForTheCheckNow } from "./statement-rules";

export function checkFacts(check: CheckBlock): NodeFact[] {
  const when: Readonly<Record<string, string>> = CHECK_WHEN_WORDS;
  const facts: NodeFact[] = [
    { draw: "word", name: "when", value: when[check.when] ?? "" },
    { draw: "text", name: "surface", value: check.surface },
    { draw: "command", name: "run", value: check.run },
  ];
  if (check.branches?.length) {
    facts.push({ draw: "text", name: "branches", value: check.branches.join(", ") });
  }
  const reason = check.compared_nothing;
  if (reason === "no_pull_request_on_branches" || reason === "no_github_reader") {
    facts.push({ draw: "word", name: "compared_nothing", value: STATE_LINES[reason] });
  }
  if (check.ci !== undefined) {
    facts.push({ draw: "text", name: "ci_check", value: check.ci.run });
    if (derivedResult(check.ci, check.results ?? []) === undefined) {
      facts.push({ draw: "text", name: "ci_unproved", value: check.ci.detail });
    }
  }
  if (check.report !== undefined) facts.push(...reportFacts(check.report));
  facts.push({ draw: "text", name: "negative_control", value: check.negative_control });
  return facts;
}

const TEST_OUTCOME_FACTS = {
  fail: "test_fail",
  not_run: "test_not_run",
  pass: "test_pass",
} as const satisfies Record<CheckReportTest["outcome"], string>;

/** What decided a check CI's test reports decide: the run attempt that reported, linked, the
 *  workflow that ran it, the commit it tested, each declaring test with its outcome, the tests
 *  the report does not hold, and why a report that does not pass does not. */
function reportFacts(report: CheckReport): NodeFact[] {
  const facts: NodeFact[] = [];
  if ((report.run_id ?? 0) !== 0) {
    const href = report.run_url ?? "";
    facts.push({
      draw: "text",
      name: "report_run",
      value: String(report.run_id),
      ...(href === "" ? {} : { href }),
    });
  }
  if ((report.run_attempt ?? 0) !== 0) {
    facts.push({ draw: "text", name: "report_attempt", value: String(report.run_attempt) });
  }
  const workflow = report.workflow ?? "";
  if (workflow !== "") facts.push({ draw: "text", name: "workflow", value: workflow });
  const tested = report.tested_commit ?? "";
  if (tested !== "") {
    facts.push({ draw: "text", name: "tested_commit", value: shortCommit(tested) });
  }
  const tests = report.tests ?? [];
  for (const test of tests) {
    facts.push({ draw: "text", name: TEST_OUTCOME_FACTS[test.outcome], value: test.test_id });
  }
  const stale = tests.filter((test) => test.freshness === "stale").map((test) => test.test_id);
  if (stale.length > 0) {
    facts.push({ draw: "text", name: "stale_tests", value: stale.join(", ") });
  }
  const missing = report.missing_tests ?? [];
  if (missing.length > 0) {
    facts.push({ draw: "text", name: "missing_tests", value: missing.join(", ") });
  }
  const reason = report.reason ?? "";
  if (report.state !== "pass" && reason !== "") {
    facts.push({ draw: "text", name: "report_reason", value: reason });
  }
  return facts;
}

export function resultFacts(result: CheckResult): NodeFact[] {
  const stands = !speaksForTheCheckNow(result)
    ? NODE_STATE_WORDS.check.older
    : result.commit_stands === undefined
      ? undefined
      : RESULT_STANDS_WORDS[result.commit_stands.answer];
  const verdicts: Readonly<Record<string, string>> = RESULT_VERDICT_WORDS;
  const facts: NodeFact[] = [
    { draw: "word", name: "verdict", value: verdicts[result.verdict] ?? result.verdict },
  ];
  if (stands !== undefined) facts.push({ draw: "word", name: "stands", value: stands });
  const notCounted = result.not_counted ?? "";
  if (notCounted !== "") facts.push({ draw: "text", name: "not_counted", value: notCounted });
  facts.push({ draw: "text", name: "role", value: resultRoleWords(result) });
  if (result.surface !== "") facts.push({ draw: "text", name: "surface", value: result.surface });
  if (result.run !== "") facts.push({ draw: "command", name: "run", value: result.run });
  for (const [name, value] of [
    ["commit", result.commit_sha],
    ["negative_control", result.negative_control],
  ] as const) {
    if (value !== "") facts.push({ draw: "text", name, value });
  }
  for (const [name, count] of [
    ["failed", result.failed],
    ["skipped", result.skipped],
    ["excluded", result.excluded],
  ] as const) {
    if (count > 0) facts.push({ draw: "text", name, value: String(count) });
  }
  for (const screenshot of result.screenshots ?? []) {
    facts.push({ draw: "picture", name: "screenshot", value: screenshot });
  }
  return facts;
}
