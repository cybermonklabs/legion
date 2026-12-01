/** The rows seed a whole issue through the API and read its views at their own addresses with
 *  the new issue page on: the server answers the views' reads, which one row holds and refuses
 *  with `page.route`, and the views and Details are drawn from those answers. */

/*
 * Piece 6 of part N: the row of the views' loading line and the row of Details following the
 * focused row of every view, moved here out of part N's `e2e/issue-page-n.e2e.ts` under their
 * titles, the row that every view draws its content at one width (R24), the row that each view
 * keeps its phone column below 762 px (R24), and the row that a view opens at the top of the page
 * and a row's editor draws its text inset from its border (R1). Each reads the new page turned
 * on (`phase`).
 * The helpers they share with piece 7 are `e2e/issue-page-n-documents.ts`'s, R7's seed with long
 * counts (`seedLongCounts`) among them, and the hold of a view's reads (`holdReads`), which part
 * N's colour row reads too, and the phone columns' table (`PHONE_COLUMNS`) are
 * `e2e/issue-page-n.ts`'s.
 */

import {
  CONTENT_COLUMN_ATTRIBUTE,
  type ContentColumn,
} from "../web/src/features/issue-page/content-column";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  PRESET_ORDER,
  STATE_LINES,
  sentenceCase,
} from "../web/src/features/issue-page/page-words";
import { VIEW_LOADING } from "../web/src/features/issue-page/view-loading-line";
import { nextFrames } from "./frames";
import { seedWholeIssue } from "./issue-layout-seed";
import { contentsPane, filterRow, gotoIssue, issuePage, openDetails, phase } from "./issue-page";
import { DESKTOP, nodeRows, PHONE } from "./issue-page-g";
import { caretInNode, focusedNodeId, openPreset, outlineRows, pickPreset } from "./issue-page-i";
import { focusedNodeFacts } from "./issue-page-m";
import { holdReads, PHONE_COLUMNS, type PhoneColumn, type PhoneView } from "./issue-page-n";
import {
  expectActiveControl,
  firstDocumentLink,
  identityBlock,
  openedEditor,
  openPageState,
  rowSelector,
  seedLongCounts,
  stateName,
  VIEWS_FOCUS,
} from "./issue-page-n-documents";
import { viewportAt } from "./issue-page-p";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { type ApiRequests, expectLoadSettled, watchApiRequests } from "./traffic";

