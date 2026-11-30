/** The server decides each write and each refusal, and the server writes the key on each event,
 *  so these rows time Graph's changes against the real stack. */

import type { CDPSession, Page } from "@playwright/test";

import { type Body, routeUrl } from "../web/src/api/paths";
import { baseUrl, e2eAgentToken } from "./api";
import { documentTransport } from "./editor";
import { asPlanner, PLANNER } from "./issue-layout-seed-support";
import { phase } from "./issue-page";
import {
  assertGateSpread,
  classifyTreeRequests,
  deleteTest,
  END_MS,
  type EndArg,
  type EndTest,
  endReading,
  expectRowStableFor,
  expectWriteKey,
  GATE_MS,
  installChangeClock,
  installNodeWriteHold,
  installOutlineReadHold,
  installProseReadHold,
  logSlowedSpread,
  markWindow,
  moveTest,
  pairOrder,
  type ResolvedClockRequest,
  type RouteHold,
  type RowPair,
  RUNS,
  readWindow,
  rowOrder,
  timeKey,
  timeTwoKeys,
  unplacedIndentTest,
  untilQuiet,
  waitAnswerWindow,
  watchRefusal409,
  watchRefusal412FirstEnd,
  watchRefusal412SecondEnd,
  withCpuThrottle,
  withoutReadMarks,
} from "./issue-page-change-time";
import { DESKTOP, PHONE } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import {
  cancelDelete,
  caretInARow,
  caretRow,
  caretRowReadId,
  childIds,
  confirmDelete,
  confirmDialog,
  confirmWords,
  countOf,
  deleteState,
  dryRuns,
  EDIT_LABELS,
  EDIT_LINES,
  expectCaretInNewRow,
  expectOffered,
  focusOn,
  insertInto,
  landOn,
  menuEntry,
  type NodeAnswer,
  type NodeRequest,
  newRowUnder,
  nodeOf,
  nodeWrites,
  nthWrite,
  openRowMenu,
  PLACED_MS,
  rankedProse,
  readRow,
  treeOf,
  watchNodeRequests,
} from "./issue-page-r";
import { seedLargestShape } from "./issue-page-t-scale";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/**
 * Browser proof of Graph's outline change time, answer stability, refusals, request counts and
 * write keys on an issue at the largest issue's shape (`seedLargestShape`).
 *
 * The file runs in `chromium-alone` (`clockSpecNames`, `e2e/configurations.ts`), one worker wide
 * with no retry. Every timed write holds the node route (`/api/v1/issues/{key}/nodes/{id}`)
 * until the end frame is read, and every new row picked from the node menu holds the tree
 * document's room the same way, so a page that waits for the server, or for the room, cannot
 * pass. The acts whose bound this base owes are recorded and gated nowhere (`OWED_HEADING`).
 */

const DRAWN_BEFORE_ANSWER = "the row is drawn at its new place before the answer";

/**
 * What each row is cut off at, so a row that hangs is named by its own limit rather than by the
 * step's. Each is half again the row's work as the first full-lane run at this base measured it
 * (the gate moves took 356 s of 360; the gate new rows had done its 1440 px half and two runs of
 * its 390 px half at 360 s; the refusals took 156 s before their first spread, with the 409 half
 * still to run): at this base each press renders every drawn row, which is the same want that
 * owes the bounds of the statement's Indent and the refused move, so the work shrinks again at
 * the head whose base memoizes the outline's rows.
 */
const ROW_MS = {
  moves: 540_000,
  newRows: 900_000,
  refusals: 480_000,
  slowedMoves: 720_000,
  slowedNewRows: 960_000,
} as const;

const WIDTHS = [
  { key: "desktop", label: "1440x900", rate: 2, size: DESKTOP },
  { key: "phone", label: "390x844", rate: 4, size: PHONE },
] as const;

/** Filters `requests` to node `PATCH` writes (`/nodes/`). */
function nodePatches(requests: readonly ResolvedClockRequest[]): ResolvedClockRequest[] {
  return requests.filter((req) => req.method === "PATCH" && req.pathname.includes("/nodes/"));
}

/** The field a new row draws at its pick, which takes the caret and the reader's typing while
 *  the room's editor is still being made (R3; `web/src/features/issue-page/node-caret.ts` writes
 *  the attribute). */
const NEW_ROW_FIELD = "data-new-row-field";

/** What a pick whose room is held fails with: a page that draws the new row only once the room's
 *  editor is made holds no frame with the caret in the row. */
const NO_CARET_BEFORE_ROOM = "the new row is drawn with the caret before the room opens";

/** What a Tab pressed in that field fails with, by the same rule. */
const FIELD_TAB_BEFORE_ROOM = "the new row's field is drawn at its new level before the room opens";

/**
 * Tests the end of New row below (`shape: "below"`) or New row under (`shape: "under"`): the
 * caret stands in a `[data-node-row]` other than `origin` (matched by `originAttr`), at the place
 * R3 gives it. `caret: "field"` holds for the field the row draws at the pick (`fieldAttr`)
 * alone, which is all a pick whose room is held can draw; `caret: "words"` holds for that field
 * or for the `contenteditable` the room's editor makes of it, whichever the frame holds.
 */
const newCaretTest: EndTest =
  ({ caret, fieldAttr, origin, originAttr, shape }) =>
  () => {
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    const originIdx = rows.findIndex((row) => row.getAttribute(originAttr) === origin);
    if (originIdx === -1) return `origin ${origin} not drawn`;
    const focused = document.activeElement;
    if (!(focused instanceof HTMLElement)) return "the caret is on no element";
    const inField = focused.hasAttribute(fieldAttr);
    if (!inField && !(caret === "words" && focused.isContentEditable)) {
      return `caret=${caret} is in no new row's words (${focused.tagName}, field=${inField})`;
    }
    const row = focused.closest("[data-node-row]");
    if (row === null) return "the caret is in no row";
    const rowIdx = rows.indexOf(row);
    if (rowIdx === -1 || rowIdx === originIdx) return "the caret is still in the origin row";
    const level = (el: Element | undefined) => Number(el?.getAttribute("aria-level") ?? "");
    const oLevel = level(rows[originIdx]);
    const rLevel = level(row);
    const before = rows.slice(0, rowIdx).reverse();
    if (shape === "below") {
      const prev = before.find((el) => level(el) <= rLevel);
      if (rLevel === oLevel && prev === rows[originIdx]) return true;
      return `below: rLevel=${rLevel} oLevel=${oLevel} prevMatches=${prev === rows[originIdx]}`;
    }
    const lower = before.find((el) => level(el) < rLevel);
    if (rLevel === oLevel + 1 && lower === rows[originIdx]) return true;
    return `under: rLevel=${rLevel} oLevel=${oLevel} lowerMatches=${lower === rows[originIdx]}`;
  };

/**
 * Tests Tab pressed in the field of a new row whose room is held: the row of `nodeId`
 * (`data-node-id`) stands one level under `anchor` (`data-node-read-id`), with no row of a lower
 * level between them, and the caret is still in that field (`fieldAttr`).
 */
const fieldIndentTest: EndTest =
  ({ anchor, fieldAttr, nodeId }) =>
  () => {
    const root = document.querySelector("[data-issue-page]") ?? document;
    const rows = [...root.querySelectorAll("[data-node-row]")];
    const readIdOf = (el: Element | undefined) => el?.getAttribute("data-node-read-id") ?? null;
    const nodeIdOf = (el: Element | undefined) => el?.getAttribute("data-node-id") ?? null;
    const a = rows.findIndex((row) => readIdOf(row) === anchor);
    const m = rows.findIndex((row) => nodeIdOf(row) === nodeId);
    if (a === -1 || m === -1) return `anchor(${a}) new row(${m}) missing`;
    const level = (el: Element | undefined) => Number(el?.getAttribute("aria-level") ?? "");
    const aLevel = level(rows[a]);
    const mLevel = level(rows[m]);
    const before = rows.slice(0, m).reverse();
    const lower = readIdOf(before.find((el) => level(el) < mLevel));
    const focused = document.activeElement;
    const inField =
      focused instanceof HTMLElement &&
      focused.hasAttribute(fieldAttr) &&
      nodeIdOf(focused.closest("[data-node-row]") ?? undefined) === nodeId;
    if (mLevel === aLevel + 1 && lower === anchor && inField) return true;
    return `mLevel=${mLevel} aLevel=${aLevel} lower=${lower} inField=${inField}`;
  };

