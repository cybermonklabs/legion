import { expect, test } from "bun:test";

import { issueTree } from "../decisions-filter/decisions-fixtures";
import { SPEC_WORDS, VERIFICATION_WORDS } from "../page-words";
import { check, checkNode, result } from "../verification-filter/verification-fixtures";
import { type ChecksPart, checksWords, statementChecks } from "./spec-checks";
import { statement } from "./spec-fixtures";

/**
 * What a statement's checks' link in the Spec view counts (dispatch://INFRA-6968's design part
 * 5.2): every check the coverage read counts for it, how many of them its child issues hold, and
 * how many of the issue's own failed, read over trees built as the page's tree places the issue's
 * own checks under each statement they serve.
 */

const PASSED = check({ block_id: "c1", results: [result({ id: "p1" })] });
const FAILED = check({
  block_id: "c2",
  pass_stands: { answer: "no" },
  results: [result({ id: "f1", verdict: "fail" })],
});

/** The words of a link, as one line. */
function wordsOf(parts: readonly ChecksPart[]): string {
  return parts.map((part) => part.words).join("");
}

// The coverage read counts a child issue's check of a statement beside the issue's own, and
// names no child: the children's are the count less the issue's own under the statement.
test("a statement's checks count every check, those of its child issues, and the issue's own that failed", () => {
  const counted = statementChecks(
    issueTree([
      statement("r1", {
        children: [checkNode(PASSED), checkNode(FAILED)],
        counts: { checks: 143, planTasks: 0 },
      }),
      statement("r2", { children: [checkNode(PASSED)], counts: { checks: 1, planTasks: 0 } }),
      statement("r3", { counts: { checks: 0, planTasks: 0 } }),
    ])
  );
  expect(counted.get("spec#b-r1")).toEqual({ all: 143, children: 141, failed: 1 });
  expect(counted.get("spec#b-r2")).toEqual({ all: 1, children: 0, failed: 0 });
  expect(counted.get("spec#b-r3")).toEqual({ all: 0, children: 0, failed: 0 });
});

// A coverage count below the issue's own checks, as reads that answered at different moments
// can give, counts no child issue's check below none.
test("a statement whose own checks outnumber its coverage count holds no check of a child issue", () => {
  const counted = statementChecks(
    issueTree([
      statement("r1", {
        children: [checkNode(PASSED), checkNode(FAILED)],
        counts: { checks: 1, planTasks: 0 },
      }),
    ])
  );
  expect(counted.get("spec#b-r1")?.children).toBe(0);
});

// The design's words: "18 checks (17 in child issues) · 1 failed", each part only where it holds
// a count; before the reads are held, the link counts every check alone.
test("the link's words name each set that holds a check, and every check alone before the reads are held", () => {
  const checks = { all: 143, children: 83, failed: 1 };
  expect(wordsOf(checksWords(checks, true))).toBe(
    `143 ${VERIFICATION_WORDS.check_many} (83 ${SPEC_WORDS.in_child_issues}) · 1 ${SPEC_WORDS.failed}`
  );
  expect(wordsOf(checksWords(checks, false))).toBe(`143 ${VERIFICATION_WORDS.check_many}`);
  expect(wordsOf(checksWords({ all: 1, children: 0, failed: 0 }, true))).toBe(
    `1 ${VERIFICATION_WORDS.check_one}`
  );
  expect(wordsOf(checksWords({ all: 60, children: 0, failed: 2 }, true))).toBe(
    `60 ${VERIFICATION_WORDS.check_many} · 2 ${SPEC_WORDS.failed}`
  );
  // Each count is a count, and every other part the page's own words.
  expect(
    checksWords(checks, true)
      .filter((part) => part.count)
      .map((part) => part.words)
  ).toEqual(["143", "83", "1"]);
});