// c-view-waiting. Hold the view's real API requests before opening its address. The
// assertion of the status is the first reading of the view, not a wait for any row. Threads
// waits for All's three pages and for the reads of its rows' marks; of those the reader's login
// is the app's sign-in check, which the app answers before it draws any page (`AuthGate`), so the
// row holds the other three: the reader's unread replies, the reader's state and the issue's
// events.
// SLOW(>=2s): ten opens of a seeded issue's views, five of them with a refused first read; at
// part N's head, before Threads joined it, CI measured this file's two rows at 19.4 s and 27.8 s
// (run 46166328701, chromium).
test("a view that waits for its reads says what it waits for", async ({ browser }) => {
  // Ten cold opens of a seeded issue, including five first-read failures with query retries.
  test.setTimeout(150_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const issue = `/api/v1/issues/${seeded.key}`;
    const spec = `/api/v1/artifacts/${seeded.specArtifactId}/blocks`;
    const plan = `/api/v1/artifacts/${seeded.planArtifactId}/blocks`;
    const verification = `/api/v1/artifacts/${seeded.verificationArtifactId}/blocks`;
    const coverage = `${issue}/coverage`;
    const results = `${issue}/results`;
    const decisions = `${issue}/decisions`;
    const asks = `${issue}/asks`;
    const comments = `${issue}/comments`;
    const messages = `${issue}/messages`;
    const events = `${issue}/events`;
    const replies = "/api/v1/me/replies";
    const state = "/api/v1/me/state";
    const views = [
      {
        body: "[data-spec-body]",
        failed: STATE_LINES.statements_unreadable,
        loading:
          "Loading which checks serve each statement, the statements, the results, the verification document, the decisions and the questions…",
        reads: [coverage, spec, results, verification, decisions, asks],
        ready: "[data-spec-statement]",
        view: "spec",
      },
      {
        body: "[data-verification-body]",
        failed: STATE_LINES.coverage_unreadable,
        loading: "Loading which checks serve each statement and the checks' results…",
        reads: [coverage, results, verification],
        ready: "[data-verification-check]",
        view: "verification",
      },
      {
        body: "[data-plan-body]",
        failed: STATE_LINES.plan_unreadable,
        loading: "Loading the plan and the spec…",
        reads: [plan, spec],
        ready: "[data-plan-bar-row]",
        view: "plan",
      },
      {
        body: "[data-decisions-body]",
        failed: STATE_LINES.issue_decisions_unreadable,
        loading: "Loading the decisions and the questions…",
        reads: [decisions, asks],
        ready: '[data-decisions-part="open_questions"] [data-node-row]',
        view: "decisions",
      },
      {
        body: "[data-thread-list]",
        failed: ANSWER_LINES.threads_unreadable,
        loading: "Loading the threads…",
        reads: [comments, messages, asks, replies, state, events],
        ready: "[data-thread-row]",
        view: "threads",
      },
    ] as const;
    for (const { body, failed, loading, reads, ready, view } of views) {
      await test.step(PRESET_NAMES[view], async () => {
        const slot = issuePage(page).locator(body);
        const status = slot.getByRole("status").and(slot.locator(VIEW_LOADING));
        const held = await holdReads(page, reads);
        try {
          await openPreset(page, seeded.key, view);
          await expect(status, "the view was blank while its reads were out").toBeVisible({
            timeout: 1_000,
          });
          await expect(status).toHaveText(loading, { timeout: 1_000 });
          await expect(outlineRows(page)).toHaveCount(0);
          await expect
            .poll(() => reads.every((read) => held.seen.has(read)), {
              message: "the page did not ask for every held read",
            })
            .toBe(true);
          await held.release();
          await expect(
            slot.locator(ready).first(),
            "the view did not draw after its reads answered"
          ).toBeVisible();
          await expect(status).toHaveCount(0);
        } finally {
          await held.release();
        }

        // A new page load has no cached answer, so this failure replaces the loading line.
        const refusedRead = ({ pathname }: URL) => pathname === reads[0];
        const refuse = (route: Route) =>
          route.fulfill({ json: { code: "SERVER_ERROR", error: "unreadable" }, status: 500 });
        await page.route(refusedRead, refuse);
        try {
          await openPreset(page, seeded.key, view);
          const line = slot.locator("[data-failed-read]").filter({ hasText: failed });
          await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
          await expect(status).toHaveCount(0);
        } finally {
          await page.unroute(refusedRead, refuse);
        }
      });
    }
  });
});

/** Waits until the focus is on a row other than `from` (none, the first time), and Details' "The row
 *  you are on" names that row's node and its kind, and answers the row's node. A key that moved
 *  nothing, or a move Details did not follow, fails with `where`. */
async function expectDetailsFollowsRow(
  page: Page,
  from: string | null,
  where: string
): Promise<string> {
  const seen: { row: string | null } = { row: null };
  await expect
    .poll(
      async () => {
        seen.row = await focusedNodeId(page);
        const named = await focusedNodeFacts(page).getAttribute("data-focused-node");
        if (seen.row === null) return "the focus is on no row";
        if (seen.row === from) return `the focus did not leave ${from}`;
        return seen.row === named
          ? "follows"
          : `the focus is on ${seen.row} and Details names ${named}`;
      },
      { message: where }
    )
    .toBe("follows");
  const at = seen.row ?? "";
  // The Verification view's first row is the issue's own summary, which carries no kind of node:
  // the focused row is then the issue itself, whose facts name its title after "Issue:".
  const type = await page.locator(rowSelector(at)).first().getAttribute("data-node-type");
  const kind = NODE_TYPE_NAMES[(type ?? "issue") as keyof typeof NODE_TYPE_NAMES];
  expect(
    kind,
    `${where}: the row of ${at} is of kind ${type}, which the page has no word for`
  ).toBeDefined();
  const named = `${CONTROL_LABELS.node_kind}:\\s*${sentenceCase(kind ?? "")}`;
  await expect(
    focusedNodeFacts(page),
    `${where}: Details does not name the kind of ${at}`
  ).toContainText(new RegExp(`(?:${named}|${sentenceCase(NODE_TYPE_NAMES.issue)}:)`, "u"));
  return at;
}

