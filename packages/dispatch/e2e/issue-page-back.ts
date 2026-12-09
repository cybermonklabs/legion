/*
 * How the rows B10 to B13 of `e2e/issue-page-views.e2e.ts` read where the browser's Back leaves
 * the reader, and the writes another session makes while the reader is at the entry a press of
 * the Contents pane or the Outline sheet wrote (check `c-contents-back`; the design's part 3.3
 * and part 8 at version 98; the architect's ruling,
 * dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18).
 *
 * A row the reader had is a drawing (`Drawing`): its node and the group the view draws it in,
 * since Verification draws a check under each statement it serves, and the reader had one of
 * those drawings. The view's rows are read as B9's helpers read them (`rowAtColumnTop` and
 * `pressRowWords` of the rows file): each `[data-node-row]` of `[data-issue-page]` outside the
 * Contents pane and the heading line, in the document's order, which is the view's.
 *
 * What the rows write. On the seed itself, only blocks a row adds to the parent's spec or
 * Verification document for itself and deletes again (`writeStatements`, `writeChecks`), each
 * under an id of its own, as the planner, another session than the reader's: once a row has
 * taken them away and the server's reads hold none of them, the seed's documents hold what they
 * held before it, and a result recorded against such a check stands against no check of the
 * document. A write that cannot be taken back - an ask, which stays once asked, an answer, a
 * reply, and a comment's delete, which keeps the comment's row as its deleted line - goes to a
 * copy of the seed's parent the row writes for itself (`issue-page-views-seed.ts`'s
 * `writeViewsCopy`), and so do the decisions a row writes and deletes. Row A32 reads the view's
 * rows and writes the seed's spec through the same helpers: its one write of another session adds
 * a statement above the reader's row and deletes, in the same edit, one the row wrote below it.
 */

import { expect, type Page } from "@playwright/test";

import { blockNodeId, checkStanding } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  createAsk,
  createComment,
  deleteComment,
  editArtifact,
  getIssue,
  getIssueCoverage,
  getIssueDecisions,
  getIssueResults,
  handAskOn,
  listIssueAsks,
  recordCheckResult,
} from "./api";
import { asPlanner, HEAD_SHA, recorderActor } from "./issue-layout-seed-support";
import { requirementBlockId, specBlockRef } from "./issue-layout-seed-text";
import { settleAfter, type ViewSize } from "./issue-page-views";
import { OTHER_PERSON, type ViewsSeed } from "./issue-page-views-seed";
import { settledValue } from "./settled";
import { touchDrag } from "./touch";

// ---------------------------------------------------------------------------------------------
// The view's rows.

/** One drawing of a node's row in a view: the node, and the group the view draws it in
 *  (`[data-group]`: a Verification statement's own row or the checks that serve none, a part of
 *  Decisions), null where the view draws it in none. */
export interface Drawing {
  readonly id: string;
  readonly group: string | null;
}

/** A drawing where it stands: its top and foot on the screen, and its top in the document. */
export interface Placed extends Drawing {
  readonly top: number;
  readonly bottom: number;
  readonly docTop: number;
}

/** The view's rows as the page draws them now, around one drawing (`readRows`). */
export interface RowsReading {
  /** The view row's foot, which is the column's top. */
  readonly edge: number;
  /** The window's height. */
  readonly height: number;
  /** How far the page is scrolled. */
  readonly scroll: number;
  /** The row the focus is in, where it is in a row of the view. */
  readonly focused: Placed | null;
  /** The drawing asked for, where the view draws it. */
  readonly drawing: Placed | null;
  /** How many rows of the view stand before it, -1 where the view does not draw it. */
  readonly above: number;
  /** The rows of the view just before it and just after it, in the view's order. */
  readonly before: Drawing | null;
  readonly after: Drawing | null;
  /** The row at the column's top: the first row whose foot is under the view row's foot, which
   *  is the reader's place where no focused row stands on the screen (`readerPlaceNode()`). */
  readonly atTop: Placed | null;
}