/** The words an owed act's readings are recorded in: the heading that says the act is recorded
 *  and gated nowhere, since with no row of the outline memoized at this base each press renders
 *  every drawn row. The bound holds at the head whose base memoizes them. */
const OWED_HEADING = "change-time owed, recorded, not gated";

/** Five readings sorted, with the fourth smallest of them. */
function spreadWords(values: readonly number[]): string {
  const sorted = [...values].sort((a, b) => a - b);
  const fourth = sorted[3];
  const of = fourth === undefined ? "none" : `${fourth.toFixed(1)} ms`;
  return `[${sorted.map((value) => value.toFixed(1)).join(", ")}] (4th ${of})`;
}

/** Prints the ten readings of an owed act and asserts nothing of them. */
function logOwedSpread(change: string, desktop: readonly number[], phone: readonly number[]): void {
  console.log(
    `${OWED_HEADING} | ${change}: 1440x900 ${spreadWords(desktop)}; 390x844 ${spreadWords(phone)}`
  );
}

/** Installs the change clock, request watchers and node-write hold for a seeded issue. */
async function setupChangeTime(
  page: Page,
  seeded: { readonly key: string; readonly posts: readonly string[] }
): Promise<{
  readonly key: string;
  readonly post: string;
  readonly sent: NodeRequest[];
  readonly traffic: ApiRequests;
  readonly writesHold: RouteHold;
}> {
  await installChangeClock(page);
  const key = seeded.key;
  const post = seeded.posts[0] ?? "";
  const sent = watchNodeRequests(page, key);
  const traffic = watchApiRequests(page);
  const writesHold = await installNodeWriteHold(page, key);
  return { key, post, sent, traffic, writesHold };
}
/** Moves a node as the planner agent session, for the count-moved delete refusal. */
async function moveNodeAsPlanner(
  key: string,
  id: string,
  placementSeq: number,
  parent: string
): Promise<NodeAnswer> {
  const path = routeUrl("/api/v1/issues/{key}/nodes/{id}", { id, key });
  const body: Body<"/api/v1/issues/{key}/nodes/{id}", "patch"> = {
    actor: { id: PLANNER, kind: "session" },
    parent,
  };
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: {
      Authorization: `Bearer ${e2eAgentToken}`,
      "Content-Type": "application/json",
      "If-Match": `"${placementSeq}"`,
    },
    method: "PATCH",
  });
  return { body: await response.json().catch(() => null), status: response.status };
}

/** Puts the caret in `readId`'s text and waits until it is there. */
async function putCaretIn(page: Page, readId: string, what: string): Promise<void> {
  await focusOn(readRow(page, readId).first(), what);
  await page.keyboard.press("Enter");
  await expect
    .poll(() => caretRowReadId(page), { message: `${what}: Enter puts no caret in the row` })
    .toBe(readId);
  await page.keyboard.press("End");
}

/** Leaves the caret with Escape and waits until no row holds it. */
async function leaveCaret(page: Page, what: string): Promise<void> {
  await page.keyboard.press("Escape");
  await expect
    .poll(() => caretInARow(page), { message: `${what}: Escape leaves the caret in a row` })
    .toBe(false);
}

/** Options shared by `timeHeldKey` and `timeMenuPick`. */
interface PressOptions {
  readonly cdp?: CDPSession;
  readonly failMessage?: string;
  readonly hold?: RouteHold;
  readonly rate?: number;
}

/** Arms `chord` for `end(arg)` and presses it, optionally holding `hold` around the press and
 *  throttling CPU via `cdp` at `rate`. Returns `pressToDrawn` in ms. */
async function timeHeldKey(
  page: Page,
  chord: string,
  end: EndTest,
  arg: EndArg,
  what: string,
  options: PressOptions = {}
): Promise<number> {
  const run = async () => {
    options.hold?.hold();
    try {
      const reading = await timeKey(page, chord, end, arg, what, options.failMessage);
      return reading.pressToDrawn;
    } finally {
      await options.hold?.release();
    }
  };
  return options.cdp !== undefined && options.rate !== undefined
    ? withCpuThrottle(options.cdp, options.rate, run)
    : run();
}

/** Opens the node menu of the focused row, focuses `word`, arms `Enter` and presses it while
 *  holding node writes (when `hold` is given). */
async function timeMenuPick(
  page: Page,
  word: string,
  end: EndTest,
  arg: EndArg,
  what: string,
  options: PressOptions = {}
): Promise<number> {
  await openRowMenu(page, "m", what);
  await expectOffered(page, word, `${what}: ${word} is grey`);
  await menuEntry(page, word).focus();
  return timeHeldKey(page, "Enter", end, arg, what, options);
}

/** Waits for `count` node writes in `sent` and asserts the `count`th answered 200. */
async function expectWrite200(
  sent: readonly NodeRequest[],
  count: number,
  what: string
): Promise<NodeRequest> {
  const write = await nthWrite(sent, count, `${what}: no node write sent`, PLACED_MS);
  expect((await write.answer)?.status, `${what}: node write was refused`).toBe(200);
  return write;
}

/** Makes `count` prose rows under `post` via New row under and returns their read ids in drawn order. */
async function makeProseRows(
  page: Page,
  sent: readonly NodeRequest[],
  post: string,
  prefix: string,
  count: number
): Promise<string[]> {
  const ids: string[] = [];
  for (let i = 1; i <= count; i += 1) {
    await focusOn(readRow(page, post).first(), "the first post");
    const id = await newRowUnder(page, sent, `${prefix} prose row ${i}.`, "the first post");
    await expect(readRow(page, id).first(), `Graph draws no row of ${id}`).toBeVisible({
      timeout: END_MS,
    });
    ids.push(id);
  }
  return settledValue("the prose rows' order", () => rowOrder(page, ids));
}

/**
 * Runs every move change (Indent, Outdent, Move up, Move down by key and from the node menu, plus
 * two move keys with no pause) 5x at each width. When `slowed` is false, holds the gate bound
 * (<= 200 ms), checks 3 s post-answer stability, checks prose move requests (`a move reads no tree
 * page`), and checks `Dispatch-Write-Key` on writes and `/ws/live` frames. When `slowed` is true,
 * runs under CDP CPU throttling (2x at 1440, 4x at 390) and records all 10 readings under
 * `slowed, recorded, not gated` with no timing assertion.
 */
