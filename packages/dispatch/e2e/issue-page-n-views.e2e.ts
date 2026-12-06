/** The rows seed a whole issue through the API and read its views at their own addresses with
 *  the new issue page on: the server answers the views' reads, which one row holds and refuses
 *  with `page.route`, and the views and Details are drawn from those answers.
 *  @stack real the server answers each view's reads of an issue seeded through the API */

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
import { MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH } from "../web/src/features/margin/margin-width";
import { nextFrames } from "./frames";
import { seedWholeIssue } from "./issue-layout-seed";
import {
  closeDetails,
  contentsPane,
  filterRow,
  gotoIssue,
  issuePage,
  marginResizeHandle,
  openDetails,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
} from "./issue-page";
import { DESKTOP, nodeRows, PHONE } from "./issue-page-g";
import { caretInNode, focusedNodeId, openPreset, outlineRows, pickPreset } from "./issue-page-i";
import { briefRow } from "./issue-page-j";
import { focusedNodeFacts } from "./issue-page-m";
import { holdReads, PHONE_COLUMNS, type PhoneColumn, type PhoneView } from "./issue-page-n";
import {
  documentsList,
  expectActiveControl,
  firstDocumentLink,
  identityBlock,
  moreControl,
  openedArtifact,
  openedEditor,
  openPageState,
  rowSelector,
  seedLongCounts,
  stateName,
  VIEWS_FOCUS,
} from "./issue-page-n-documents";
import { viewportAt } from "./issue-page-p";
import { modKey } from "./keyboard-palette";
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
  // Its slowest run under four workers on 4 CPUs was 37.2 s, on chromium, in builds Job
  // `e2e-rows-5qzmn`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(80_000);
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

/**
 * Scrolls the page up until the view row stands at the top of the screen, under what stays there
 * (`scrollIntoView`, which the page's scroll padding keeps below the identity block), as a reader
 * at 1440 px brings the row back to press a control on it: from 761 px up the row scrolls away
 * with the header, and a press of a control off the screen first scrolls the control into view,
 * which leaves the page at its top before the press. Fails unless the page still stands below its
 * top, so the press that follows is one from a scrolled page; `at` names the width for the
 * failure.
 */
async function viewRowAtTop(page: Page, at: string): Promise<void> {
  await filterRow(page).evaluate((row) =>
    row.scrollIntoView({ behavior: "instant", block: "start" })
  );
  expect(
    await settledValue(`the page's place with the view row at the top of the screen ${at}`, () =>
      page.evaluate(() => window.scrollY)
    ),
    `the view row brought to the top of the screen leaves the page at its top ${at}`
  ).toBeGreaterThan(0);
}

/**
 * Opens Details, unless it is open, and draws it at its widest, 60 % of the window, by its
 * handle's arrow key (`margin/Margin.tsx`'s `DetailsResizeHandle`): the drawer then stands over
 * the view row's end, and from 1280 px the row moves the controls it has no room left for into
 * More, from its end (`row-fit.ts`). At 1440 px the drawer is then 864 px wide, which leaves the
 * row 484 px for its controls and More. By the boxes the row of long counts logs with every count
 * at four digits (`issue-page-n-documents.e2e.ts`), Dashboard, Conversation and Spec take 316 px
 * of it, More 82 px with its gap, and Verification's 142 px no longer fit. R7's own counts, of one
 * and two digits, draw narrower controls, about 120 px for Verification, which still does not fit
 * in the 86 px or so left; the row keeps its controls from its start only while each fits, and
 * moves the rest into More, so More holds Verification, Plan, Decisions, Threads and Documents.
 */
async function widestDetails(page: Page): Promise<void> {
  await openDetails(page);
  const handle = marginResizeHandle(page);
  // 60 % of the window, as `margin-width.ts`'s `maxMarginWidth` clamps Details at 1440 px.
  const widest = Math.floor(DESKTOP.width * 0.6);
  await handle.focus();
  // Each ArrowLeft widens Details by one step (`MARGIN_WIDTH_STEP`) and none past the widest, so
  // the steps from the narrowest reach it from whatever width the reader's preference keeps.
  const steps = Math.ceil((widest - MIN_MARGIN_WIDTH) / MARGIN_WIDTH_STEP);
  for (let step = 0; step < steps; step += 1) await page.keyboard.press("ArrowLeft");
  await expect(handle, "Details' handle does not draw Details at its widest").toHaveAttribute(
    "aria-valuenow",
    String(widest)
  );
}

