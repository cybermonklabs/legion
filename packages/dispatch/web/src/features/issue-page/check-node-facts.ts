import {
  derivedResult,
  testReportRunWords,
  testReportTestWords,
} from "@legion/contracts/check-results-words";

import type { CheckBlock, CheckResult } from "../../api/types";
import { resultRoleWords, testReportReasonFact } from "./check-facts";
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
  if (reason === "no_pull_request_on_branches") {
    facts.push({ draw: "word", name: "compared_nothing", value: STATE_LINES[reason] });
  }
  if (check.ci !== undefined) {
    facts.push({ draw: "text", name: "ci_check", value: check.ci.run });
    if (derivedResult(check.ci, check.results ?? []) === undefined) {
      facts.push({ draw: "text", name: "ci_unproved", value: check.ci.detail });
    }
  }
  if (check.report !== undefined) {
    const run = testReportRunWords(check.report);
    if (run !== undefined) facts.push({ draw: "text", name: "test_report_run", value: run });
    for (const test of check.report.tests ?? []) {
      facts.push({ draw: "text", name: "test_report_tests", value: testReportTestWords(test) });
    }
    if (check.report.reason !== "") {
      facts.push(testReportReasonFact(check.report.reason));
    }
  }
  facts.push({ draw: "text", name: "negative_control", value: check.negative_control });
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