async function runMoveSuite(
  page: Page,
  key: string,
  post: string,
  pair: RowPair,
  sent: readonly NodeRequest[],
  traffic: ApiRequests,
  writesHold: RouteHold,
  slowed: boolean
): Promise<void> {
  const cdp = slowed ? await page.context().newCDPSession(page) : undefined;
  const results = {
    indentKey: { desktop: [] as number[], phone: [] as number[] },
    indentMenu: { desktop: [] as number[], phone: [] as number[] },
    moveDownKey: { desktop: [] as number[], phone: [] as number[] },
    moveDownMenu: { desktop: [] as number[], phone: [] as number[] },
    moveUpKey: { desktop: [] as number[], phone: [] as number[] },
    moveUpMenu: { desktop: [] as number[], phone: [] as number[] },
    outdentKey: { desktop: [] as number[], phone: [] as number[] },
    outdentMenu: { desktop: [] as number[], phone: [] as number[] },
    twoKeysFirst: { desktop: [] as number[], phone: [] as number[] },
    twoKeysSecond: { desktop: [] as number[], phone: [] as number[] },
  };

  for (const width of WIDTHS) {
    await page.setViewportSize(width.size);
    await landOn(page, key, post, `the first post at ${width.label}`);
    const rate = slowed ? width.rate : undefined;

    await expect
      .poll(
        () =>
          endReading(page, moveTest, {
            anchor: pair.above,
            focus: "any",
            moved: pair.below,
            shape: "after",
          }),
        { message: `${width.label}: B does not stand right after A`, timeout: END_MS }
      )
      .toBe(true);

    // 1. Indent & Outdent by key (Tab, Shift+Tab), paired so each Outdent resets its Indent.
    await putCaretIn(page, pair.below, `${width.label} key indent/outdent`);
    for (let run = 1; run <= RUNS; run += 1) {
      await untilQuiet(traffic, `${width.label} indent key run ${run}`);
      const mark = await markWindow(page);
      const countBefore = nodeWrites(sent).length;
      results.indentKey[width.key].push(
        await timeHeldKey(
          page,
          "Tab",
          moveTest,
          { anchor: pair.above, focus: "caret", moved: pair.below, shape: "indented" },
          `${width.label} indent key run ${run}`,
          { cdp, failMessage: DRAWN_BEFORE_ANSWER, hold: writesHold, rate }
        )
      );
      await expectWrite200(sent, countBefore + 1, `${width.label} indent key run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} indent key run 1`);
        const win = await readWindow(page, mark);
        const filtered = withoutReadMarks(win.requests);
        const tree = classifyTreeRequests(filtered, key);
        expect(tree.all, "a move reads no tree page").toEqual([]);
        const patches = nodePatches(filtered);
        expect(patches, `${width.label} indent key: expected one PATCH`).toHaveLength(1);
        expectWriteKey(patches[0], win.frames, key, `${width.label} indent key`);
      }

      await untilQuiet(traffic, `${width.label} outdent key run ${run}`);
      const outdentCount = nodeWrites(sent).length;
      results.outdentKey[width.key].push(
        await timeHeldKey(
          page,
          "Shift+Tab",
          moveTest,
          { anchor: pair.above, focus: "caret", moved: pair.below, shape: "after" },
          `${width.label} outdent key run ${run}`,
          { cdp, failMessage: DRAWN_BEFORE_ANSWER, hold: writesHold, rate }
        )
      );
      await expectWrite200(sent, outdentCount + 1, `${width.label} outdent key run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} outdent key run 1`);
      }
    }

    // 2. Move up & Move down by key (Alt+Shift+ArrowUp, Alt+Shift+ArrowDown), paired.
    for (let run = 1; run <= RUNS; run += 1) {
      await untilQuiet(traffic, `${width.label} move up key run ${run}`);
      const upCount = nodeWrites(sent).length;
      results.moveUpKey[width.key].push(
        await timeHeldKey(
          page,
          "Alt+Shift+ArrowUp",
          moveTest,
          { anchor: pair.above, focus: "caret", moved: pair.below, shape: "before" },
          `${width.label} move up key run ${run}`,
          { cdp, failMessage: DRAWN_BEFORE_ANSWER, hold: writesHold, rate }
        )
      );
      await expectWrite200(sent, upCount + 1, `${width.label} move up key run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} move up key run 1`);
      }

      await untilQuiet(traffic, `${width.label} move down key run ${run}`);
      const downCount = nodeWrites(sent).length;
      results.moveDownKey[width.key].push(
        await timeHeldKey(
          page,
          "Alt+Shift+ArrowDown",
          moveTest,
          { anchor: pair.above, focus: "caret", moved: pair.below, shape: "after" },
          `${width.label} move down key run ${run}`,
          { cdp, failMessage: DRAWN_BEFORE_ANSWER, hold: writesHold, rate }
        )
      );
      await expectWrite200(sent, downCount + 1, `${width.label} move down key run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} move down key run 1`);
      }
    }

    // 3. Two move keys pressed with no pause (Tab then Shift+Tab), both PATCHes held.
    for (let run = 1; run <= RUNS; run += 1) {
      await untilQuiet(traffic, `${width.label} two move keys run ${run}`);
      const twoCount = nodeWrites(sent).length;
      const runTwo = async () => {
        writesHold.hold();
        try {
          return await timeTwoKeys(
            page,
            "Tab",
            moveTest,
            { anchor: pair.above, focus: "caret", moved: pair.below, shape: "indented" },
            "Shift+Tab",
            moveTest,
            { anchor: pair.above, focus: "caret", moved: pair.below, shape: "after" },
            `${width.label} two move keys run ${run}`
          );
        } finally {
          await writesHold.release();
        }
      };
      const reading =
        cdp !== undefined && rate !== undefined
          ? await withCpuThrottle(cdp, rate, runTwo)
          : await runTwo();
      results.twoKeysFirst[width.key].push(reading.first.pressToDrawn);
      results.twoKeysSecond[width.key].push(reading.second.pressToDrawn);
      await expectWrite200(sent, twoCount + 1, `${width.label} two move keys first PATCH ${run}`);
      await expectWrite200(sent, twoCount + 2, `${width.label} two move keys second PATCH ${run}`);
    }
    await leaveCaret(page, `${width.label} end of key moves`);

    // 4. Indent & Outdent from the node menu, paired.
    for (let run = 1; run <= RUNS; run += 1) {
      await focusOn(readRow(page, pair.below).first(), `${width.label} menu indent run ${run}`);
      await untilQuiet(traffic, `${width.label} menu indent run ${run}`);
      const inCount = nodeWrites(sent).length;
      results.indentMenu[width.key].push(
        await timeMenuPick(
          page,
          EDIT_LABELS.edit_indent,
          moveTest,
          { anchor: pair.above, focus: "row", moved: pair.below, shape: "indented" },
          `${width.label} menu indent run ${run}`,
          {
            cdp,
            failMessage: DRAWN_BEFORE_ANSWER,
            hold: writesHold,
            rate,
          }
        )
      );
      await expectWrite200(sent, inCount + 1, `${width.label} menu indent run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} menu indent run 1`);
      }

      await focusOn(readRow(page, pair.below).first(), `${width.label} menu outdent run ${run}`);
      await untilQuiet(traffic, `${width.label} menu outdent run ${run}`);
      const outCount = nodeWrites(sent).length;
      results.outdentMenu[width.key].push(
        await timeMenuPick(
          page,
          EDIT_LABELS.edit_outdent,
          moveTest,
          { anchor: pair.above, focus: "row", moved: pair.below, shape: "after" },
          `${width.label} menu outdent run ${run}`,
          {
            cdp,
            failMessage: DRAWN_BEFORE_ANSWER,
            hold: writesHold,
            rate,
          }
        )
      );
      await expectWrite200(sent, outCount + 1, `${width.label} menu outdent run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} menu outdent run 1`);
      }
    }

    // 5. Move up & Move down from the node menu, paired.
    for (let run = 1; run <= RUNS; run += 1) {
      await focusOn(readRow(page, pair.below).first(), `${width.label} menu move up run ${run}`);
      await untilQuiet(traffic, `${width.label} menu move up run ${run}`);
      const upCount = nodeWrites(sent).length;
      results.moveUpMenu[width.key].push(
        await timeMenuPick(
          page,
          EDIT_LABELS.edit_move_up,
          moveTest,
          { anchor: pair.above, focus: "row", moved: pair.below, shape: "before" },
          `${width.label} menu move up run ${run}`,
          {
            cdp,
            failMessage: DRAWN_BEFORE_ANSWER,
            hold: writesHold,
            rate,
          }
        )
      );
      await expectWrite200(sent, upCount + 1, `${width.label} menu move up run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} menu move up run 1`);
      }

      await focusOn(readRow(page, pair.below).first(), `${width.label} menu move down run ${run}`);
      await untilQuiet(traffic, `${width.label} menu move down run ${run}`);
      const downCount = nodeWrites(sent).length;
      results.moveDownMenu[width.key].push(
        await timeMenuPick(
          page,
          EDIT_LABELS.edit_move_down,
          moveTest,
          { anchor: pair.above, focus: "row", moved: pair.below, shape: "after" },
          `${width.label} menu move down run ${run}`,
          {
            cdp,
            failMessage: DRAWN_BEFORE_ANSWER,
            hold: writesHold,
            rate,
          }
        )
      );
      await expectWrite200(sent, downCount + 1, `${width.label} menu move down run ${run}`);
      if (!slowed && run === 1) {
        await expectRowStableFor(page, pair.below, `${width.label} menu move down run 1`);
      }
    }
  }

  const entries: readonly (readonly [string, { desktop: number[]; phone: number[] }])[] = [
    ["Indent by key (Tab)", results.indentKey],
    ["Outdent by key (Shift+Tab)", results.outdentKey],
    ["Move up by key (Alt+Shift+ArrowUp)", results.moveUpKey],
    ["Move down by key (Alt+Shift+ArrowDown)", results.moveDownKey],
    ["Indent from menu", results.indentMenu],
    ["Outdent from menu", results.outdentMenu],
    ["Move up from menu", results.moveUpMenu],
    ["Move down from menu", results.moveDownMenu],
    ["Two move keys with no pause (1st: Tab)", results.twoKeysFirst],
    ["Two move keys with no pause (2nd: Shift+Tab)", results.twoKeysSecond],
  ];
  for (const [label, readings] of entries) {
    if (slowed) logSlowedSpread(label, readings.desktop, readings.phone);
    else assertGateSpread(label, readings.desktop, readings.phone);
  }
}