// R14 (INV-4, `VIEWS_FOCUS`): under every view the row that holds the focus is part F's focused
// node, as the outline's row is, so Details' facts of 'The row you are on' follow `j` and `k`.
// Details draws a node's kind and whether it stands, and the issue's own title: no first line of
// a node, so the node and its kind are what the row reads.
// SLOW(>=2s): four views of a seeded issue, each opened at its address beside Details, and four
// rows read in each.
test("Details follows the focused row of every view", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    for (const preset of VIEWS_FOCUS) {
      const view = `the ${PRESET_NAMES[preset]} view`;
      await gotoIssue(page, presetPath(seeded.key, preset));
      await expectActiveControl(page, preset);
      await expect
        .poll(() => nodeRows(page).count(), { message: `${view} draws too few rows` })
        .toBeGreaterThan(3);
      await openDetails(page);
      await page.locator('[data-node-row][tabindex="0"]').first().focus();
      let at = await expectDetailsFollowsRow(page, null, `${view}, on its first row`);
      for (const key of ["j", "j", "k"]) {
        await page.keyboard.press(key);
        at = await expectDetailsFollowsRow(page, at, `${view}, after ${key}`);
      }
    }
  });
});

/** Where one box stands across the window: its left and right edges, in CSS pixels. */
interface Edges {
  readonly left: number;
  readonly right: number;
}

/** One view's content column as the row of one content width reads it: the name a failure gives
 *  the view, where its column stands, and where the width inside the page's inset stands on the
 *  same page. */
interface ColumnReading {
  readonly column: Edges;
  readonly inside: Edges;
  readonly name: string;
}

/** How wide `edges` are. */
function widthOf(edges: Edges): number {
  return edges.right - edges.left;
}

/** A length or an x as a failure names it: `1080.0`. */
function px(value: number): string {
  return value.toFixed(1);
}

/** Where `edges` stand across the window, as the row's note names them: `98.0-1398.0`. */
function spanOf(edges: Edges): string {
  return `${px(edges.left)}-${px(edges.right)}`;
}

/** The content column `column` marks (`CONTENT_COLUMN_ATTRIBUTE`): a view's own, a document's
 *  opened in place of the outline, or the box at Conversation's foot. */
function contentColumnOf(page: Page, column: ContentColumn): Locator {
  return issuePage(page).locator(`[${CONTENT_COLUMN_ATTRIBUTE}="${column}"]`);
}

/** Where `box` stands across the window once it is drawn; `what` names it for the failure. */
async function edgesOf(box: Locator, what: string): Promise<Edges> {
  await expect(box, `${what} is not drawn`).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
  const drawn = await box.boundingBox();
  if (drawn === null) throw new Error(`${what} draws no box`);
  return { left: drawn.x, right: drawn.x + drawn.width };
}

/** Where the width inside the page's inset stands: the view row's content box. The row runs
 *  across the page inside the inset, and with Details shut nothing pads its content. */
function insideTheInset(page: Page): Promise<Edges> {
  return filterRow(page).evaluate((row) => {
    const box = row.getBoundingClientRect();
    const style = getComputedStyle(row);
    return {
      left:
        box.left + Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.paddingLeft),
      right:
        box.right -
        Number.parseFloat(style.borderRightWidth) -
        Number.parseFloat(style.paddingRight),
    };
  });
}

