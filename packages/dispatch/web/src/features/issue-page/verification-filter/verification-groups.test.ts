import { expect, test } from "bun:test";

import type { CheckBlock } from "../../../api/types";
import type { TreeNode } from "../issue-tree";
import { type StatementReading, verificationReading } from "./statement-state";
import { check, checkNode, result, statementNode, verificationView } from "./verification-fixtures";
import { type DrawnGroup, drawnGroups, GROUP_PAGE } from "./verification-groups";
import { NO_STATEMENT_GROUP } from "./verification-index";
import { narrowedStatements } from "./verification-states";

/**
 * The Verification view's groups (design part 5.3): a check stands whole under the first of its
 * statements whose group draws it and as one line under each other, a group draws 50 checks and
 * leaves the rest behind its control, and the checks that serve no statement are the last group.
 * Read from the reading the view draws, over trees built as the tree places a check under each
 * statement it serves.
 */

/** A check whose one result passed at the commit the page names. */
function passing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "yes" },
    results: [result({ check_block_id: blockId, id: `result-${blockId}` })],
  });
}

/** A check whose one result failed there. */
function failing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "no" },
    results: [
      result({ check_block_id: blockId, failed: 1, id: `result-${blockId}`, verdict: "fail" }),
    ],
  });
}

/** The reading of the view over `under`. */
function readingOf(under: readonly TreeNode[], checks: readonly CheckBlock[]) {
  return verificationReading({ checks, view: verificationView(under) });
}

/** Each group as a reader meets it: its id, each check it draws by its node id with the
 *  statement it stands whole under where it draws it as one line, and how many are left. */
function shapeOf(groups: readonly DrawnGroup<StatementReading>[]) {
  return groups.map((group) => ({
    entries: group.entries.map(({ check, drawnUnder }) =>
      drawnUnder === undefined ? check.node.id : `${check.node.id} drawn under ${drawnUnder.id}`
    ),
    id: group.id,
    left: group.left,
  }));
}

const NONE: ReadonlySet<string> = new Set();
const NO_PAGES: ReadonlyMap<string, number> = new Map();

test("a check that serves two statements stands whole under the first and as one line under the second", () => {
  const shared = passing("c-shared");
  const own = passing("c-own");
  const first = statementNode("r1", "The page draws the checks.", [checkNode(shared)]);
  const second = statementNode("r2", "The page draws the one check.", [
    checkNode(own),
    checkNode(shared),
  ]);
  const reading = readingOf([first, second], [shared, own]);
  const groups = drawnGroups({
    loose: reading.loose,
    named: NONE,
    pages: NO_PAGES,
    statements: reading.statements,
  });
  const sharedId = checkNode(shared).id;
  expect(shapeOf(groups)).toEqual([
    { entries: [sharedId], id: first.id, left: 0 },
    { entries: [checkNode(own).id, `${sharedId} drawn under ${first.id}`], id: second.id, left: 0 },
  ]);
});

// The first statement the page draws, after the Filter's state: where the state leaves out the
// first of its statements, the check stands whole under the next one that is drawn.
test("a check whose first statement the Filter's state leaves out stands whole under the next one drawn", () => {
  const shared = passing("c-shared");
  const broken = failing("c-broken");
  const first = statementNode("r1", "One check of this one failed.", [
    checkNode(broken),
    checkNode(shared),
  ]);
  const second = statementNode("r2", "Every check of this one passed.", [checkNode(shared)]);
  const reading = readingOf([first, second], [shared, broken]);
  const groups = drawnGroups({
    loose: [],
    named: NONE,
    pages: NO_PAGES,
    statements: narrowedStatements(reading.statements, "met"),
  });
  expect(shapeOf(groups)).toEqual([{ entries: [checkNode(shared).id], id: second.id, left: 0 }]);
});

// A group of more than 50 checks draws 50 and leaves the rest behind its control; a press draws
// the next 50. A check behind the first statement's page is not drawn there, so it stands whole
// under the next statement that draws it, and once its page is drawn, whole under the first.
test("a group draws 50 checks and the rest behind its control, and a check stands whole where its page is drawn", () => {
  const many = Array.from({ length: 60 }, (_unused, at) => passing(`c-${at + 1}`));
  const last = many.at(-1) as CheckBlock;
  const first = statementNode("r1", "Sixty checks serve this one.", many.map(checkNode));
  const second = statementNode("r2", "The last of them serves this one too.", [checkNode(last)]);
  const reading = readingOf([first, second], many);
  const lastId = checkNode(last).id;
  const at = (pages: ReadonlyMap<string, number>) =>
    shapeOf(drawnGroups({ loose: [], named: NONE, pages, statements: reading.statements }));
  const cold = at(NO_PAGES);
  expect(cold.map(({ entries, id, left }) => ({ drawn: entries.length, id, left }))).toEqual([
    { drawn: GROUP_PAGE, id: first.id, left: 10 },
    { drawn: 1, id: second.id, left: 0 },
  ]);
  expect(cold[1]?.entries).toEqual([lastId]);
  const pressed = at(new Map([[first.id, GROUP_PAGE * 2]]));
  expect(pressed.map(({ entries, left }) => ({ drawn: entries.length, left }))).toEqual([
    { drawn: 60, left: 0 },
    { drawn: 1, left: 0 },
  ]);
  expect(pressed[0]?.entries.at(-1)).toBe(lastId);
  expect(pressed[1]?.entries).toEqual([`${lastId} drawn under ${first.id}`]);
});

// An address that names a check behind a group's page draws that group's pages up to it, so the
// row it names is drawn to land on.
test("an address that names a check behind a group's page draws the pages up to it", () => {
  const many = Array.from({ length: 120 }, (_unused, at) => passing(`c-${at + 1}`));
  const first = statementNode(
    "r1",
    "A hundred and twenty checks serve this one.",
    many.map(checkNode)
  );
  const reading = readingOf([first], many);
  const named = new Set([checkNode(many[70] as CheckBlock).id]);
  const [group] = drawnGroups({
    loose: [],
    named,
    pages: NO_PAGES,
    statements: reading.statements,
  });
  expect({ drawn: group?.entries.length, left: group?.left }).toEqual({ drawn: 100, left: 20 });
});

test("the checks that serve no statement are the last group, and none is drawn where there are none", () => {
  const loose = check({ block_id: "c-loose", pass_stands: { answer: "no" }, results: [] });
  const served = passing("c-served");
  const first = statementNode("r1", "The page draws the one check.", [checkNode(served)]);
  const nothing = statementNode("r2", "Nothing serves this one.");
  const reading = readingOf([first, nothing, checkNode(loose)], [served, loose]);
  const drawn = (withLoose: boolean) =>
    shapeOf(
      drawnGroups({
        loose: withLoose ? reading.loose : [],
        named: NONE,
        pages: NO_PAGES,
        statements: reading.statements,
      })
    );
  expect(drawn(true)).toEqual([
    { entries: [checkNode(served).id], id: first.id, left: 0 },
    { entries: [], id: nothing.id, left: 0 },
    { entries: [checkNode(loose).id], id: NO_STATEMENT_GROUP, left: 0 },
  ]);
  expect(drawn(false).map(({ id }) => id)).toEqual([first.id, nothing.id]);
});