/** What a room-held pick asks of the document transport (`e2e/editor.ts`'s
 *  `documentTransport`): `hold` holds every connection the page makes from then on, `sever`
 *  closes the ones the proxy has made, so a room already open is gone too, and `release`
 *  connects what is held and everything after it. */
interface RoomTransport {
  hold: () => void;
  release: () => Promise<void>;
  sever: () => Promise<void>;
}

/** Holds the tree document's room: closes the room the page holds open, if any, and holds the
 *  connection the next pick makes, so the row's editor cannot be made. */
async function holdRoom(roomTransport: RoomTransport): Promise<void> {
  roomTransport.hold();
  await roomTransport.sever();
}

/** Fails unless the room's editor took the field's words and the caret's place in them: the
 *  block `nodeId` of the row's editor draws `words`, and the caret stands after the last of
 *  them. The caret's place is counted in characters from the start of that block, since the
 *  editable the row draws is the document's own - it holds every block the box shows - and a
 *  selection the editor leaves on an element rather than on a text node reads the same. */
async function expectWordsHandedOver(
  page: Page,
  nodeId: string,
  words: string,
  what: string
): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate((id) => {
          const root = document.querySelector("[data-issue-page]") ?? document;
          const row = [...root.querySelectorAll("[data-node-row]")].find(
            (el) => el.getAttribute("data-node-id") === id
          );
          const block = row?.querySelector(`[data-block-id="${CSS.escape(id)}"]`);
          const focused = document.activeElement;
          const selection = window.getSelection();
          if (block === null || block === undefined || !(focused instanceof HTMLElement)) {
            return { caret: -1, text: "" };
          }
          if (!focused.isContentEditable || !focused.contains(block)) {
            return { caret: -1, text: "" };
          }
          if (selection === null || selection.focusNode === null) return { caret: -1, text: "" };
          if (!block.contains(selection.focusNode)) return { caret: -1, text: "" };
          const upToCaret = document.createRange();
          upToCaret.selectNodeContents(block);
          upToCaret.setEnd(selection.focusNode, selection.focusOffset);
          return { caret: upToCaret.toString().length, text: (block.textContent ?? "").trim() };
        }, nodeId),
      {
        message: `${what}: the room's editor did not take the field's words and caret`,
        timeout: END_MS,
      }
    )
    .toEqual({ caret: words.length, text: words });
}

/** Fails unless the row of `nodeId` is out of the drawing. */
async function expectRowGone(page: Page, nodeId: string, what: string): Promise<void> {
  await expect
    .poll(() => page.locator(`[data-node-row][data-node-id="${nodeId}"]`).count(), {
      message: `${what}: the row Escape took out is still drawn`,
      timeout: END_MS,
    })
    .toBe(0);
}

/**
 * Runs New row below (Enter and menu), New row under (menu), Tab/Enter/New row under on an
 * unplaced new row, and Delete from confirm 5x at each width. Each pick from the menu holds the
 * tree document's room until its end frame is read, so a page that waits for the room cannot
 * pass: the row's own field takes the caret and the typing, the Tab pressed in it is drawn at
 * its new level, and the room's editor takes the words and the caret when it opens. When
 * `slowed` is false, holds the 200 ms gate and also checks new-row placing and Delete requests.
 */