// R24: every view draws its content by one rule, the whole width inside the page's inset with no
// maximum, so the page's edges stand still as the reader changes views. On R7's seed with long
// counts (`seedLongCounts`), with Details shut, at 1024 px, 1440 px and 3840 px, each control of the view
// row is turned on at its address, and the issue's spec, the first row of Documents' list, is
// opened from the list by a press, so its address carries Documents' state. Once the page has
// stopped reading, the row reads the edges of each view's content column
// (`CONTENT_COLUMN_ATTRIBUTE`). Every view but Conversation draws its column at Dashboard's width
// and left edge, within 1 px, and that width is the width inside the inset, read off the view row,
// at every window width. On Conversation, the Contents pane starts at the other views' left
// edge, and its outline and the box at its foot end at their right edge, within 1 px. The views are
// compared first, at 1024 px first and in the row's order, so a view that draws a width of its own
// fails first, by its name.
// SLOW(>=2s): R7's seed with fifteen answered remarks, and at each of three widths nine loads,
// each waited out until the page has stopped reading for 1.5 s.
test("every view draws its content at one width", async ({ browser }) => {
  test.setTimeout(450_000);
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    /** Waits until the page has stopped reading and has drawn what the reads gave, then reads where
     *  `column` stands and where the width inside the inset stands. `name` names the view and `at`
     *  the width, for a failure. */
    const readColumn = async (
      name: string,
      column: ContentColumn,
      at: string
    ): Promise<ColumnReading> => {
      await expectLoadSettled(settling);
      await nextFrames(page);
      return {
        column: await edgesOf(contentColumnOf(page, column), `${at}, ${name}'s content column`),
        inside: await insideTheInset(page),
        name,
      };
    };
    for (const width of [1024, DESKTOP.width, 3840]) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      // Every view but Conversation, in the row's order, and the spec opened from Documents'
      // list. Every load draws Details shut.
      const views: ColumnReading[] = [];
      for (const preset of PRESET_ORDER) {
        if (preset === "conversation") continue;
        const state = { kind: "view", preset } as const;
        await openPageState(page, seeded.key, state);
        views.push(await readColumn(stateName(state), preset, at));
        if (preset !== "documents") continue;
        // The list's first row is the issue's spec (`DocumentsList.tsx` sorts it first), opened
        // by a press as a reader opens it.
        await firstDocumentLink(page).click();
        await expect(
          openedEditor(page),
          `${at} the spec opened from Documents' list draws no words`
        ).toContainText(/\S/u);
        views.push(await readColumn("the spec opened from Documents' list", "document", at));
      }
      await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
      await expectLoadSettled(settling);
      await nextFrames(page);
      const pane = await edgesOf(contentsPane(page), `${at}, Conversation's Contents pane`);
      const outline = await edgesOf(
        contentColumnOf(page, "conversation"),
        `${at}, Conversation's outline`
      );
      const foot = await edgesOf(
        contentColumnOf(page, "foot"),
        `${at}, the box at Conversation's foot`
      );
      const measured = [
        ...views.map((view) => `${view.name} ${spanOf(view.column)}`),
        `Conversation's Contents pane ${spanOf(pane)}, outline ${spanOf(outline)}, foot ${spanOf(foot)}`,
      ].join("; ");
      test.info().annotations.push({ description: `${at}: ${measured}`, type: "content-column" });

      const [first, ...rest] = views;
      if (first === undefined) throw new Error(`${at} the row read no view`);
      for (const view of rest) {
        const drawn = widthOf(view.column);
        const other = widthOf(first.column);
        expect(
          Math.abs(drawn - other),
          `${at} ${view.name} draws its content ${px(drawn)} px wide, and ${first.name} ${px(other)} px`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs(view.column.left - first.column.left),
          `${at} ${view.name}'s content starts at x ${px(view.column.left)}, and ${first.name}'s at x ${px(first.column.left)}`
        ).toBeLessThanOrEqual(1);
      }
      for (const view of views) {
        const drawn = widthOf(view.column);
        const inside = widthOf(view.inside);
        expect(
          Math.abs(drawn - inside),
          `${at} ${view.name} draws its content ${px(drawn)} px wide, where the width inside the page's inset is ${px(inside)} px, which the content takes whole with no maximum`
        ).toBeLessThanOrEqual(1);
      }
      expect(
        Math.abs(pane.left - first.column.left),
        `${at} Conversation's Contents pane starts at x ${px(pane.left)}, and the other views' content at x ${px(first.column.left)}`
      ).toBeLessThanOrEqual(1);
      expect(
        Math.abs(outline.right - first.column.right),
        `${at} Conversation's outline ends at x ${px(outline.right)}, and the other views' content at x ${px(first.column.right)}`
      ).toBeLessThanOrEqual(1);
      expect(
        Math.abs(foot.right - first.column.right),
        `${at} the box at Conversation's foot ends at x ${px(foot.right)}, and the other views' content at x ${px(first.column.right)}`
      ).toBeLessThanOrEqual(1);
    }
  });
});