/** What holds rows that are no rows of the view's column: the Contents pane, and the heading
 *  line that names a row under the view row. */
const OUTSIDE_THE_COLUMN = '[data-testid="issue-contents"], [data-heading-line]';

/** The view's rows around `drawing` (`RowsReading`), read until two reads a poll apart agree. */
export function readRows(page: Page, drawing: Drawing | null): Promise<RowsReading> {
  const args = { outside: OUTSIDE_THE_COLUMN, wanted: drawing };
  return settledValue("the view's rows", () =>
    page.evaluate(({ outside, wanted }) => {
      const round = (value: number) => Math.round(value * 10) / 10;
      const edge =
        document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
          .bottom ?? 0;
      const all = document.querySelectorAll<HTMLElement>("[data-issue-page] [data-node-row]");
      const rows = [...all].filter((row) => row.closest(outside) === null);
      const drawingOf = (row: HTMLElement) => ({
        group: row.closest("[data-group]")?.getAttribute("data-group") ?? null,
        id: row.getAttribute("data-node-id") ?? "",
      });
      const placed = (row: HTMLElement | undefined) => {
        if (row === undefined) return null;
        const box = row.getBoundingClientRect();
        return {
          ...drawingOf(row),
          bottom: round(box.bottom),
          docTop: round(box.top + window.scrollY),
          top: round(box.top),
        };
      };
      const at =
        wanted === null
          ? -1
          : rows.findIndex((row) => {
              const one = drawingOf(row);
              return one.id === wanted.id && one.group === wanted.group;
            });
      const active = document.activeElement?.closest<HTMLElement>("[data-node-row]") ?? undefined;
      const near = (row: HTMLElement | undefined) => (row === undefined ? null : drawingOf(row));
      return {
        above: at,
        after: at === -1 ? null : near(rows[at + 1]),
        atTop: placed(rows.find((row) => row.getBoundingClientRect().bottom > edge + 1)),
        before: at <= 0 ? null : near(rows[at - 1]),
        drawing: at === -1 ? null : placed(rows[at]),
        edge: round(edge),
        focused: active !== undefined && rows.includes(active) ? placed(active) : null,
        height: window.innerHeight,
        scroll: round(window.scrollY),
      };
    }, args)
  );
}

/** The ids of the rows the view draws in group `group` (`[data-group]`), in its order. */
export function rowsOfGroup(page: Page, group: string): Promise<string[]> {
  return settledValue(`the rows of the group ${group}`, () =>
    page.evaluate((id) => {
      const rows = document.querySelectorAll(
        `[data-issue-page] [data-group="${CSS.escape(id)}"] [data-node-row]`
      );
      return [...rows].map((row) => row.getAttribute("data-node-id") ?? "");
    }, group)
  );
}

/** The first drawing the view draws of node `id`, in its order, or null where it draws none. */
export function firstDrawing(page: Page, id: string): Promise<Drawing | null> {
  const args = { node: id, outside: OUTSIDE_THE_COLUMN };
  return settledValue(`the first drawing of ${id}`, () =>
    page.evaluate(({ node, outside }) => {
      const all = document.querySelectorAll<HTMLElement>(
        `[data-issue-page] [data-node-row][data-node-id="${CSS.escape(node)}"]`
      );
      const row = [...all].find((one) => one.closest(outside) === null);
      if (row === undefined) return null;
      return { group: row.closest("[data-group]")?.getAttribute("data-group") ?? null, id: node };
    }, args)
  );
}

/** How many of `ids` the view draws a row of now. */
export function drawnCount(page: Page, ids: readonly string[]): Promise<number> {
  return page.evaluate(
    (all) =>
      all.filter((id) => {
        const selector = `[data-issue-page] [data-node-row][data-node-id="${CSS.escape(id)}"]`;
        return document.querySelector(selector) !== null;
      }).length,
    [...ids]
  );
}

/** How far under the top of the row of `first` the top of the row of `second` stands, each its
 *  first drawing: the room one row of their kind takes in the view, its gap below it included. */