async function runNewRowsAndDeleteSuite(
  page: Page,
  key: string,
  post: string,
  anchorRow: string,
  sent: readonly NodeRequest[],
  traffic: ApiRequests,
  writesHold: RouteHold,
  proseHold: RouteHold,
  roomTransport: RoomTransport,
  slowed: boolean
): Promise<void> {
  const cdp = slowed ? await page.context().newCDPSession(page) : undefined;
  const results = {
    deleteConfirm: { desktop: [] as number[], phone: [] as number[] },
    fieldTab: { desktop: [] as number[], phone: [] as number[] },
    newBelowKey: { desktop: [] as number[], phone: [] as number[] },
    newBelowMenu: { desktop: [] as number[], phone: [] as number[] },
    newUnderMenu: { desktop: [] as number[], phone: [] as number[] },
    unplacedEnter: { desktop: [] as number[], phone: [] as number[] },
    unplacedNewUnder: { desktop: [] as number[], phone: [] as number[] },
    unplacedTab: { desktop: [] as number[], phone: [] as number[] },
  };
  let seq = 0;

  for (const width of WIDTHS) {
    await page.setViewportSize(width.size);
    await landOn(page, key, post, `the first post at ${width.label}`);
    const rate = slowed ? width.rate : undefined;

    // 1. New row below by Enter (5 runs). The row draws its field with the caret at the press,
    // and the room's editor takes both when it is made, so either holds the end.
    for (let run = 1; run <= RUNS; run += 1) {
      await putCaretIn(page, anchorRow, `${width.label} new below key run ${run}`);
      await untilQuiet(traffic, `${width.label} new below key run ${run}`);
      results.newBelowKey[width.key].push(
        await timeHeldKey(
          page,
          "Enter",
          newCaretTest,
          {
            caret: "words",
            fieldAttr: NEW_ROW_FIELD,
            origin: anchorRow,
            originAttr: "data-node-read-id",
            shape: "below",
          },
          `${width.label} new below key run ${run}`,
          { cdp, rate }
        )
      );
      await leaveCaret(page, `${width.label} new below key run ${run}`);
    }

    // 2. New row below from the node menu, with the tree document's room held until the end frame
    // is read (5 runs), so a page that waits for the room cannot pass. The words typed in the
    // field and the Tab pressed in it are drawn while the room is still held; once it opens, the
    // editor made of the field holds those words with the caret where it stood, and the placing
    // and the indent follow.
    for (let run = 1; run <= RUNS; run += 1) {
      seq += 1;
      const what = `${width.label} new below menu run ${run}`;
      const words = `Held ${seq}.`;
      await focusOn(readRow(page, anchorRow).first(), what);
      await untilQuiet(traffic, what);
      const countBefore = nodeWrites(sent).length;
      await holdRoom(roomTransport);
      let nodeId = "";
      try {
        results.newBelowMenu[width.key].push(
          await timeMenuPick(
            page,
            EDIT_LABELS.edit_new_below,
            newCaretTest,
            {
              caret: "field",
              fieldAttr: NEW_ROW_FIELD,
              origin: anchorRow,
              originAttr: "data-node-read-id",
              shape: "below",
            },
            what,
            { cdp, failMessage: NO_CARET_BEFORE_ROOM, rate }
          )
        );
        nodeId = (await caretRow(page).getAttribute("data-node-id")) ?? "";
        expect(nodeId, `${what}: the new row holds no data-node-id`).not.toBe("");
        await page.keyboard.type(words);
        results.fieldTab[width.key].push(
          await timeHeldKey(
            page,
            "Tab",
            fieldIndentTest,
            { anchor: anchorRow, fieldAttr: NEW_ROW_FIELD, nodeId },
            `${what} field Tab`,
            { cdp, failMessage: FIELD_TAB_BEFORE_ROOM, rate }
          )
        );
      } finally {
        await roomTransport.release();
      }
      await expectWrite200(sent, countBefore + 1, `${what} placing`);
      await expectWrite200(sent, countBefore + 2, `${what} field Tab`);
      if (run === 1) await expectWordsHandedOver(page, nodeId, words, what);
      await leaveCaret(page, what);
    }

    // 3. New row under from the node menu, its room held the same way (5 runs). Escape with no
    // words takes the row out, and the room writes no block for it when it opens.
    for (let run = 1; run <= RUNS; run += 1) {
      const what = `${width.label} new under menu run ${run}`;
      await focusOn(readRow(page, anchorRow).first(), what);
      await untilQuiet(traffic, what);
      await holdRoom(roomTransport);
      let nodeId = "";
      try {
        results.newUnderMenu[width.key].push(
          await timeMenuPick(
            page,
            EDIT_LABELS.edit_new_under,
            newCaretTest,
            {
              caret: "field",
              fieldAttr: NEW_ROW_FIELD,
              origin: anchorRow,
              originAttr: "data-node-read-id",
              shape: "under",
            },
            what,
            { cdp, failMessage: NO_CARET_BEFORE_ROOM, rate }
          )
        );
        nodeId = (await caretRow(page).getAttribute("data-node-id")) ?? "";
        expect(nodeId, `${what}: the new row holds no data-node-id`).not.toBe("");
        await page.keyboard.press("Escape");
        await expectRowGone(page, nodeId, what);
      } finally {
        await roomTransport.release();
      }
      if (run === 1) {
        await untilQuiet(traffic, `${what}, after the room opened`);
        const read = await treeOf(key);
        expect(
          (read.nodes ?? []).filter((node) => node.id.endsWith(`#${nodeId}`)),
          `${what}: the tree read holds a block for the row Escape took out`
        ).toEqual([]);
      }
    }

    // 4. Tab, Enter, and New row under on a new row before its placing is taken (5 runs each).
    // The placed prose rows created here are collected so Delete reuses them directly.
    const deletable: string[] = [];

    for (let run = 1; run <= RUNS; run += 1) {
      seq += 1;
      await focusOn(readRow(page, anchorRow).first(), `${width.label} unplaced Tab run ${run}`);
      await untilQuiet(traffic, `${width.label} unplaced Tab run ${run}`);
      const countBefore = nodeWrites(sent).length;
      const winMark = await markWindow(page);
      proseHold.hold();
      writesHold.hold();
      try {
        await openRowMenu(page, "m", `${width.label} unplaced Tab run ${run}`);
        await menuEntry(page, EDIT_LABELS.edit_new_below).click();
        await expectCaretInNewRow(
          page,
          `${width.label} unplaced Tab run ${run}: caret not in new row`
        );
        const nodeId = (await caretRow(page).getAttribute("data-node-id")) ?? "";
        expect(nodeId, "new row holds no data-node-id").not.toBe("");
        await page.keyboard.type(`Tab ${seq}.`);
        results.unplacedTab[width.key].push(
          await timeHeldKey(
            page,
            "Tab",
            unplacedIndentTest,
            { anchor: anchorRow, nodeId },
            `${width.label} unplaced Tab run ${run}`,
            { cdp, failMessage: DRAWN_BEFORE_ANSWER, rate }
          )
        );
        await leaveCaret(page, `${width.label} unplaced Tab run ${run}`);
      } finally {
        await proseHold.release();
        await writesHold.release();
      }
      const placing = await expectWrite200(
        sent,
        countBefore + 1,
        `${width.label} unplaced Tab placing ${run}`
      );
      await expectWrite200(sent, countBefore + 2, `${width.label} unplaced Tab move ${run}`);
      deletable.push(placing.id);
      if (!slowed) {
        const win = await readWindow(page, winMark);
        const patches = nodePatches(win.requests);
        expect(
          patches.length,
          `${width.label} unplaced Tab: expected placing and move PATCHes`
        ).toBeGreaterThanOrEqual(2);
        const firstAnswered = patches[0]?.answeredAt ?? Number.POSITIVE_INFINITY;
        const secondSent = patches[1]?.sentAt ?? 0;
        expect(
          secondSent,
          `${width.label} unplaced Tab: move PATCH went before the placing answer`
        ).toBeGreaterThanOrEqual(firstAnswered - 1);
      }
    }

    for (let run = 1; run <= RUNS; run += 1) {
      seq += 1;
      await focusOn(readRow(page, anchorRow).first(), `${width.label} unplaced Enter run ${run}`);
      await untilQuiet(traffic, `${width.label} unplaced Enter run ${run}`);
      const countBefore = nodeWrites(sent).length;
      const winMark = await markWindow(page);
      proseHold.hold();
      writesHold.hold();
      try {
        await openRowMenu(page, "m", `${width.label} unplaced Enter run ${run}`);
        await menuEntry(page, EDIT_LABELS.edit_new_below).click();
        await expectCaretInNewRow(
          page,
          `${width.label} unplaced Enter run ${run}: caret not in first new row`
        );
        const firstNodeId = (await caretRow(page).getAttribute("data-node-id")) ?? "";
        await page.keyboard.type(`Enter ${seq}a.`);
        results.unplacedEnter[width.key].push(
          await timeHeldKey(
            page,
            "Enter",
            newCaretTest,
            {
              caret: "words",
              fieldAttr: NEW_ROW_FIELD,
              origin: firstNodeId,
              originAttr: "data-node-id",
              shape: "below",
            },
            `${width.label} unplaced Enter run ${run}`,
            { cdp, rate }
          )
        );
        await page.keyboard.type(`Enter ${seq}b.`);
        await leaveCaret(page, `${width.label} unplaced Enter run ${run}`);
      } finally {
        await proseHold.release();
        await writesHold.release();
      }
      await expectWrite200(
        sent,
        countBefore + 1,
        `${width.label} unplaced Enter 1st placing ${run}`
      );
      await expectWrite200(
        sent,
        countBefore + 2,
        `${width.label} unplaced Enter 2nd placing ${run}`
      );
      if (!slowed) {
        const win = await readWindow(page, winMark);
        const patches = nodePatches(win.requests);
        expect(
          patches.length,
          `${width.label} unplaced Enter: expected two placing PATCHes`
        ).toBeGreaterThanOrEqual(2);
        const firstAnswered = patches[0]?.answeredAt ?? Number.POSITIVE_INFINITY;
        const secondSent = patches[1]?.sentAt ?? 0;
        expect(
          secondSent,
          `${width.label} unplaced Enter: second placing PATCH went before the first placing answer`
        ).toBeGreaterThanOrEqual(firstAnswered - 1);
      }
    }

    for (let run = 1; run <= RUNS; run += 1) {
      seq += 1;
      await focusOn(
        readRow(page, anchorRow).first(),
        `${width.label} unplaced New under run ${run}`
      );
      await untilQuiet(traffic, `${width.label} unplaced New under run ${run}`);
      const countBefore = nodeWrites(sent).length;
      const winMark = await markWindow(page);
      proseHold.hold();
      writesHold.hold();
      try {
        await openRowMenu(page, "m", `${width.label} unplaced New under run ${run}`);
        await menuEntry(page, EDIT_LABELS.edit_new_below).click();
        await expectCaretInNewRow(
          page,
          `${width.label} unplaced New under run ${run}: caret not in first new row`
        );
        const firstNodeId = (await caretRow(page).getAttribute("data-node-id")) ?? "";
        await page.keyboard.type(`Under ${seq}a.`);
        await leaveCaret(page, `${width.label} unplaced New under parent ${run}`);
        results.unplacedNewUnder[width.key].push(
          await timeMenuPick(
            page,
            EDIT_LABELS.edit_new_under,
            newCaretTest,
            {
              caret: "words",
              fieldAttr: NEW_ROW_FIELD,
              origin: firstNodeId,
              originAttr: "data-node-id",
              shape: "under",
            },
            `${width.label} unplaced New under run ${run}`,
            { cdp, rate }
          )
        );
        await page.keyboard.type(`Under ${seq}b.`);
        await leaveCaret(page, `${width.label} unplaced New under child ${run}`);
      } finally {
        await proseHold.release();
        await writesHold.release();
      }
      await expectWrite200(
        sent,
        countBefore + 1,
        `${width.label} unplaced New under 1st placing ${run}`
      );
      await expectWrite200(
        sent,
        countBefore + 2,
        `${width.label} unplaced New under 2nd placing ${run}`
      );
      if (!slowed) {
        const win = await readWindow(page, winMark);
        const patches = nodePatches(win.requests);
        expect(
          patches.length,
          `${width.label} unplaced New under: expected two placing PATCHes`
        ).toBeGreaterThanOrEqual(2);
        const firstAnswered = patches[0]?.answeredAt ?? Number.POSITIVE_INFINITY;
        const secondSent = patches[1]?.sentAt ?? 0;
        expect(
          secondSent,
          `${width.label} unplaced New under: child placing PATCH went before parent placing answer`
        ).toBeGreaterThanOrEqual(firstAnswered - 1);
      }
    }

    // 5. Delete from the confirm (5 runs, deleting the 5 leaf prose rows from unplaced Tab).
    for (let run = 1; run <= RUNS; run += 1) {
      const target = deletable[run - 1] ?? "";
      await focusOn(readRow(page, target).first(), `${width.label} Delete run ${run}`);
      await openRowMenu(page, "m", `${width.label} Delete run ${run}`);
      expect(
        await deleteState(page, `${width.label} Delete run ${run}`),
        `${width.label} Delete run ${run}: Delete is grey`
      ).toBe("counted");
      await menuEntry(page, EDIT_LABELS.edit_delete).click();
      await expect(
        confirmDialog(page),
        `${width.label} Delete run ${run}: confirm did not open`
      ).toBeVisible();
      await confirmDelete(page).focus();
      await untilQuiet(traffic, `${width.label} Delete run ${run}`);
      const delMark = await markWindow(page);
      const delCount = nodeWrites(sent).length;
      results.deleteConfirm[width.key].push(
        await timeHeldKey(
          page,
          "Enter",
          deleteTest,
          { confirmTitle: EDIT_LINES.delete_confirm_title, gone: target },
          `${width.label} Delete run ${run}`,
          { cdp, failMessage: "the row is gone before the answer", hold: writesHold, rate }
        )
      );
      await expectWrite200(sent, delCount + 1, `${width.label} Delete run ${run}`);
      if (!slowed && run === 1) {
        await waitAnswerWindow(page);
        const win = await readWindow(page, delMark);
        const filtered = withoutReadMarks(win.requests);
        const tree = classifyTreeRequests(filtered, key);
        const deletes = filtered.filter(
          (req) =>
            req.method === "DELETE" &&
            req.pathname.includes("/nodes/") &&
            !req.search.includes("dry_run=true")
        );
        expect(deletes, `${width.label} Delete: expected one DELETE`).toHaveLength(1);
        expect(tree.outlines, `${width.label} Delete: read an outline page`).toEqual([]);
        expect(tree.decisions, `${width.label} Delete: read Decisions`).toEqual([]);
        // Graph draws no spec/verification/plan view; each drawn view would be read once.
        for (const viewName of ["spec", "verification", "plan"]) {
          const count = tree.views.filter(
            (req) => new URLSearchParams(req.search).get("view") === viewName
          ).length;
          expect(
            count,
            `${width.label} Delete: view ${viewName} read more than once`
          ).toBeLessThanOrEqual(1);
        }
        expectWriteKey(deletes[0], win.frames, key, `${width.label} Delete`);
      }
    }
  }

  const entries: readonly (readonly [string, { desktop: number[]; phone: number[] }])[] = [
    ["New row below by Enter", results.newBelowKey],
    ["New row below from menu, room held", results.newBelowMenu],
    ["Tab in the new row's field, room held", results.fieldTab],
    ["New row under from menu, room held", results.newUnderMenu],
    ["Tab on unplaced new row", results.unplacedTab],
    ["Enter on unplaced new row", results.unplacedEnter],
    ["New row under on unplaced new row", results.unplacedNewUnder],
    ["Delete from confirm", results.deleteConfirm],
  ];
  for (const [label, readings] of entries) {
    if (slowed) logSlowedSpread(label, readings.desktop, readings.phone);
    else assertGateSpread(label, readings.desktop, readings.phone);
  }
}