/** The edges of a `PhoneColumn`, in the order the phone row compares them. */
const PHONE_EDGES = ["left", "right", "top"] as const;

/** One view's content column as the phone row reads it: the view, the name a failure gives it,
 *  and where its column stands. */
interface PhoneReading {
  readonly column: PhoneColumn;
  readonly name: string;
  readonly view: PhoneView;
}

/** Where `view`'s content column stands (`PhoneColumn`) once it is drawn, read in one task: the
 *  box's x and x + width across the window, and its y plus `window.scrollY`, so a scroll does not
 *  move the top edge. `what` names the column for the failure. */
async function phoneColumnOf(page: Page, view: PhoneView, what: string): Promise<PhoneColumn> {
  const box = contentColumnOf(page, view);
  await expect(box, `${what} is not drawn`).toBeVisible();
  return box.evaluate((element) => {
    const drawn = element.getBoundingClientRect();
    return { left: drawn.x, right: drawn.x + drawn.width, top: drawn.y + window.scrollY };
  });
}

/** `column` with each edge rounded to one decimal, as the row records it. */
function toTenths(column: PhoneColumn): PhoneColumn {
  const tenths = (value: number): number => Math.round(value * 10) / 10;
  return { left: tenths(column.left), right: tenths(column.right), top: tenths(column.top) };
}