/** Presses the item of More's menu that turns the view `name` on, as a reader does: More, and
 *  then the item, named by the view's name and its count. Fails, saying `at`, where the row
 *  draws no More or More's menu holds no such item. */
async function pickInMore(page: Page, name: string, at: string): Promise<void> {
  await expect(moreControl(page), `the view row draws no More ${at}`).toBeVisible();
  await moreControl(page).click();
  const item = openMenu(page).getByRole("menuitem", {
    name: new RegExp(`^${name}( |$)`, "u"),
  });
  await expect(item, `More's menu holds no ${name} ${at}`).toBeVisible();
  await item.click();
}

/** Each view but Conversation, in the row's order: the ways a view opens turn each on, and
 *  Documents' list, which the stage draws in the views' place too (`slots/stage.tsx`). */
const OPENED_VIEWS = [
  "dashboard",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
  "documents",
] as const;

/** A view of `OPENED_VIEWS`. */
type OpenedView = (typeof OPENED_VIEWS)[number];

/** The chord that turns each view of `OPENED_VIEWS` on (`useIssueKeymap.ts`): `t` and this. */
const OPENING_CHORDS: Readonly<Record<OpenedView, string>> = {
  ...VIEW_CHORDS,
  dashboard: "w",
  documents: "a",
  threads: "t",
};

/** The palette's row of each view's chord, by the label the chord carries (`useIssueKeymap.ts`'s
 *  `CHORDS` and its `t a`), which the palette lists it by (`shell/keymap.ts`'s `actions`). */
const PALETTE_ROWS: Readonly<Record<OpenedView, string>> = {
  dashboard: `Turn ${PRESET_NAMES.dashboard} on or off`,
  decisions: `Turn the ${PRESET_NAMES.decisions} filter on or off`,
  documents: CONTROL_LABELS.open_documents,
  plan: `Turn the ${PRESET_NAMES.plan} filter on or off`,
  spec: `Turn the ${PRESET_NAMES.spec} filter on or off`,
  threads: `Turn ${PRESET_NAMES.threads} on or off`,
  verification: `Turn the ${PRESET_NAMES.verification} filter on or off`,
};

/** What a way of opening a view is handed: the page, the seeded issue's key, the view it opens,
 *  whether the row runs on the phone project, at 390 px, and `at`, the width for a failure. */
interface OpeningAt {
  readonly at: string;
  readonly key: string;
  readonly page: Page;
  readonly phone: boolean;
  readonly view: OpenedView;
}

/** How the opening after a way goes back to Conversation from the view the way opened
 *  (`backToConversation`): by a load of Conversation's address, or in the page, with no load, by
 *  a press of the view row's own Conversation control - after Details, which the way opened and
 *  every load draws shut, is shut by its own Close, where the way left it open. */
type BackToConversation = "load" | "control" | "Details shut, then control";

/** One way a view opens: its name for a failure, the views it turns on at 1440 px and at 390 px
 *  (none where that width draws no such way), how a reader opens a view by it from
 *  Conversation scrolled down, and how the opening after it goes back to Conversation. */
interface ViewOpening {
  readonly back: BackToConversation;
  readonly name: string;
  readonly open: (opening: OpeningAt) => Promise<void>;
  readonly views: {
    readonly desktop: readonly OpenedView[];
    readonly phone: readonly OpenedView[];
  };
}

/** A view's name in a failure, Documents' list by its own. */
function viewName(view: OpenedView): string {
  return stateName({ kind: "view", preset: view });
}