export function pitchOf(page: Page, first: string, second: string): Promise<number> {
  return settledValue(`how far the row of ${second} stands under the row of ${first}`, () =>
    page.evaluate(
      ([one, two]) => {
        const top = (id: string) => {
          const selector = `[data-issue-page] [data-node-row][data-node-id="${CSS.escape(id)}"]`;
          return document.querySelector(selector)?.getBoundingClientRect().top ?? Number.NaN;
        };
        return Math.round(top(two) - top(one));
      },
      [first, second]
    )
  );
}

/** Whether the row of `placed` stands off the screen: wholly above the column's top, or below
 *  the window's foot. */
export function offScreen(placed: Placed, reading: RowsReading): boolean {
  return placed.bottom <= reading.edge || placed.top >= reading.height;
}

/** A drawing as a failure names it. */
export function drawingName(drawing: Drawing | null): string {
  if (drawing === null) return "no row";
  return drawing.group === null || drawing.group === drawing.id
    ? drawing.id
    : `${drawing.id} under ${drawing.group}`;
}

/** Whether `one` and `other` are the same drawing. */
export function sameDrawing(one: Drawing | null, other: Drawing | null): boolean {
  return one !== null && other !== null && one.id === other.id && one.group === other.group;
}

/** What is wrong with where Back left the focus, for a landing that puts `expected` at `top` with
 *  the focus on it, within `bound` px; undefined where it holds. */
export function landingFailure(
  focused: Placed | null,
  expected: Drawing,
  top: number,
  bound: number
): string | undefined {
  if (focused === null || !sameDrawing(focused, expected)) {
    const at = focused === null ? "" : ` at ${focused.top} px`;
    return `the focus is on ${drawingName(focused)}${at}, not on ${drawingName(expected)}`;
  }
  const moved = focused.top - top;
  if (Math.abs(moved) <= bound) return undefined;
  return `${drawingName(expected)} has the focus at ${focused.top} px, ${Math.round(moved)} px off the ${top} px it stood at, past the ${bound} px it may move`;
}

// ---------------------------------------------------------------------------------------------
// The reader's own acts.

// Blink's touch_adjustment.cc widens a touch to at least 20 CSS px
// (kMinAdjustmentSizeDip), so a link up to 10 px away can take the tap.
const TOUCH_ADJUSTMENT_REACH = 10;

/**
 * The reader's press, by touch or with a mouse as `size` gives, on a point of a row's own words
 * that stands on the screen: in text of the row's own and not of a row inside it, outside every
 * link and button, within `within` (a selector read under the row, such as a check's facts)
 * where it is given, 40 px or more under the view row and over the box at the foot, at a point
 * the row answers (`elementFromPoint`), so nothing drawn over it takes the press. By touch,
 * no link or button's hit area may stand within `TOUCH_ADJUSTMENT_REACH` of the point either.
 * The row is `drawing`, or with `another`, the first row after it in the view's order, else
 * before it, that holds no row, is no row around it and has such a point. Answers the drawing
 * pressed, or null where no such point stands.
 */