// R24 drew every view's content at one width from 762 px up and kept each view's own phone rules
// (its `max-[761px]:` classes), so below 762 px no view's content column moves. On R7's seed with
// long counts (`seedLongCounts`), with Details shut, at 390 by 844 px, each control of the view
// row is turned on at its address, in the row's order, and the issue's spec, the first row of
// Documents' list, is opened from the list by a press. Once the page has stopped reading, the row
// reads where each view's content column (`CONTENT_COLUMN_ATTRIBUTE`) stands: its left and right
// edges across the window, and its top edge in the document's coordinates, so a scroll does not
// move it. Each edge is the one `PHONE_COLUMNS` recorded before R24, within 1 px. With
// `RECORD_PHONE_COLUMNS=1` the row compares nothing and prints its readings on one line,
// `PHONE-COLUMNS <json>`, which is how the table is recorded. The row carries no `@phone` tag, so
// Chromium alone runs it: the table holds one reading per view, recorded there.
// SLOW(>=2s): R7's seed with fifteen answered remarks, and nine loads at 390 px, each waited out
// until the page has stopped reading for 1.5 s.
test("each view keeps its phone column below 762 px", async ({ browser }) => {
  // Nine loads, half the eighteen of the row of one content width, whose bound this halves.
  test.setTimeout(150_000);
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(PHONE);
    // Each column the row reads, in the row's order.
    const readings: PhoneReading[] = [];
    /** Waits until the page has stopped reading and has drawn what the reads gave, then reads
     *  where `view`'s content column stands. */
    const readColumn = async (view: PhoneView, name: string): Promise<void> => {
      await expectLoadSettled(settling);
      await nextFrames(page);
      const what = `at 390 px, the content column of ${name}`;
      readings.push({ column: await phoneColumnOf(page, view, what), name, view });
    };
    // Every load draws Details shut.
    for (const preset of PRESET_ORDER) {
      await openPageState(page, seeded.key, { kind: "view", preset });
      await readColumn(preset, PRESET_NAMES[preset]);
      if (preset !== "documents") continue;
      // The list's first row is the issue's spec (`DocumentsList.tsx` sorts it first), opened by a
      // press as a reader opens it.
      await firstDocumentLink(page).click();
      await expect(
        openedEditor(page),
        "at 390 px the spec opened from Documents' list draws no words"
      ).toContainText(/\S/u);
      await readColumn("document", "the spec opened from Documents' list");
    }
    if (process.env.RECORD_PHONE_COLUMNS === "1") {
      const recorded = Object.fromEntries(
        readings.map(({ column, view }) => [view, toTenths(column)])
      );
      console.log(`PHONE-COLUMNS ${JSON.stringify(recorded)}`);
      return;
    }
    for (const { column, name, view } of readings) {
      const recorded = PHONE_COLUMNS[view];
      if (recorded === undefined) {
        throw new Error(
          `PHONE_COLUMNS (e2e/issue-page-n.ts) has no entry for ${name} ("${view}"): record the table by running this row with RECORD_PHONE_COLUMNS=1 at the head before R24's change, and write the object it prints after "PHONE-COLUMNS" as the table`
        );
      }
      for (const edge of PHONE_EDGES) {
        expect(
          Math.abs(column[edge] - recorded[edge]),
          `at 390 px the content column of ${name} has its ${edge} edge at ${px(column[edge])} px, where PHONE_COLUMNS recorded ${px(recorded[edge])} px`
        ).toBeLessThanOrEqual(1);
      }
    }
  });
});

/** How far in from the left edge of a row's editor's box (`[data-editor-box]`,
 *  `StagedDocument.tsx`'s `EditorBox`) the editor's text stands, at every width: the box's own
 *  inset (`px-3`), since the first text the editor draws, a typed block's header or a paragraph,
 *  stands at the box's content edge. */
const EDITOR_INSET = 12;

/** The least inset R1 holds a row's editor's text to, from the left edge of its box. */
const EDITOR_INSET_AT_LEAST = 8;

/** Whether `scope` is drawn whole inside the window, read in one task. */
function wholeInWindow(scope: Locator): Promise<boolean> {
  return scope.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return box.height > 0 && box.top >= 0 && box.bottom <= window.innerHeight;
  });
}

/** Where the page stands once a view has opened: how far down it has scrolled, and whether the
 *  page's title and the view row are drawn whole on screen. */
interface OpeningReading {
  readonly scrolled: number;
  readonly title: boolean;
  readonly viewRow: boolean;
}

/** Waits until the page has stopped reading (`settling`) and has drawn what the reads gave, then
 *  reads where it stands until two reads a poll apart agree, and fails unless it stands at its
 *  top with its title and the view row whole on screen. `name` names the view, `way` how it
 *  opened and `width` the window's width, for the failure. */
async function expectOpenedAtTop(
  page: Page,
  settling: ApiRequests,
  { name, way, width }: { readonly name: string; readonly way: string; readonly width: number }
): Promise<void> {
  await expectLoadSettled(settling);
  await nextFrames(page);
  const at = `when ${name} opened (${way}) at ${width} px`;
  const title = identityBlock(page).getByRole("heading", { level: 1 });
  const reading = await settledValue(
    `where the page stands ${at}`,
    async (): Promise<OpeningReading> => ({
      scrolled: await page.evaluate(() => window.scrollY),
      title: await wholeInWindow(title),
      viewRow: await wholeInWindow(filterRow(page)),
    })
  );
  const scrolled = Math.round(reading.scrolled);
  expect(scrolled, `the page scrolled ${scrolled} px ${at}`).toBe(0);
  expect(reading.title, `the page's title is not whole on screen ${at}`).toBe(true);
  expect(reading.viewRow, `the view row is not whole on screen ${at}`).toBe(true);
}