/**
 * Every way a view opens (part N's R1, the plan's INV-14), each a member of the set R1 holds to
 * 0 px. The ways, with the views each reaches and at which width:
 * 1. a cold load of the view's address: every view, at both widths;
 * 2. its toggle on the view row (`IssuePresets.tsx`), from 1280 px: every view, at 1440 px, where
 *    with Details shut each fits on the row; at 390 px the row is the one control;
 * 3. the one control below 1280 px and its menu: every view, at 390 px;
 * 4. its item in More's menu, from 1280 px where the row has moved it into More: with Details at
 *    its widest (`widestDetails`) More holds Verification, Plan, Decisions, Threads and Documents,
 *    never Dashboard or Spec, which the row keeps from its start; at 390 px there is no More;
 * 5. its chord, `t` and the view's key (`OPENING_CHORDS`): every view, at both widths;
 * 6. the palette's row of that chord (`PALETTE_ROWS`), opened by the page's `$mod` and `k`
 *    (`modKey`: Meta on the phone's iPhone user agent, Control at 1440 px): every view, at both
 *    widths;
 * 7. a brief row of Contents (`IssueThreeThings.tsx`'s `BriefRow`), which turns Plan or
 *    Verification on, the two views it has a row for: in the Contents pane at 1440 px, and in the
 *    Outline sheet at 390 px, which the reader closes once the view is on;
 * 8. Escape back to the view from Documents' list opened from it, through a document opened from
 *    the list (Escape from the document returns to the list, and from the list to the view, R4):
 *    every view but Documents' list itself, at both widths.
 * Each opening starts from Conversation scrolled 900 px. The first loads Conversation, and so
 * does the opening after one that failed, which may have left a dialog open or another address.
 * After an opening that passed, the next goes back as the way's `back` says: after way 4, which
 * leaves Details open at its widest, by Details' own Close and then Conversation's control; and
 * after every other way by Conversation's control alone, in the page, since each leaves its view
 * at its own address with no dialog, menu or sheet open - way 1's load is a whole page of that
 * view, the menus close as their item is pressed, the palette as its row runs
 * (`SearchPalette.tsx`'s `selectRow`), and way 7 at 390 px reads the Outline sheet closed before
 * it ends.
 * Not members, so none is read here: the way back to a chip, which lands on the chip (R2,
 * `document-address.ts`' `escapeWayBack`); an address that names a node, which lands on its node
 * (R6); Back and Forward, where the browser keeps the page's place; and the header's count of what
 * waits on the reader, which walks to an item (R5).
 */