export async function pressRow(
  page: Page,
  size: ViewSize,
  drawing: Drawing,
  options: { readonly another?: boolean; readonly within?: string } = {}
): Promise<Drawing | null> {
  // The point is read once two reads agree (`settledValue`): a row still being laid out answers
  // another point, or none, from one read to the next, and the press would miss its words.
  const point = await settledValue("where the row's words stand to be pressed", () =>
    page.evaluate(
      ({ another, outside, touch, touchReach, wanted, within }) => {
        const edge =
          document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
            .bottom ?? 0;
        const box = document.querySelector("[data-issue-composer]");
        const foot =
          box?.checkVisibility() === true
            ? Math.min(window.innerHeight, box.getBoundingClientRect().top)
            : window.innerHeight;
        const all = document.querySelectorAll<HTMLElement>("[data-issue-page] [data-node-row]");
        const rows = [...all].filter((row) => row.closest(outside) === null);
        const drawingOf = (row: HTMLElement) => ({
          group: row.closest("[data-group]")?.getAttribute("data-group") ?? null,
          id: row.getAttribute("data-node-id") ?? "",
        });
        const touchIsClear = (x: number, y: number) => {
          // Hit-testing sees a control's ::after area as the control itself, including its
          // 44 px touch target. The grid also leaves room for Blink's touch adjustment.
          for (let dx = -touchReach; dx <= touchReach; dx += 2) {
            for (let dy = -touchReach; dy <= touchReach; dy += 2) {
              const hit = document.elementFromPoint(x + dx, y + dy);
              if (hit !== null && hit.closest("a, button") !== null) return false;
            }
          }
          return true;
        };
        const pointIn = (row: HTMLElement) => {
          const scopes = within === null ? [row] : [...row.querySelectorAll<HTMLElement>(within)];
          for (const scope of scopes) {
            const walker = document.createTreeWalker(scope, NodeFilter.SHOW_TEXT);
            for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
              const owner = text.parentElement;
              if (owner === null || (text.textContent ?? "").trim().length < 3) continue;
              if (owner.closest("a, button") !== null || owner.closest("[data-node-row]") !== row)
                continue;
              const range = document.createRange();
              range.selectNodeContents(text);
              for (const line of range.getClientRects()) {
                if (line.width < 8 || line.top < edge + 40 || line.bottom > foot - 8) continue;
                const y = line.top + line.height / 2;
                for (let x = line.left + 4; x <= line.right - 4; x += 2) {
                  if (
                    row.contains(document.elementFromPoint(x, y)) &&
                    (!touch || touchIsClear(x, y))
                  )
                    return { x, y };
                  if (!touch) break;
                }
              }
            }
          }
          return null;
        };
        const at = rows.findIndex((row) => {
          const one = drawingOf(row);
          return one.id === wanted.id && one.group === wanted.group;
        });
        const own = rows[at];
        if (own === undefined) return null;
        const leaf = (row: HTMLElement) =>
          !row.contains(own) && !own.contains(row) && row.querySelector("[data-node-row]") === null;
        const around = [...rows.slice(at + 1), ...rows.slice(0, at).reverse()];
        const candidates = another ? around.filter(leaf) : [own];
        for (const row of candidates) {
          const found = pointIn(row);
          if (found !== null) return { ...drawingOf(row), ...found };
        }
        return null;
      },
      {
        another: options.another === true,
        outside: OUTSIDE_THE_COLUMN,
        touch: size.touch,
        touchReach: TOUCH_ADJUSTMENT_REACH,
        wanted: drawing,
        within: options.within ?? null,
      }
    )
  );
  if (point === null) return null;
  await settleAfter(page, async () => {
    if (size.touch) await page.touchscreen.tap(point.x, point.y);
    else await page.mouse.click(point.x, point.y);
  });
  return { group: point.group, id: point.id };
}

/**
 * The reader's own scroll down the page, by a finger by touch and a turn of the wheel over the
 * column with a mouse, until the row of `drawing` stands wholly above the column's top, each
 * gesture read once the page has come to rest (`readRows`). It moves no focus. Fails where the
 * page stops drawing the row or no gesture takes it off the screen.
 */
export async function scrollPast(page: Page, size: ViewSize, drawing: Drawing): Promise<void> {
  const column = await settledValue("where the column stands", () =>
    page.getByTestId("issue-column").boundingBox()
  );
  const x = column === null ? size.width / 2 : column.x + column.width / 2;
  for (let gesture = 0; gesture < 8; gesture += 1) {
    const reading = await readRows(page, drawing);
    const row = reading.drawing;
    if (row === null) {
      throw new Error(`the page drew no row of ${drawingName(drawing)} as the reader scrolled`);
    }
    if (row.bottom <= reading.edge) return;
    const by = Math.min(row.bottom - reading.edge + 120, reading.height - reading.edge - 160);
    const from = reading.height - 100;
    if (size.touch) {
      await touchDrag(page, { x, y: from }, { x, y: from - by }, 0);
    } else {
      await page.mouse.move(x, reading.height / 2);
      await page.mouse.wheel(0, by);
    }
  }
  throw new Error(
    `eight gestures did not scroll the row of ${drawingName(drawing)} off the screen`
  );
}