/** Where a row's editor draws its first text, and where its box stands, across the window: the
 *  left edge of the first line of the first text node of the editor that draws a line (a `Range`
 *  over it), and the left edge of the box `box`. Null where the editor draws no text. */
function editorTextEdges(box: Locator): Promise<{ box: number; text: number } | null> {
  return box.evaluate((element) => {
    const editable = element.querySelector('[contenteditable="true"]');
    if (editable === null) return null;
    const texts = document.createTreeWalker(editable, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      if (!/\S/u.test(text.textContent ?? "")) continue;
      const range = document.createRange();
      range.selectNodeContents(text);
      const first = range.getClientRects()[0];
      if (first === undefined) continue;
      return { box: element.getBoundingClientRect().left, text: first.left };
    }
    return null;
  });
}

// c-view-opens-top (R1 of part N): a view opens at the top of the page, since the row a view
// focuses as it opens does not place itself on screen (`tree-focus.ts`'s `useOpeningFocus`), as
// the outline's first row does not; and a row's editor draws its text inset from its own border
// (`StagedDocument.tsx`'s `EditorBox`), by one inset at every width. On R7's seed with long
// counts (`seedLongCounts`), on Chromium at 1440 px and on the iPhone project at 390 by 844 px,
// each of Spec, Verification, Plan and Decisions is opened by a cold load of its address, and by
// a press of its control from Conversation at the page's top: the toggle from 1280 px, the one
// control's item below it. Once its reads have settled the page stands at 0 px, with its title
// and the view row whole on screen. Then Enter on the Spec view's first statement opens its
// editor in its row, whose first text stands at least 8 px inside the left edge of the editor's
// box, at `EDITOR_INSET` within 0.5 px, which is the same inset at both widths.
// SLOW(>=2s): R7's seed with fifteen answered remarks, and nine loads of the views and of
// Conversation and four presses, each waited out until the page has stopped reading for 1.5 s.
test("a view opens at the top of the page and a row editor draws its text inset from its border @phone", async ({
  browser,
}) => {
  // Thirteen waits for 1.5 s of quiet, after nine loads and four presses, and an editor opened.
  test.setTimeout(150_000);
  const size = test.info().project.name === "iphone" ? PHONE : DESKTOP;
  const width = size.width;
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(size);
    for (const preset of VIEWS_FOCUS) {
      const name = PRESET_NAMES[preset];
      await test.step(name, async () => {
        await openPageState(page, seeded.key, { kind: "view", preset });
        await expectOpenedAtTop(page, settling, {
          name,
          way: "by a cold load of its address",
          width,
        });

        await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
        await expectLoadSettled(settling);
        // Conversation may open on the question that waits on the reader, lower down.
        await page.evaluate(() => window.scrollTo(0, 0));
        expect(
          await settledValue(`Conversation's place at ${width} px`, () =>
            page.evaluate(() => window.scrollY)
          ),
          `Conversation does not stay at the page's top at ${width} px`
        ).toBe(0);
        await pickPreset(page, name);
        await expect(
          page,
          `the press of ${name}'s control at ${width} px did not open ${name}`
        ).toHaveURL(new RegExp(`${presetPath(seeded.key, preset)}$`, "u"));
        await expectActiveControl(page, preset);
        await expect(
          outlineRows(page),
          `${name}, pressed at ${width} px, leaves the outline drawn`
        ).toHaveCount(0);
        await expect
          .poll(() => nodeRows(page).count(), {
            message: `${name}, pressed at ${width} px, draws no row`,
          })
          .toBeGreaterThan(0);
        await expectOpenedAtTop(page, settling, {
          name,
          way: "by a press of its control from Conversation",
          width,
        });
      });
    }

    await openPageState(page, seeded.key, { kind: "view", preset: "spec" });
    await expectLoadSettled(settling);
    const statement = issuePage(page).locator('[data-node-row][tabindex="0"]').first();
    await expect(
      statement,
      `the Spec view's first statement takes no typing at ${width} px`
    ).toHaveAttribute("data-editable", "");
    await statement.focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), {
        message: `Enter on the Spec view's first statement puts no caret in its words at ${width} px`,
      })
      .toBe(true);
    const box = statement.locator("[data-editor-box]");
    await expect(box, `the statement's editor draws no box at ${width} px`).toBeVisible();
    const edges = await settledValue(`the editor's first text and its box at ${width} px`, () =>
      editorTextEdges(box)
    );
    if (edges === null) throw new Error(`the statement's editor draws no text at ${width} px`);
    const inset = edges.text - edges.box;
    expect(
      inset,
      `the editor's first letter stands on its border at ${width} px: its left at ${px(edges.text)} px, the box's at ${px(edges.box)} px`
    ).toBeGreaterThanOrEqual(EDITOR_INSET_AT_LEAST);
    expect(
      Math.abs(inset - EDITOR_INSET),
      `the editor's text stands ${px(inset)} px inside its box at ${width} px, where it stands ${EDITOR_INSET} px inside it at every width`
    ).toBeLessThanOrEqual(0.5);
  });
});

