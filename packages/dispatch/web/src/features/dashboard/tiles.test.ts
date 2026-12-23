import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type {
  CheckBlock,
  CheckResult,
  IssueAskRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDetails,
} from "../../api/types";
import { pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import { pageSegmentDoneBg } from "../../theme/shell-classes";
import { checkStanding } from "../issue-page/statement-rules";
import { tileViews } from "./ProgressTiles";
import {
  childrenTile,
  metTile,
  passedTile,
  questionsTile,
  TILE_LIST_STEP,
  type TileIssue,
  tileList,
} from "./tiles";

const READER = "alice";
const FIXTURES = join(import.meta.dir, "fixtures");

function captured<Body>(name: string): Body {
  return JSON.parse(readFileSync(join(FIXTURES, name), "utf8"));
}

const ISSUE: IssueDetails = captured("issue.json");
const COVERAGE: IssueCoverage = captured("coverage.json");
const RESULTS: IssueCheckResults = captured("results.json");
const ASKS: readonly IssueAskRow[] = captured("asks-open.json");

function checkOf(id: string): CheckBlock {
  const found = (RESULTS.checks ?? []).find((check) => check.block_id === id);
  if (found === undefined) throw new Error(`the captured results hold no check ${id}`);
  return found;
}

function resultOf(check: CheckBlock): CheckResult {
  const [result] = check.results ?? [];
  if (result === undefined) throw new Error(`the captured check ${check.block_id} has no result`);
  return result;
}

describe("the four tiles over the captured reads", () => {
  test("Statements met counts each statement every check of whose serves reads Passed, of all statements", () => {
    const tile = metTile(ISSUE, COVERAGE, RESULTS);
    expect(tile.counted.map((statement) => statement.block_id)).toEqual(["r1", "r4"]);
    expect(tile.whole).toBe(4);
  });

  test("Checks passed counts each check checkStanding reads Passed, of all checks", () => {
    const tile = passedTile(RESULTS);
    expect(tile.counted.map((check) => check.block_id)).toEqual(["c1", "c3", "c5"]);
    expect(tile.whole).toBe(5);
  });

  test("Children done counts the done children of all, with the count of each status for the bar", () => {
    const tile = childrenTile(ISSUE);
    expect(tile.counted.map((child) => child.status)).toEqual(["done", "done", "done"]);
    expect(tile.whole).toBe(7);
    expect(tile.statuses).toEqual([
      { count: 1, status: "backlog" },
      { count: 1, status: "todo" },
      { count: 1, status: "in_progress" },
      { count: 1, status: "needs_review" },
      { count: 3, status: "done" },
    ]);
  });

  test("Questions waiting on others counts the open questions whose turn is not the reader's, of all open questions", () => {
    const tile = questionsTile(ASKS, READER);
    expect(tile.counted.map((ask) => ask.question)).toEqual([
      "Which reads does the first load send?",
      "Who reviews the tile words?",
    ]);
    expect(tile.whole).toBe(6);
    expect(questionsTile(ASKS, undefined).counted).toHaveLength(6);
  });
});

test("the children's bar draws a child in review in the progress colour", () => {
  const children = tileViews({
    asks: ASKS,
    coverage: COVERAGE,
    issue: ISSUE,
    results: RESULTS,
    viewer: READER,
  }).find((tile) => tile.key === "children");
  expect(children?.bar).toEqual([
    { className: pageSegmentBg, count: 1 },
    { className: pageSegmentBg, count: 1 },
    { className: pageSegmentProgressBg, count: 1 },
    { className: pageSegmentProgressBg, count: 1 },
    { className: pageSegmentDoneBg, count: 3 },
  ]);
});

test("the passed tile counts the checks that read Passed at the commit the page names", () => {
  const c1 = checkOf("c1");
  const pass = resultOf(c1);
  const failElsewhere: CheckResult = {
    ...pass,
    commit_sha: "e".repeat(40),
    commit_stands: { answer: "other_commit" },
    created_at: "2026-11-25T22:30:00.000001Z",
    id: "6f7e8d9c-0b1a-4c2d-9e8f-7a6b5c4d3e2f",
    verdict: "fail",
  };
  const failedBefore: CheckBlock = {
    ...c1,
    results: [pass, { ...failElsewhere, created_at: "2026-11-25T22:20:00.000001Z" }],
  };
  expect(checkStanding(failedBefore).state).toBe("passed");
  expect(passedTile({ ...RESULTS, checks: [failedBefore] }).counted).toEqual([failedBefore]);
  const passedHere: CheckBlock = { ...c1, results: [failElsewhere, pass] };
  expect(checkStanding(passedHere).state).toBe("passed");
  expect(passedTile({ ...RESULTS, checks: [passedHere] }).counted).toEqual([]);
  const failHere: CheckBlock = {
    ...c1,
    results: [{ ...failElsewhere, commit_stands: pass.commit_stands }, pass],
  };
  expect(checkStanding(failHere).state).toBe("failed");
  expect(passedTile({ ...RESULTS, checks: [failHere] }).counted).toEqual([]);
});

test("the passed tile leaves out a production check after the merge with no deploy of its program, over a pass at its basis", () => {
  const c1 = checkOf("c1");
  const live: CheckBlock = {
    ...c1,
    pass_stands: { answer: "unknown", reason: "no_deploy" },
    subject: "production",
    when: "after_merge",
  };
  expect(checkStanding(live).state).toBe("unmarked");
  expect(passedTile({ ...RESULTS, checks: [live] })).toEqual({ counted: [], whole: 1 });
  const beforeMerge: CheckBlock = { ...c1, subject: "production" };
  expect(passedTile({ ...RESULTS, checks: [beforeMerge] })).toEqual({
    counted: [beforeMerge],
    whole: 1,
  });
});

test("a statement whose two checks passed at different commits is in no Met tile, and its older check in no passed tile", () => {
  const c1 = checkOf("c1");
  const pass = resultOf(c1);
  const olderHead = "e".repeat(40);
  const statement = "dispatch://ACME-1/spec#b-r5";
  const servingR5 = (blockId: string, commit: string, at: string, id: string): CheckBlock => ({
    ...c1,
    block_id: blockId,
    compared_with: [
      ...(c1.compared_with ?? []),
      { commit: olderHead, kind: "pull_request", pull_request: 8 },
    ],
    ref: `dispatch://ACME-1/artifact/verification-md#b-${blockId}`,
    results: [
      {
        ...pass,
        check_block_id: blockId,
        commit_sha: commit,
        commit_stands: { answer: "at_basis" },
        created_at: at,
        id,
      },
    ],
    serves: [statement],
  });
  const c6 = servingR5(
    "c6",
    olderHead,
    "2026-11-25T22:24:59.000001Z",
    "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
  );
  const c7 = servingR5(
    "c7",
    pass.commit_sha,
    "2026-11-25T22:25:00.100001Z",
    "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
  );
  const results: IssueCheckResults = { ...RESULTS, checks: [...(RESULTS.checks ?? []), c6, c7] };
  const coverage: IssueCoverage = {
    ...COVERAGE,
    requirements: [
      ...(COVERAGE.requirements ?? []),
      {
        block_id: "r5",
        checks: 2,
        gaps: [],
        plan_tasks: 0,
        ref: statement,
        text: "The tiles count by one commit.",
      },
    ],
  };

  expect([c6, c7].map((check) => checkStanding(check).state)).toEqual(["passed", "passed"]);
  const met = metTile(ISSUE, coverage, results);
  expect(met.counted.map((requirement) => requirement.block_id)).toEqual(["r1", "r4"]);
  expect(met.whole).toBe(5);
  const passed = passedTile(results);
  expect(passed.counted.map((check) => check.block_id)).toEqual(["c1", "c3", "c5", "c7"]);
  expect(passed.whole).toBe(7);
});

test(`a tile's list draws ${TILE_LIST_STEP} entries at a time and says how many are left`, () => {
  const entries = Array.from({ length: 45 }, (_, index) => index);
  expect(tileList(entries, 1)).toEqual({ left: 25, shown: entries.slice(0, 20) });
  expect(tileList(entries, 2)).toEqual({ left: 5, shown: entries.slice(0, 40) });
  expect(tileList(entries, 3)).toEqual({ left: 0, shown: entries });
  expect(tileList(entries.slice(0, 7), 1)).toEqual({ left: 0, shown: entries.slice(0, 7) });
});

function servesForms(): ReadonlyMap<string, readonly string[]> {
  const forms = new Map<string, string[]>();
  let references: string[] = [];
  for (const line of readFileSync(join(FIXTURES, "serves-forms.txt"), "utf8").split("\n")) {
    const issue = /^# (\S+)$/.exec(line)?.[1];
    if (issue !== undefined) {
      references = [];
      forms.set(issue, references);
      continue;
    }
    const written = /^serves="([^"]*)"$/.exec(line)?.[1];
    if (written !== undefined) references.push(...written.split(/\s+/).filter(Boolean));
  }
  return forms;
}