/** The name under which `watchFocusBehindSheet` keeps what it saw on the page's window. */
const BEHIND_SHEET = "backRowsFocusedBehindSheet";

/**
 * Watches, from now until the page's document goes, every focus a row of the view takes while
 * the Outline sheet stands open over it, and answers a read of the rows it saw so, by their node
 * ids: a Back that lands the reader's row while the sheet is still open focuses a row behind it
 * (the design's part 3.3, ruling 3).
 */
export async function watchFocusBehindSheet(page: Page): Promise<() => Promise<string[]>> {
  await page.evaluate((key) => {
    const seen: string[] = [];
    Reflect.set(window, key, seen);
    document.addEventListener(
      "focusin",
      (event) => {
        const row =
          event.target instanceof Element
            ? event.target.closest("[data-issue-page] [data-node-row]")
            : null;
        const sheet = document.querySelector('[data-testid="issue-outline-sheet"]');
        if (row !== null && sheet?.checkVisibility({ visibilityProperty: true }) === true) {
          seen.push(row.getAttribute("data-node-id") ?? "");
        }
      },
      true
    );
  }, BEHIND_SHEET);
  return () =>
    page.evaluate((key) => {
      const seen: unknown = Reflect.get(window, key);
      return Array.isArray(seen) ? seen.map(String) : ["the watch of the sheet is gone"];
    }, BEHIND_SHEET);
}

// ---------------------------------------------------------------------------------------------
// Another session's writes.

/** What another session's write added to a view: the node of each row it added, in order, and,
 *  where it can be taken back, the write that does, which waits until the server's reads hold
 *  none of it. */
export interface Written {
  readonly nodes: readonly string[];
  readonly remove?: () => Promise<void>;
}

/** Where blocks go in their document: after or before one block (`block:<id>`), or at `end`. */
export type BlockPlace = { readonly after: string } | { readonly before: string };

/** The block id a block's node id names (`blockNodeId`'s other half). */
export function blockOf(node: string): string {
  return node.slice(node.indexOf("#b-") + 3);
}

/** The kinds of block a row writes, each read back by the read that holds it. */
type BlockKind = "check" | "decision" | "statement";

/** The block ids of `kind` the server's own read of issue `key` holds now. */
async function heldBlocks(key: string, kind: BlockKind): Promise<ReadonlySet<string>> {
  if (kind === "statement") {
    return new Set(((await getIssueCoverage(key)).requirements ?? []).map((one) => one.block_id));
  }
  if (kind === "check") {
    return new Set(((await getIssueResults(key)).checks ?? []).map((one) => one.block_id));
  }
  return new Set(
    ((await getIssueDecisions(key)).entries ?? []).flatMap((one) =>
      one.document === null ? [] : [one.document.block_id]
    )
  );
}

/** Waits until the server's read of `kind` holds each of `blocks` (`held`), or none of them. */
async function awaitBlocks(
  key: string,
  kind: BlockKind,
  blocks: readonly string[],
  held: boolean
): Promise<void> {
  await expect
    .poll(
      async () => {
        const now = await heldBlocks(key, kind);
        return blocks.every((block) => now.has(block) === held);
      },
      {
        message: `${key}'s ${kind} read does not ${held ? "hold" : "drop"} ${blocks.join(", ")}`,
        timeout: 60_000,
      }
    )
    .toBe(true);
}

/** Writes the blocks `markdown` gives, one for each of `count` new ids, into `kind`'s document of
 *  `seed` at `at`, as the planner, in one edit that deletes the blocks of `deleted` too, and waits
 *  until the server's read holds the new blocks and none of `deleted`. Taking the new blocks back
 *  deletes those the read still holds, since another write may have deleted some of them (row
 *  A32's), and waits until it holds none. */