const VIEW_OPENINGS: readonly ViewOpening[] = [
  {
    back: "control",
    name: "by a cold load of its address",
    open: ({ key, page, view }) => openPageState(page, key, { kind: "view", preset: view }),
    views: { desktop: OPENED_VIEWS, phone: OPENED_VIEWS },
  },
  {
    back: "control",
    name: "by its toggle on the view row",
    open: async ({ at, page, view }) => {
      await viewRowAtTop(page, at);
      await pickPreset(page, PRESET_NAMES[view]);
    },
    views: { desktop: OPENED_VIEWS, phone: [] },
  },
  {
    back: "control",
    name: "by its item in the one control's menu",
    open: ({ page, view }) => pickPreset(page, PRESET_NAMES[view]),
    views: { desktop: [], phone: OPENED_VIEWS },
  },
  {
    back: "Details shut, then control",
    name: "by its item in More's menu, Details at its widest",
    open: async ({ at, page, view }) => {
      const widest = `${at} with Details at its widest`;
      await widestDetails(page);
      await viewRowAtTop(page, widest);
      await pickInMore(page, PRESET_NAMES[view], widest);
    },
    views: { desktop: ["verification", "plan", "decisions", "threads", "documents"], phone: [] },
  },
  {
    back: "control",
    name: "by its chord",
    open: async ({ page, view }) => {
      await page.keyboard.press("t");
      await page.keyboard.press(OPENING_CHORDS[view]);
    },
    views: { desktop: OPENED_VIEWS, phone: OPENED_VIEWS },
  },
  {
    back: "control",
    name: "by the palette's row of its chord",
    open: async ({ at, page, view }) => {
      const label = PALETTE_ROWS[view];
      const palette = page.getByRole("dialog", { name: "Search" });
      const chord = `${await modKey(page)}+k`;
      await page.keyboard.press(chord);
      await expect(palette, `${chord} opens no palette ${at}`).toBeVisible();
      await palette.getByRole("combobox", { name: "Search" }).fill(label);
      const row = palette.getByRole("option", {
        name: new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&")}`, "u"),
      });
      await expect(row, `the palette lists no row "${label}" ${at}`).toBeVisible();
      await row.click();
    },
    views: { desktop: OPENED_VIEWS, phone: OPENED_VIEWS },
  },
  {
    back: "control",
    name: "by its brief row of Contents",
    open: async ({ at, page, phone, view }) => {
      if (view !== "plan" && view !== "verification") {
        throw new Error(`Contents draws no brief row for ${viewName(view)}`);
      }
      if (!phone) {
        await briefRow(contentsPane(page), view).click();
        return;
      }
      await outlineControl(page).click();
      await expect(outlineSheet(page), `the Outline control opens no sheet ${at}`).toBeVisible();
      // The sheet closes itself as the brief row opens the view (R1, `contents-frame.tsx`).
      await briefRow(outlineSheet(page), view).click();
      await expect(
        outlineSheet(page),
        `the Outline sheet stays open over the view its brief row opened ${at}`
      ).toHaveCount(0);
    },
    views: { desktop: ["plan", "verification"], phone: ["plan", "verification"] },
  },
  {
    back: "control",
    name: "by Escape back from Documents' list, reached through a document opened from the list",
    open: async ({ at, key, page, view }) => {
      const name = viewName(view);
      await pickPreset(page, PRESET_NAMES[view]);
      await expect(page, `${name}'s control ${at} did not open ${name}`).toHaveURL(
        new RegExp(`${presetPath(key, view)}$`, "u")
      );
      // The view, the document and then the list each as far down as 900 px goes, as a reader
      // who read down them has them.
      await page.evaluate(() => window.scrollTo(0, 900));
      await pickPreset(page, PRESET_NAMES.documents);
      await expect(
        documentsList(page),
        `Documents' control on ${name} ${at} opens no Documents' list`
      ).toBeVisible();
      await firstDocumentLink(page).focus();
      await page.keyboard.press("Enter");
      await expect(
        openedArtifact(page),
        `Enter on Documents' first row ${at} opens no document`
      ).toHaveCount(1);
      await page.evaluate(() => window.scrollTo(0, 900));
      await page.keyboard.press("Escape");
      await expect(
        documentsList(page),
        `Escape ${at} does not close the document back to Documents' list`
      ).toBeVisible();
      await page.evaluate(() => window.scrollTo(0, 900));
      await page.keyboard.press("Escape");
    },
    views: {
      desktop: OPENED_VIEWS.filter((view) => view !== "documents"),
      phone: OPENED_VIEWS.filter((view) => view !== "documents"),
    },
  },
];

/** Brings the page back to Conversation, as `back` says (`BackToConversation`), from the view the
 *  opening before left it on, and waits until Conversation draws its rows: a load of its address
 *  (`openPageState`), or a press of the view row's Conversation control, after Details' own
 *  Close where `back` names it, read on Conversation's own address with the outline's rows
 *  drawn. `at` names the width, for a failure. */
async function backToConversation(
  page: Page,
  key: string,
  back: BackToConversation,
  at: string
): Promise<void> {
  if (back === "load") {
    await openPageState(page, key, { kind: "view", preset: "conversation" });
    return;
  }
  if (back === "Details shut, then control") await closeDetails(page);
  await pickPreset(page, PRESET_NAMES.conversation);
  await expect(page, `Conversation's control ${at} did not open Conversation`).toHaveURL(
    new RegExp(`${presetPath(key, "conversation")}$`, "u")
  );
  await expectActiveControl(page, "conversation");
  await expect
    .poll(() => outlineRows(page).count(), {
      message: `Conversation, opened by its control ${at}, draws no row of the outline`,
    })
    .toBeGreaterThan(0);
}

