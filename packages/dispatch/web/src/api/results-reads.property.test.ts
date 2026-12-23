import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { metTile, passedTile, type TileIssue } from "../features/dashboard/tiles";
import { checkStanding, namedCommit, stateAtCommit } from "../features/issue-page/statement-rules";
import { check, result } from "../features/issue-page/verification-filter/verification-fixtures";
import type { CheckBlock, IssueCheckResults, IssueCoverage } from "./types";

// The seed, row flags and expected masks come from the Go API's
// TestResultsStandingPropertyFixture. Do not implement the selection here:
// this test uses the rows the server's production projection actually kept.
const masks = Buffer.from(
  readFileSync(new URL("./results-reads-masks.txt", import.meta.url), "utf8").trim(),
  "base64"
);
const issue: TileIssue = {
  key: "CORE-1",
  primary_artifact_id: "spec-1",
  artifacts: [
    {
      id: "spec-1",
      issue_key: "CORE-1",
      project: "CORE",
      kind: "doc",
      slug: "spec",
      name: "spec.md",
      ref_key: "CORE-1/spec",
      primary: true,
      session_id: null,
      created_at: "2000-01-01T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      versions: [],
    },
  ],
};
const coverage = {
  gaps: [],
  has_plan: true,
  issue: issue.key,
  spec_artifact_id: "spec-1",
  requirements: Array.from({ length: 3 }, (_, index) => ({
    block_id: `r${index}`,
    ref: `dispatch://${issue.key}/spec#b-r${index}`,
    text: "It works.",
    checks: 1,
    plan_tasks: 1,
    gaps: [],
  })),
} satisfies IssueCoverage;

function testStates(checks: CheckBlock[]) {
  const answer: IssueCheckResults = { checks, issue: issue.key, verification_artifact_id: "v" };
  const commit = namedCommit(checks);
  const standings = checks.map(checkStanding);
  const met = metTile(issue, coverage, answer);
  const passed = passedTile(answer);
  return {
    atCommit: standings.map((standing) => stateAtCommit(standing, commit)),
    commit,
    met: { counted: met.counted.map((row) => row.block_id), whole: met.whole },
    passed: { counted: passed.counted.map((row) => row.block_id), whole: passed.whole },
    standing: standings.map(({ state, stands }) => [state, stands?.id]),
  };
}

test("the Go standing response preserves the states and tiles for 1000 generated histories", () => {
  expect(masks.length).toBe(3000);
  let seed = 0xb917c4;
  const next = () => {
    seed = (Math.imul(1_664_525, seed) + 1_013_904_223) >>> 0;
    return seed >>> 8;
  };
  let reduced = 0;
  let newestDiffers = 0;
  let markedStatements = 0;
  for (let sample = 0; sample < 1000; sample++) {
    const checks = Array.from({ length: 3 }, (_, index) => {
      const rows = Array.from({ length: 8 }, (_, row) => {
        const bits = next();
        return result({
          check_words_moved: (bits & 4) !== 0,
          commit_sha: (bits & 16) !== 0 ? String((bits >>> 6) & 3) : "",
          commit_stands: { answer: (bits & 32) !== 0 ? "at_basis" : "other_commit" },
          created_at: new Date((8 - row) * 1000).toISOString(),
          id: String(row),
          not_counted: (bits & 2) !== 0 ? "other_deploy" : "",
          ...((bits & 8) === 0
            ? {}
            : {
                retracted: {
                  actor: { id: "tester", kind: "session" },
                  created_at: "2000-01-01T00:00:00Z",
                  reason: "The run did not prove the check.",
                },
              }),
          verdict: (bits & 1) !== 0 ? "fail" : "pass",
        });
      });
      const named = String(next() & 7);
      const answer = (["no", "yes", "unknown"] as const)[(sample + index) % 3] ?? "unknown";
      return check({
        block_id: `c${index}`,
        pass_stands: { answer, results: [named] },
        results: rows,
        serves: [`dispatch://${issue.key}/spec#b-r${index}`],
        subject: sample % 2 === 0 ? "production" : "code",
        when: index === 0 ? "after_merge" : "before_merge",
      });
    });
    const whole = testStates(checks);
    markedStatements += whole.met.counted.length;
    const kept = checks.map((block, index) => {
      const mask = masks[sample * 3 + index] ?? 0;
      const results = (block.results ?? []).filter((_, row) => (mask & (1 << row)) !== 0);
      if (results.length < 8) reduced++;
      return { ...block, results };
    });
    expect(testStates(kept)).toEqual(whole);
    const newest = checks.map((block) => ({
      ...block,
      results: (block.results ?? []).slice(0, 1),
    }));
    if (JSON.stringify(testStates(newest)) !== JSON.stringify(whole)) newestDiffers++;
  }
  expect(reduced).toBeGreaterThan(0);
  expect(newestDiffers).toBeGreaterThan(0);
  expect(markedStatements).toBeGreaterThan(0);
});