async function writeBlocks(
  seed: ViewsSeed,
  kind: BlockKind,
  at: BlockPlace,
  count: number,
  markdown: (block: string, index: number) => string,
  deleted: readonly string[] = []
): Promise<Written> {
  const issue = await getIssue(seed.key);
  const artifact =
    (kind === "check" ? issue.verification_artifact_id : issue.primary_artifact_id) ?? "";
  const slug = kind === "check" ? seed.slugs.verification : seed.slugs.spec;
  // An id of the row's own, which no seed and no other row writes.
  const blocks = Array.from({ length: count }, () => `back-${crypto.randomUUID()}`);
  await editArtifact(
    artifact,
    {
      ops: [
        { ...at, markdown: `${blocks.map(markdown).join("\n\n")}\n`, op: "insert" },
        ...deleted.map((block) => ({ block, op: "delete" as const })),
      ],
      summary: "Another session writes while the reader is away",
    },
    asPlanner
  );
  await awaitBlocks(seed.key, kind, blocks, true);
  if (deleted.length > 0) await awaitBlocks(seed.key, kind, deleted, false);
  return {
    nodes: blocks.map((block) => blockNodeId(slug, block)),
    remove: async () => {
      const held = await heldBlocks(seed.key, kind);
      const left = blocks.filter((block) => held.has(block));
      if (left.length === 0) return;
      await editArtifact(
        artifact,
        {
          ops: left.map((block) => ({ block, op: "delete" })),
          summary: "Another session takes its rows away",
        },
        asPlanner
      );
      await awaitBlocks(seed.key, kind, left, false);
    },
  };
}

/** Statements the planner writes into the spec of `seed` at `at`, one for each of `words`; the
 *  same edit deletes the statements of `gone` (their nodes), so one read of the page draws both
 *  changes (row A32). */
export function writeStatements(
  seed: ViewsSeed,
  at: BlockPlace,
  words: readonly string[],
  gone: readonly string[] = []
): Promise<Written> {
  return writeBlocks(
    seed,
    "statement",
    at,
    words.length,
    (block, index) => `:::requirement{#${block}}\n${words[index]}\n:::`,
    gone.map(blockOf)
  );
}

/** Checks the planner writes into the Verification document of `seed` at `at`, one for each of
 *  `checks`, each serving the statement of its number or, at null, none. */
export function writeChecks(
  seed: ViewsSeed,
  at: BlockPlace,
  checks: readonly { readonly words: string; readonly serves: number | null }[]
): Promise<Written> {
  return writeBlocks(seed, "check", at, checks.length, (block, index) => {
    const check = checks[index];
    const serves =
      check === undefined || check.serves === null
        ? ""
        : ` serves="${specBlockRef(seed.key, requirementBlockId(check.serves))}"`;
    return (
      `:::check{#${block}${serves} surface="browser" run="bun run e2e" when="before_merge"` +
      ` negative_control="Draw no row and the run fails."}\n${check?.words ?? ""}\n:::`
    );
  });
}

/** Agent decisions the planner writes at the end of the spec of the copy `seed`, one for each of
 *  `words`, tied to statement `shapes` or untied at null, and waits until each waits for review. */
export async function writeDecisions(
  seed: ViewsSeed,
  words: readonly string[],
  shapes: number | null
): Promise<Written> {
  const shaped = shapes === null ? null : specBlockRef(seed.key, requirementBlockId(shapes));
  const written = await writeBlocks(
    seed,
    "decision",
    { after: "end" },
    words.length,
    (block, index) =>
      `:::decision{#${block}${shaped === null ? "" : ` shaped="${shaped}"`}}\n## ${words[index]}\n\n` +
      `${words[index]} holds while the reader is away.${shaped === null ? "" : ` Shapes ${shaped}.`}\n:::`
  );
  const blocks = new Set(written.nodes.map(blockOf));
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(seed.key)).entries ?? []).filter(
          (one) => one.waiting_review && blocks.has(one.document?.block_id ?? "")
        ).length,
      { message: `${seed.key}'s new decisions do not all wait for review`, timeout: 60_000 }
    )
    .toBe(words.length);
  return written;
}

/** A pass the recorder records against the check of node `node` of `seed`, which takes it out of
 *  No result, and waits until the server's results read holds it so. */