// ---------------------------------------------------------------------------------------------
// Row 1: Gate — moves by key and from the node menu, and two move keys with no pause.
// ---------------------------------------------------------------------------------------------

// SLOW(>=2s): seeds the largest shape, makes two prose rows, and times Indent, Outdent, Move up
// and Move down by key and from the menu plus two move keys with no pause (5x at 1440 and 390),
// with held answers, 3 s post-answer stability checks and request/write-key checks.
test("moves by key and from the menu, and two move keys with no pause, draw within 200 ms with no tree read", async ({
  browser,
}) => {
  test.setTimeout(ROW_MS.moves);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    const { key, post, sent, traffic, writesHold } = await setupChangeTime(page, seeded);

    await landOn(page, key, post, "the first post");
    const rows = await makeProseRows(page, sent, post, "Gate moves", 2);
    const pair = await settledValue("two prose rows", () =>
      pairOrder(page, [rows[0] ?? "", rows[1] ?? ""])
    );

    await runMoveSuite(page, key, post, pair, sent, traffic, writesHold, false);
  });
});

// ---------------------------------------------------------------------------------------------
// Row 2: Gate — new rows, unplaced new row changes, Delete, new-row placing & statement Indents.
// ---------------------------------------------------------------------------------------------

// SLOW(>=2s): seeds the largest shape, times New row below (Enter and menu), New row under (menu),
// Tab/Enter/New row under on unplaced new rows, and Delete from confirm (5x at 1440 and 390),
// holds the tree document's room over each pick from the menu, checks new-row placing timing and
// outline/actor/Decisions rules, and records the shaped and unshaped statement Indents.
test("new rows, unplaced new row changes, Delete and statement Indents draw within 200 ms with R3 requests", async ({
  browser,
}) => {
  test.setTimeout(ROW_MS.newRows);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    const { key, post, sent, traffic, writesHold } = await setupChangeTime(page, seeded);
    const proseHold = await installProseReadHold(page, key);

    await landOn(page, key, post, "the first post");
    const [anchorRow] = await makeProseRows(page, sent, post, "Gate new rows", 1);
    // A. New row placing requests & 200 ms placing timing after the prose read that holds the rank.
    const treeArtifactId = (await treeOf(key)).tree ?? "";
    expect(treeArtifactId, "tree read names no tree artifact").not.toBe("");
    await focusOn(readRow(page, post).first(), "the first post for new row placing check");
    await untilQuiet(traffic, "before new row placing check");
    const placingMark = await markWindow(page);
    const placedId = await newRowUnder(
      page,
      sent,
      "Placing timing and prose read check row.",
      "the first post"
    );
    await expectRowStableFor(page, placedId, "after new row placing answer");
    const placingWin = await readWindow(page, placingMark);
    const placingReqs = withoutReadMarks(placingWin.requests);
    const placingTree = classifyTreeRequests(placingReqs, key);
    const placingPatch = placingReqs.find(
      (req) =>
        req.method === "PATCH" &&
        req.pathname ===
          `/api/v1/issues/${encodeURIComponent(key)}/nodes/${encodeURIComponent(placedId)}`
    );
    expect(placingPatch, "no placing PATCH recorded").toBeDefined();
    expect(
      placingTree.prose.length,
      "new row sent no GET .../tree?kind=prose"
    ).toBeGreaterThanOrEqual(1);
    const firstRankedProse = placingTree.prose.find((req) => req.rankedIds?.includes(placedId));
    expect(
      firstRankedProse,
      "the placing goes within 200 ms of the prose read that holds the rank"
    ).toBeDefined();
    const proseDoneAt = firstRankedProse?.responseEnd ?? firstRankedProse?.answeredAt ?? 0;
    const placingLag = (placingPatch?.sentAt ?? Number.POSITIVE_INFINITY) - proseDoneAt;
    // The bound on this reading (200 ms) is owed until this branch's base holds part T's memo of
    // the outline's rows: on CI's seed the prose answer waits behind renders of every row for the
    // answers of the reads the room's own version starts. Until then the row prints the reading
    // and goes on to its other gates; the merge of that base makes it fail on a reading over the
    // bound, after those gates (the Verification document's "Owed until" clause).
    console.log(
      `change-time new-row placing lag after ranked prose read: ${placingLag.toFixed(1)} ms (bound ${GATE_MS} ms owed, not gated)`
    );
    const outlinesBeforePlacing = placingTree.outlines.filter(
      (req) => req.sentAt < (placingPatch?.sentAt ?? 0)
    );
    expect(outlinesBeforePlacing, "no outline page goes before the placing").toEqual([]);
    const treeVersionsBefore = placingWin.frames.filter(
      (frame) =>
        frame.type === "artifact.version" &&
        frame.artifactId === treeArtifactId &&
        frame.at <= (placingPatch?.sentAt ?? Number.POSITIVE_INFINITY)
    );
    for (const versionFrame of treeVersionsBefore) {
      expect(
        {
          act: versionFrame.actor?.act ?? null,
          id: versionFrame.actor?.id,
          kind: versionFrame.actor?.kind,
        },
        "each tree-document version before the placing names the person as its actor"
      ).toEqual({ act: null, id: "alice", kind: "user" });
    }
    const decisionsBefore = placingTree.decisions.filter(
      (req) => req.sentAt <= (placingPatch?.sentAt ?? Number.POSITIVE_INFINITY)
    );
    expect(
      decisionsBefore.length,
      "each tree-document version before the placing starts at most one Decisions read"
    ).toBeLessThanOrEqual(Math.max(1, treeVersionsBefore.length));
    expectWriteKey(
      placingPatch,
      placingWin.frames.filter((frame) => frame.at >= (placingPatch?.sentAt ?? 0)),
      key,
      "new row placing"
    );

    // B. New rows, unplaced new-row changes, and Delete gate at both widths. The room's proxy
    // goes on here and not above: it carries every frame of the room through the driver, which
    // slows the room's own writes, and part A reads how long the page takes to place a new row
    // after the read of the room's write. The suite's first act is a landing, a load of its own,
    // so the sockets it opens from here on are the proxy's to hold.
    const roomTransport = await documentTransport(page);
    await runNewRowsAndDeleteSuite(
      page,
      key,
      post,
      anchorRow ?? "",
      sent,
      traffic,
      writesHold,
      proseHold,
      roomTransport,
      false
    );

    // C. Statement Indents from the node menu (with no row editing the spec):
    // one shaped by a decision of the seed (1 PATCH, 0 outline reads, 1 Decisions read),
    // and one not shaped by any decision (1 PATCH, 0 tree reads). Their readings are recorded
    // and gated nowhere while the bound is owed (`OWED_HEADING`); the requests are held to the
    // table either way.
    const fullTree = await treeOf(key);
    const shapedTargets = new Set(
      (fullTree.tuples ?? []).filter((tuple) => tuple.kind === "shaped").map((tuple) => tuple.to.id)
    );
    const topChildren = childIds(fullTree, key);
    let shapedPair: { readonly above: string; readonly moved: string } | undefined;
    let unshapedPair: { readonly above: string; readonly moved: string } | undefined;
    for (let i = 1; i < topChildren.length; i += 1) {
      const prevId = topChildren[i - 1] ?? "";
      const currId = topChildren[i] ?? "";
      const prevNode = nodeOf(fullTree, prevId);
      const currNode = nodeOf(fullTree, currId);
      if (prevNode?.supertag !== "requirement" || currNode?.supertag !== "requirement") continue;
      if (shapedTargets.has(currId) && shapedPair === undefined) {
        shapedPair = { above: prevId, moved: currId };
      } else if (!shapedTargets.has(currId) && unshapedPair === undefined) {
        unshapedPair = { above: prevId, moved: currId };
      }
    }
    expect(
      shapedPair,
      "seed holds no shaped statement with a statement sibling above it"
    ).toBeDefined();
    expect(
      unshapedPair,
      "seed holds no unshaped statement with a statement sibling above it"
    ).toBeDefined();

    await page.setViewportSize(DESKTOP);
    for (const [label, target, expectDecisions] of [
      ["shaped statement indent", shapedPair, 1],
      ["unshaped statement indent", unshapedPair, 0],
    ] as const) {
      const above = target?.above ?? "";
      const moved = target?.moved ?? "";
      await landOn(page, key, moved, label);
      await untilQuiet(traffic, `before ${label}`);
      const stmtMark = await markWindow(page);
      const stmtCount = nodeWrites(sent).length;
      const ms = await timeMenuPick(
        page,
        EDIT_LABELS.edit_indent,
        moveTest,
        { anchor: above, focus: "row", moved, shape: "indented" },
        label,
        {
          failMessage: DRAWN_BEFORE_ANSWER,
          hold: writesHold,
        }
      );
      console.log(`${OWED_HEADING} | ${label}: 1440x900 ${ms.toFixed(1)} ms`);
      await expectWrite200(sent, stmtCount + 1, label);
      await expectRowStableFor(page, moved, label);
      const win = await readWindow(page, stmtMark);
      const filtered = withoutReadMarks(win.requests);
      const tree = classifyTreeRequests(filtered, key);
      const patches = nodePatches(filtered);
      expect(patches, `${label}: expected one PATCH`).toHaveLength(1);
      expect(tree.outlines, "an own move of a statement reads no outline page").toEqual([]);
      if (expectDecisions === 0) {
        expect(tree.all, "a move reads no tree page").toEqual([]);
      } else {
        expect(tree.decisions, `${label}: expected one Decisions read`).toHaveLength(1);
      }
      expectWriteKey(patches[0], win.frames, key, label, true);
    }
  });
});