test("a reference to an ancestor's statement, in the forms real Verification documents write, serves no statement of the issue", () => {
  const forms = servesForms();
  expect([...forms.keys()]).toEqual(["INFRA-5702", "INFRA-1196", "INFRA-4097", "INFRA-1150"]);
  const pass = resultOf(checkOf("c1"));
  for (const [key, references] of forms) {
    const own = references.filter((reference) => reference.startsWith(`dispatch://${key}/spec#b-`));
    const others = references.filter((reference) => !own.includes(reference));
    const issue: TileIssue = { ...ISSUE, key };
    const statements = [...new Set(own.map((reference) => reference.split("#b-")[1] ?? ""))];
    const coverage: IssueCoverage = {
      ...COVERAGE,
      issue: key,
      requirements: statements.map((block_id) => ({
        block_id,
        checks: 1,
        gaps: [],
        plan_tasks: 0,
        ref: `dispatch://${key}/spec#b-${block_id}`,
        text: block_id,
      })),
    };
    const checksServing = (serving: readonly string[]): IssueCheckResults => ({
      ...RESULTS,
      checks: serving.map((reference, index) => ({
        ...checkOf("c1"),
        block_id: `c${index}`,
        results: [pass],
        serves: [reference],
      })),
    });
    expect(
      references.every((reference) => /^dispatch:\/\/[A-Z]+-\d+\/spec#b-/.test(reference))
    ).toBe(true);
    expect(own.length).toBeGreaterThan(0);
    expect(metTile(issue, coverage, checksServing(others)).counted).toEqual([]);
    expect(
      metTile(issue, coverage, checksServing(own)).counted.map((statement) => statement.block_id)
    ).toEqual(statements);
  }
  expect(
    [...forms].filter(([key, references]) =>
      references.some((reference) => !reference.startsWith(`dispatch://${key}/`))
    ).length
  ).toBeGreaterThan(0);
});