export async function recordPass(seed: ViewsSeed, node: string): Promise<void> {
  const check = blockOf(node);
  await recordCheckResult(
    seed.key,
    {
      check,
      commit: HEAD_SHA,
      failed: 0,
      negative_control: "Removed the row's state and the run failed.",
      observed: "run 1: 1 passed",
      role: "tester",
      run: "bun run e2e",
      surface: "browser",
      verdict: "pass",
    },
    { actor: recorderActor, as: "agent" }
  );
  await expect
    .poll(
      async () => {
        const read = ((await getIssueResults(seed.key)).checks ?? []).find(
          (one) => one.block_id === check
        );
        return read === undefined ? "no check" : checkStanding(read).state;
      },
      { message: `${seed.key}'s check ${check} still stands with no result`, timeout: 60_000 }
    )
    .not.toBe("no-result");
}

/** Open questions the planner asks on the copy `seed`, one for each of `questions`, each handed
 *  to the other person, as the seed hands its own, so none waits on the reader. */
export async function askQuestions(
  seed: ViewsSeed,
  questions: readonly string[]
): Promise<Written> {
  const ids: string[] = [];
  for (const question of questions) {
    const ask = await createAsk(seed.key, { question, urgency: "med" }, asPlanner);
    await handAskOn(ask.id, OTHER_PERSON);
    ids.push(ask.id);
  }
  return { nodes: ids };
}

/** The node of the open question of the copy `seed` that asks `question`: the ask's own id, which
 *  an ask no document's block holds is drawn under. */
export async function questionNode(seed: ViewsSeed, question: string): Promise<string> {
  const ask = (await listIssueAsks(seed.key)).find((one) => one.question === question);
  if (ask === undefined) throw new Error(`${seed.key} holds no question "${question}"`);
  return ask.id;
}

/** The other person's answer to the open question of the copy `seed` drawn as node `node`, which
 *  takes it out of the open questions. */
export async function answerAsOther(seed: ViewsSeed, node: string): Promise<void> {
  const ask = (await listIssueAsks(seed.key)).find(
    (one) => one.id === node || (one.block_id != null && node.endsWith(`#b-${one.block_id}`))
  );
  if (ask === undefined) throw new Error(`${seed.key} holds no question drawn as ${node}`);
  await answerAsk(
    ask.id,
    { expected_edited_at: null, selected: [], text: "No." },
    { login: OTHER_PERSON }
  );
}

/** Comments the other person writes on the copy `seed`, one for each of `bodies`, each a reply to
 *  comment `to` where it is given and a thread of its own otherwise; taking them back deletes
 *  each. */
export async function commentAsOther(
  seed: ViewsSeed,
  bodies: readonly string[],
  to?: string
): Promise<Written> {
  const ids: string[] = [];
  for (const body of bodies) {
    const input = to === undefined ? { body } : { body, reply_to: to };
    ids.push((await createComment(seed.key, input, { login: OTHER_PERSON })).id);
  }
  return {
    nodes: ids,
    remove: async () => {
      for (const id of ids) await deleteComment(id, { login: OTHER_PERSON });
    },
  };
}

/** Rows a case writes for itself before the view loads (`write`), which another session's write
 *  then takes out of the view: `takeBack` takes them back once, so a case calls it as that write,
 *  and again where it ends, which takes back what it wrote where the case did not. */
export interface OwnRows {
  /** The node of each row written, once `prepare` has written them. */
  readonly nodes: () => readonly string[];
  readonly prepare: () => Promise<void>;
  readonly takeBack: () => Promise<void>;
}

/** The rows `write` writes for one case (`OwnRows`). */
export function ownRows(write: () => Promise<Written>): OwnRows {
  let written: Written | undefined;
  let taken = false;
  return {
    nodes: () => written?.nodes ?? [],
    prepare: async () => {
      written = await write();
    },
    takeBack: async () => {
      if (taken || written === undefined) return;
      taken = true;
      await written.remove?.();
    },
  };
}