/** The chord that turns each view of `VIEWS_FOCUS` on (`useIssueKeymap.ts`). */
const VIEW_CHORDS = { decisions: "d", plan: "p", spec: "s", verification: "k" } as const;

// Part N's R1 (spec v130): "A view opens at the top of the page: ... a cold load of a view's
// address, or a press that turns a view on, scrolls the page 0 px". The row above presses a
// view's control from Conversation at the page's top. This row presses it, and the view's t
// chord, from Conversation scrolled 900 px down, as a reader who read down the conversation does.
// Written by the tester of round 5, who read at the tested tree (8cfcc805): at 1440 px Spec's
// control opens Spec at 0 px, and `t s` leaves the page at 372 px; at 390 px Spec's control
// leaves it at 784 px and `t s` at 512 px.
// SLOW(>=2s): R7's seed with long counts, then at one width for each of four views two loads of
// Conversation, each waited out until it has stopped reading for 1.5 s, and two openings.
test("a view opens at the top of the page from a scrolled Conversation, by its control and by its chord @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const size = test.info().project.name === "iphone" ? PHONE : DESKTOP;
  const width = size.width;
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(size);
    for (const preset of VIEWS_FOCUS) {
      const name = PRESET_NAMES[preset];
      for (const way of ["control", "chord"] as const) {
        await test.step(`${name} by its ${way}`, async () => {
          await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
          await expectLoadSettled(settling);
          await page.evaluate(() => window.scrollTo(0, 900));
          expect(
            await settledValue(`Conversation's place at ${width} px`, () =>
              page.evaluate(() => window.scrollY)
            ),
            `Conversation on R7's seed is too short to scroll 900 px at ${width} px`
          ).toBeGreaterThan(0);
          if (way === "control") await pickPreset(page, name);
          else {
            await page.keyboard.press("t");
            await page.keyboard.press(VIEW_CHORDS[preset]);
          }
          await expect(
            page,
            `the ${way} of ${name} at ${width} px from a scrolled Conversation did not open ${name}`
          ).toHaveURL(new RegExp(`${presetPath(seeded.key, preset)}$`, "u"));
          await expectOpenedAtTop(page, settling, {
            name,
            way: `by its ${way} from Conversation scrolled 900 px`,
            width,
          });
        });
      }
    }
  });
});