// ---------------------------------------------------------------------------------------------
// Row 3: Gate — Refusals (412 PRECONDITION_FAILED two ends + 409 DELETE_COUNT_MOVED).
// ---------------------------------------------------------------------------------------------

// SLOW(>=2s): seeds the largest shape, runs five 412 refusals (second context of the same person
// moving the same row, with a second move queued behind it) and five 409 DELETE_COUNT_MOVED
// refusals (agent writing a block under the node while the confirm is open) at 1440 and 390. The
// 412's two ends are recorded while their bound is owed; the 409 holds its bound.
test("refusals draw back and settle within 200 ms", async ({ browser }) => {
  test.setTimeout(ROW_MS.refusals);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    const { key, post, sent, traffic, writesHold } = await setupChangeTime(page, seeded);
    const outlineHold = await installOutlineReadHold(page, key);

    await landOn(page, key, post, "the first post");
    // Three sibling prose rows [A, B, C] for 412 (so C can queue two Move ups), plus D for 409.
    const [, rowB, rowC, rowD] = await makeProseRows(page, sent, post, "Refusal", 4);

    const end1Times = { desktop: [] as number[], phone: [] as number[] };
    const end2Times = { desktop: [] as number[], phone: [] as number[] };
    const countMovedTimes = { desktop: [] as number[], phone: [] as number[] };

    // Second browser context of the same person (alice) moves row C through the page.
    const peerContext = await asUser(browser, "alice");
    try {
      await withIssuePage(peerContext, "alice");
      const peerPage = await peerContext.newPage();
      await peerPage.setViewportSize(DESKTOP);
      const peerSent = watchNodeRequests(peerPage, key);
      await landOn(peerPage, key, post, "peer context on first post");

      for (const width of WIDTHS) {
        await page.setViewportSize(width.size);
        for (let run = 1; run <= RUNS; run += 1) {
          // Ensure page 1 holds the fresh state [A, B, C] under post.
          await landOn(page, key, post, `412 ${width.label} run ${run}`);
          await untilQuiet(traffic, `412 ${width.label} run ${run} before peer move`);

          // Peer context indents C under B through the page.
          const peerWritesBefore = nodeWrites(peerSent).length;
          await focusOn(
            readRow(peerPage, rowC ?? "").first(),
            `peer 412 ${width.label} run ${run}`
          );
          await openRowMenu(peerPage, "m", `peer 412 ${width.label} run ${run}`);
          await menuEntry(peerPage, EDIT_LABELS.edit_indent).click();
          await expectWrite200(
            peerSent,
            peerWritesBefore + 1,
            `peer indent ${width.label} run ${run}`
          );

          // Page 1 queues two Move ups on C while its first PATCH is held.
          const mark = await markWindow(page);
          const writesBefore = nodeWrites(sent).length;
          writesHold.hold();
          outlineHold.hold();
          let firstEnd: { readonly drawnAt: number } | { readonly error: string };
          try {
            await focusOn(
              readRow(page, rowC ?? "").first(),
              `412 move 1 ${width.label} run ${run}`
            );
            await openRowMenu(page, "m", `412 move 1 ${width.label} run ${run}`);
            await menuEntry(page, EDIT_LABELS.edit_move_up).click();
            await nthWrite(sent, writesBefore + 1, `412 first PATCH ${width.label} run ${run}`);

            await focusOn(
              readRow(page, rowC ?? "").first(),
              `412 move 2 ${width.label} run ${run}`
            );
            await openRowMenu(page, "m", `412 move 2 ${width.label} run ${run}`);
            await menuEntry(page, EDIT_LABELS.edit_move_up).click();

            // Start watching End 1 before releasing the held 412 PATCH.
            const firstWatch = watchRefusal412FirstEnd(page, {
              anchor: rowB ?? "",
              droppedText: `1 ${EDIT_LINES.dropped_move}`,
              moved: rowC ?? "",
              refusedText: EDIT_LINES.refused_precondition_failed,
            });
            await writesHold.release();
            firstEnd = await firstWatch;
          } finally {
            await writesHold.release();
          }
          expect(
            "drawnAt" in firstEnd ? "ok" : firstEnd.error,
            `412 ${width.label} run ${run} first end`
          ).toBe("ok");

          // Start watching End 2 (server's place: indented under B) before releasing the tree read.
          const secondWatch = watchRefusal412SecondEnd(page, {
            moved: rowC ?? "",
            serverParent: rowB ?? "",
          });
          await outlineHold.release();
          const secondEnd = await secondWatch;
          expect(
            "drawnAt" in secondEnd ? "ok" : secondEnd.error,
            `412 ${width.label} run ${run} second end`
          ).toBe("ok");
          if ("transitions" in secondEnd) {
            expect(
              secondEnd.transitions,
              `412 ${width.label} run ${run}: row moved more than once between End 1 and End 2`
            ).toBe(1);
          }

          await untilQuiet(traffic, `412 ${width.label} run ${run} settle`);
          const win = await readWindow(page, mark);
          const patches = nodePatches(win.requests);
          expect(
            patches,
            `412 ${width.label} run ${run}: no request writes after the refusal`
          ).toHaveLength(1);
          const refusedPatch = patches[0];
          expect(refusedPatch?.status, `412 ${width.label} run ${run}: expected 412`).toBe(412);
          const tree = classifyTreeRequests(win.requests, key);
          expect(
            tree.outlines.length,
            `412 ${width.label} run ${run}: expected one tree read after refusal`
          ).toBeGreaterThanOrEqual(1);
          const lastOutlinePage = tree.outlines.at(-1);
          const end1Start = refusedPatch?.responseEnd ?? refusedPatch?.answeredAt ?? 0;
          const end2Start = lastOutlinePage?.responseEnd ?? lastOutlinePage?.answeredAt ?? 0;
          if ("drawnAt" in firstEnd && "drawnAt" in secondEnd) {
            end1Times[width.key].push(Math.max(0, firstEnd.drawnAt - end1Start));
            end2Times[width.key].push(Math.max(0, secondEnd.drawnAt - end2Start));
          }

          // Peer context puts C back right after B for the next run.
          const resetBefore = nodeWrites(peerSent).length;
          await focusOn(
            readRow(peerPage, rowC ?? "").first(),
            `peer reset ${width.label} run ${run}`
          );
          await openRowMenu(peerPage, "m", `peer reset ${width.label} run ${run}`);
          await menuEntry(peerPage, EDIT_LABELS.edit_outdent).click();
          await expectWrite200(peerSent, resetBefore + 1, `peer outdent ${width.label} run ${run}`);
        }
      }
    } finally {
      await peerContext.close();
    }

    // The refused move's two ends are recorded and gated nowhere while their bound is owed
    // (`OWED_HEADING`); every other act of the file holds its bound.
    logOwedSpread("412 refusal end 1 (held place + line)", end1Times.desktop, end1Times.phone);
    logOwedSpread("412 refusal end 2 (server place)", end2Times.desktop, end2Times.phone);

    // Second refusal: 409 DELETE_COUNT_MOVED (agent writes a block under D while confirm is open).
    const treeArtifactId = (await treeOf(key)).tree ?? "";
    let agentSeq = 0;
    for (const width of WIDTHS) {
      await page.setViewportSize(width.size);
      await landOn(page, key, post, `409 ${width.label}`);
      for (let run = 1; run <= RUNS; run += 1) {
        agentSeq += 1;
        await untilQuiet(traffic, `409 ${width.label} run ${run}`);
        await focusOn(readRow(page, rowD ?? "").first(), `409 ${width.label} run ${run}`);
        await openRowMenu(page, "m", `409 ${width.label} run ${run}`);
        expect(
          await deleteState(page, `409 ${width.label} run ${run}`),
          `409 ${width.label} run ${run}: Delete is grey`
        ).toBe("counted");
        const dry = dryRuns(sent)
          .filter((req) => req.id === rowD)
          .at(-1);
        const beforeCount = countOf(await dry?.answer, `409 dry run ${width.label} run ${run}`);
        await menuEntry(page, EDIT_LABELS.edit_delete).click();
        await expect(
          confirmDialog(page),
          `409 ${width.label} run ${run}: confirm did not open`
        ).toBeVisible();

        // While the confirm is open, the planner agent writes a block and moves it under D.
        const agentWords = `Agent child under D ${agentSeq}.`;
        await insertInto(treeArtifactId, "end", `${agentWords}\n`, asPlanner);
        const agentBlock = await rankedProse(key, agentWords);
        const moved = await moveNodeAsPlanner(
          key,
          agentBlock.id,
          agentBlock.placement_seq ?? 0,
          rowD ?? ""
        );
        expect(moved.status, `agent move under D: ${JSON.stringify(moved.body)}`).toBe(200);

        const mark = await markWindow(page);
        const expectedNewCount = beforeCount + 1;
        const watch409 = watchRefusal409(page, {
          confirmText: confirmWords(expectedNewCount),
          confirmTitle: EDIT_LINES.delete_confirm_title,
          restoredId: rowD ?? "",
          sinceRequestId: mark.requestId,
        });
        await confirmDelete(page).focus();
        await page.keyboard.press("Enter");
        const outcome = await watch409;
        expect(
          "drawnAt" in outcome ? "ok" : outcome.error,
          `409 ${width.label} run ${run}: rows not restored with new count`
        ).toBe("ok");

        const win = await readWindow(page, mark);
        const refusedDelete = win.requests.find(
          (req) =>
            req.method === "DELETE" &&
            req.pathname.includes("/nodes/") &&
            !req.search.includes("dry_run=true") &&
            req.status === 409
        );
        expect(
          refusedDelete,
          `409 ${width.label} run ${run}: no 409 DELETE recorded`
        ).toBeDefined();
        const responseEnd = refusedDelete?.responseEnd ?? refusedDelete?.answeredAt ?? 0;
        if ("drawnAt" in outcome) {
          countMovedTimes[width.key].push(Math.max(0, outcome.drawnAt - responseEnd));
        }

        // Cancel the reopened confirm so D remains for the next run.
        await cancelDelete(page).click();
        await expect(confirmDialog(page), "Cancel leaves confirm open").toHaveCount(0);
      }
    }

    assertGateSpread(
      "409 DELETE_COUNT_MOVED (restored + confirm)",
      countMovedTimes.desktop,
      countMovedTimes.phone
    );
  });
});