// c-view-opens-top (R1 of part N, spec v130): "a cold load of a view's address, or a press that
// turns a view on, scrolls the page 0 px", read for every way a view opens (`VIEW_OPENINGS`) and
// every view it turns on, each from Conversation scrolled 900 px down: loaded before the first
// opening and after one that failed, and otherwise reached in the page, with no load, by
// Conversation's own control from the view the opening before opened (`backToConversation`).
// Each reading is `expectOpenedAtTop`'s: once the reads have settled the page stands at 0 px,
// with its title and the view row whole on screen. At 1440 px a press on the row is made with the
// row brought back to the top of the screen and the page still scrolled (`viewRowAtTop`), since
// the row scrolls away with the header there; at 390 px the row stays at the top of the screen.
// SLOW(>=2s): R7's seed with long counts, then at 1440 px 41 openings and at 390 px 36, each from
// Conversation - loaded before the first and after any that failed, and reached by a press of its
// control before the rest - and each waited out twice until the page has stopped reading for
// 1.5 s.
test("every way a view opens starts it at the top of a scrolled page @phone", async ({
  browser,
}) => {
  // About 12 s an opening that starts from a load of Conversation - the load, a way, two waits of
  // 1.5 s of quiet - and less one that starts from a press of Conversation's control in the page;
  // the ways through Documents' list take twice that, so at most about 10 minutes at 1440 px;
  // twice that bound.
  test.setTimeout(1_200_000);
  const phone = test.info().project.name === "iphone";
  const size = phone ? PHONE : DESKTOP;
  const width = size.width;
  const at = `at ${width} px`;
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(size);
    // Every way is read for every view it reaches, so one run names each opening that fails, not
    // only the first: a failed step is kept with its message, and the row fails on the list. The
    // way back to Conversation is the way before's own (`ViewOpening.back`) after an opening that
    // passed, and a load before the first opening and after one that failed, since a failure can
    // leave the page in any state.
    const failed: string[] = [];
    let back: BackToConversation = "load";
    for (const way of VIEW_OPENINGS) {
      for (const view of phone ? way.views.phone : way.views.desktop) {
        const name = viewName(view);
        const passed = await test
          .step(`${name} ${way.name}`, async () => {
            await backToConversation(page, seeded.key, back, at);
            await expectLoadSettled(settling);
            await page.evaluate(() => window.scrollTo(0, 900));
            expect(
              await settledValue(`Conversation's place ${at}`, () =>
                page.evaluate(() => window.scrollY)
              ),
              `Conversation on R7's seed is too short to scroll 900 px ${at}`
            ).toBeGreaterThan(0);
            await way.open({ at, key: seeded.key, page, phone, view });
            const opened = `${way.name}, from Conversation scrolled 900 px`;
            await expect(page, `${name} ${opened} ${at} is not on its own address`).toHaveURL(
              new RegExp(`${presetPath(seeded.key, view)}$`, "u")
            );
            await expectOpenedAtTop(page, settling, { name, way: opened, width });
            return true;
          })
          .catch((error: unknown) => {
            failed.push(error instanceof Error ? error.message.split("\n")[0] : String(error));
            return false;
          });
        back = passed ? way.back : "load";
      }
    }
    expect(failed, `${failed.length} openings did not start at the top ${at}`).toEqual([]);
  });
});

// Part N's R1 (spec v132) and `c-view-opens-top`'s words: a press that turns a view on leaves the
// page at 0 px "with the page's title and the view row on screen". At 390 px the Contents list is
// the Outline sheet, and its brief rows ("In short": How it gets done, What you will be shown)
// turn Plan or Verification on. Since part N draws the sheet with a view on too (R4), the sheet a
// brief row was pressed in stays open over the view it opened, over the title and the view row,
// where a Contents entry of the same sheet closes it (`contents-chosen.ts`), and where `main`,
// which draws the sheet beside Conversation alone, takes it away as the view opens. INV-14's row
// presses the sheet's Close before it reads, so it does not read this.
// SLOW(>=2s): R7's seed with long counts, then at 390 px two loads of Conversation, each waited
// out until it has stopped reading for 1.5 s, and two openings.
test("a brief row of the Outline sheet that turns a view on closes the sheet @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedLongCounts, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(PHONE);
    for (const view of ["plan", "verification"] as const) {
      const name = PRESET_NAMES[view];
      await test.step(name, async () => {
        await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
        await expectLoadSettled(settling);
        await outlineControl(page).click();
        await expect(
          outlineSheet(page),
          "the Outline control opens no sheet at 390 px"
        ).toBeVisible();
        await briefRow(outlineSheet(page), view).click();
        await expect(page, `the brief row of ${name} did not open ${name}`).toHaveURL(
          new RegExp(`${presetPath(seeded.key, view)}$`, "u")
        );
        await expectLoadSettled(settling);
        await expect(
          outlineSheet(page),
          `the Outline sheet stays open over ${name}, which its brief row opened, at 390 px`
        ).toHaveCount(0);
      });
    }
  });
});