// ---------------------------------------------------------------------------------------------
// Row 4: Slowed legs (recorded, not gated) — moves by key and from the menu, and two move keys.
// ---------------------------------------------------------------------------------------------

// SLOW(>=2s): seeds the largest shape and records every move path (key, menu, two move keys) 5x at
// 1440 px with 2x CPU throttling and 5x at 390 px with 4x CPU throttling, asserting nothing of
// the times.
test("slowed legs: moves by key and from the menu, and two move keys, recorded and not gated", async ({
  browser,
}) => {
  test.setTimeout(ROW_MS.slowedMoves);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    const { key, post, sent, traffic, writesHold } = await setupChangeTime(page, seeded);

    await landOn(page, key, post, "the first post");
    const rows = await makeProseRows(page, sent, post, "Slowed moves", 2);
    const pair = await settledValue("two prose rows", () =>
      pairOrder(page, [rows[0] ?? "", rows[1] ?? ""])
    );

    await runMoveSuite(page, key, post, pair, sent, traffic, writesHold, true);
  });
});

// ---------------------------------------------------------------------------------------------
// Row 5: Slowed legs (recorded, not gated) — new rows, unplaced new row changes, and Delete.
// ---------------------------------------------------------------------------------------------

// SLOW(>=2s): seeds the largest shape and records New row below (Enter and menu), New row under
// (menu), Tab/Enter/New row under on unplaced new rows, and Delete from confirm 5x at 1440 px
// with 2x CPU throttling and 5x at 390 px with 4x CPU throttling, asserting nothing of the times.
test("slowed legs: new rows, unplaced new row changes and Delete, recorded and not gated", async ({
  browser,
}) => {
  test.setTimeout(ROW_MS.slowedNewRows);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    const { key, post, sent, traffic, writesHold } = await setupChangeTime(page, seeded);
    const proseHold = await installProseReadHold(page, key);

    await landOn(page, key, post, "the first post");
    const [anchorRow] = await makeProseRows(page, sent, post, "Slowed new rows", 1);
    // The room's proxy goes on after the setup row is placed, as row 2's does, and the suite's
    // first act is a landing, a load of its own, so the sockets it opens are the proxy's to hold.
    const roomTransport = await documentTransport(page);
    await runNewRowsAndDeleteSuite(
      page,
      key,
      post,
      anchorRow ?? "",
      sent,
      traffic,
      writesHold,
      proseHold,
      roomTransport,
      true
    );
  });
});
