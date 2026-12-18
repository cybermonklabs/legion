/** Real browser table frame controls over server-stored documents, comments, asks, handoffs,
 *  priorities, live agent turns, and Yjs rooms: proves column resize, sort, search and filter
 *  leave stored Markdown, versions and other readers unchanged.
 *
 *  @stack real the tables are drawn from the server's stored documents, comments, asks, handoffs,
 *  priorities and live agent turns, and the rows read back the stored Markdown and versions, and
 *  what another reader of the document's Yjs room draws, after the controls are used */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { CONTROL } from "../web/src/components/control-names";
import { TABLE_SCROLL_LABEL } from "../web/src/components/table-scroll-label";
import { setLiveSessions } from "./agents";
import {
  createIssue,
  createPriority,
  createProject,
  editArtifact,
  editComment,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  publishAgentStreamFrame,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import {
  actionBar,
  composer,
  connectedDot,
  documentEditor,
  openFromSidebar,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { control } from "./filters";
import { nextFrames } from "./frames";
import {
  blockNode,
  focusRow,
  nodeRow,
  openIssue as openOutline,
  READER,
  rowWords,
} from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { modKey } from "./keyboard-palette";
import { frontLiveView } from "./live-views";
import { expectLayout, keepReading, readTable } from "./markdown-table-measurement";
import { POST_TABLE, tableIn, visitBlockPlaces } from "./markdown-table-places";
import {
  CONTROL_PLACE_HEADERS,
  columnFloor,
  controlPlaceTable,
  DESKTOP,
  expandCommentTable,
  expectPixels,
  frameOf,
  headerWidths,
  openCommentTable,
  openSpecTables,
  PX_TOLERANCE,
  SEEDED_HEADERS,
  SEEDED_ROW_COUNT,
  type SeededRefIssue,
  seededCenterOf,
  seededCodeOf,
  seededMixedOf,
  seededReferenceKeyOf,
  seededTeamOf,
  seedTableSpecAndComment,
} from "./markdown-table-seed";
import { isPhone, READING_PANE_WIDTH } from "./reading-pane";
import { expectIssueReference, referenceSession, SESSION_ID } from "./reference-surfaces";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Route, type TestInfo, test } from "./test";
import { touchDrag } from "./touch";
import { asUser } from "./users";

declare global {
  interface Window {
    __heldPointerMoves?: number;
    __selectionDragStarts?: boolean[];
  }
}

const COLUMN_STEP = 24;

type DragMode = "mouse" | "pen" | "touch";

/**
 * Reads column `colIndex` of each body row of `table` that shows - the projected tbody's rows
 * while an editor's table is active, otherwise the content tbody's body rows - as `reading`
 * names: `words`, a cell's trimmed visible text; `keys`, the canonical issue key (e.g. `CORE-1`)
 * a cell references, by a bare reference (`data-dispatch-href`) or a worded Dispatch link;
 * `lines`, the rendered text lines of the first such row's cell paragraph.
 */
function visibleCells(
  table: Locator,
  colIndex: number,
  reading: "keys" | "words"
): Promise<string[]>;
function visibleCells(table: Locator, colIndex: number, reading: "lines"): Promise<number[]>;
function visibleCells(
  table: Locator,
  colIndex: number,
  reading: "keys" | "lines" | "words"
): Promise<(number | string)[]> {
  return table.evaluate(
    (element, [index, read]) => {
      const projected = element.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
      const useProjected = projected !== null && !projected.hidden;
      const candidates = useProjected
        ? [...projected.querySelectorAll<HTMLTableRowElement>(":scope > tr")]
        : [
            ...element.querySelectorAll<HTMLTableRowElement>(
              "tbody[data-markdown-table-content] > tr:not(:first-child)"
            ),
          ];
      const rows = candidates.filter(
        (row) => !row.hidden && getComputedStyle(row).display !== "none"
      );
      if (read === "lines") {
        const paragraph = rows[0]?.cells[index]?.querySelector(":scope > p");
        if (paragraph === null || paragraph === undefined) {
          throw new Error(`body cell at column ${index} has no paragraph`);
        }
        const range = document.createRange();
        range.selectNodeContents(paragraph);
        return [new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size];
      }
      return rows.map((row) => {
        const cell = row.cells[index];
        if (cell === undefined) return "";
        if (read === "words") {
          const clone = cell.cloneNode(true) as HTMLElement;
          for (const hidden of clone.querySelectorAll(".dispatch-reference-text")) hidden.remove();
          return (clone.textContent ?? "").replace(/\s+/gu, " ").trim();
        }
        const refLink = cell.querySelector<HTMLAnchorElement>(
          "a[data-dispatch-href], a[data-dispatch-ref]"
        );
        const dispatchHref =
          refLink?.getAttribute("data-dispatch-href") ?? refLink?.getAttribute("data-dispatch-ref");
        if (dispatchHref?.startsWith("dispatch://")) {
          return dispatchHref.slice("dispatch://".length);
        }
        const anchor = cell.querySelector<HTMLAnchorElement>("a[href]");
        const href = anchor?.getAttribute("href") ?? "";
        const match = /\/issues\/([A-Z]+-\d+)/u.exec(href);
        if (match?.[1] !== undefined) return match[1];
        return (cell.textContent ?? "").replace(/\s+/gu, " ").trim();
      });
    },
    [colIndex, reading] as const
  );
}

/** Reads trimmed visible text of column `colIndex` across every visible body row of `table`. */
function visibleColumnValues(table: Locator, colIndex: number): Promise<string[]> {
  return visibleCells(table, colIndex, "words");
}

/** Reads the canonical issue key referenced in column `colIndex` across visible body rows. */
function visibleReferenceKeys(table: Locator, colIndex: number): Promise<string[]> {
  return visibleCells(table, colIndex, "keys");
}

/** Verifies the header row is the first visible `<tr>` inside `table` and carries `count` headers. */
async function expectHeaderFirst(table: Locator, count: number, place: string): Promise<void> {
  const firstRowHeaders = await table.evaluate((element) => {
    const visible = [...element.querySelectorAll<HTMLTableRowElement>("tr")].find(
      (row) => !row.hidden && getComputedStyle(row).display !== "none" && !row.closest("[hidden]")
    );
    return visible?.querySelectorAll(":scope > th").length ?? 0;
  });
  expect(firstRowHeaders, `${place}: header row stays first`).toBe(count);
}

/** Counts rendered text lines inside the first visible body row's cell at `colIndex`. */
async function firstBodyCellLines(table: Locator, colIndex: number): Promise<number> {
  const [lines] = await visibleCells(table, colIndex, "lines");
  return lines ?? 0;
}

/** Drags the right resize edge of header `colIndex` by `deltaX` CSS pixels using mouse, CDP pen,
 *  or CDP touch. Scrolls the frame slightly right first when a positive drag would pass the
 *  viewport edge on narrow screens. */
async function dragResizeEdge(
  page: Page,
  table: Locator,
  colIndex: number,
  deltaX: number,
  mode: DragMode
): Promise<void> {
  const handle = table
    .locator("th")
    .nth(colIndex)
    .locator("[data-markdown-table-header-resize] > span");
  await handle.scrollIntoViewIfNeeded();
  let box = await settledValue(`the resize edge of column ${colIndex}`, () => handle.boundingBox());
  if (box === null) throw new Error(`resize edge for column ${colIndex} is not visible`);
  const viewport = page.viewportSize();
  if (deltaX > 0 && viewport !== null && box.x + box.width / 2 + deltaX > viewport.width - 12) {
    const shift = box.x + box.width / 2 + deltaX - (viewport.width - 24);
    await table.evaluate((element, amount) => {
      const scrollBox = element.closest("[data-markdown-table-scroll]");
      if (scrollBox instanceof HTMLElement) scrollBox.scrollLeft += amount;
    }, shift);
    box = await settledValue(`the resize edge of column ${colIndex} scrolled into view`, () =>
      handle.boundingBox()
    );
    if (box === null) throw new Error(`resize edge for column ${colIndex} scrolled out of view`);
  }
  const from = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  const to = { x: from.x + deltaX, y: from.y };
  if (mode === "touch") {
    await touchDrag(page, from, to, 0, 12);
    return;
  }
  if (mode === "pen") {
    const cdp = await page.context().newCDPSession(page);
    try {
      await cdp.send("Input.dispatchMouseEvent", {
        button: "left",
        buttons: 1,
        clickCount: 1,
        pointerType: "pen",
        type: "mousePressed",
        x: from.x,
        y: from.y,
      });
      const steps = 10;
      for (let step = 1; step <= steps; step += 1) {
        await cdp.send("Input.dispatchMouseEvent", {
          button: "left",
          buttons: 1,
          pointerType: "pen",
          type: "mouseMoved",
          x: from.x + ((to.x - from.x) * step) / steps,
          y: from.y,
        });
      }
      await cdp.send("Input.dispatchMouseEvent", {
        button: "left",
        buttons: 0,
        clickCount: 1,
        pointerType: "pen",
        type: "mouseReleased",
        x: to.x,
        y: to.y,
      });
    } finally {
      await cdp.detach();
    }
    return;
  }
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 10 });
  await page.mouse.up();
}

/** Captures the stored Markdown, version list, and (when `withCli` is true) `dispatch doc-read`
 *  output for an artifact so a row can assert zero writes after frame interactions. */
async function snapshotDocument(artifactId: string, issueKey: string, withCli: boolean) {
  const [text, artifact] = await Promise.all([
    getArtifactText(artifactId),
    getArtifact(artifactId),
  ]);
  const markdown = text.markdown;
  const versions = artifact.versions ?? [];
  let cliStdout: string | undefined;
  if (withCli) {
    const home = mkdtempSync(join(tmpdir(), "dispatch-cli-table-"));
    try {
      const read = await runDispatch(["doc-read", "--issue", issueKey, "--artifact", "spec"], home);
      expect(read.code, `dispatch doc-read failed: ${read.stdout}${read.stderr}`).toBe(0);
      cliStdout = read.stdout;
    } finally {
      rmSync(home, { force: true, recursive: true });
    }
  }
  return { cliStdout, markdown, versions };
}

/** The editor place and the post place whose tables must take their frame's width, as
 *  `visitBlockPlaces` names them. */
const NEW_ISSUE_EDITOR = "new issue page's editor box";
const LIVE_AGENT_TURN = "agent-turn-text";

/** Runs the five reads of a framed place on one place's 4-column, 6-body-row table: frame bar
 *  and scroll box, the layout its independently measured widths call for, sort, search, and
 *  80 px edge drag. A table that `fills` takes its frame's width, its long column wider than
 *  24em plus padding. Every failure names `place`. */
async function expectFramedPlace(
  place: string,
  table: Locator,
  testInfo: TestInfo,
  fills: boolean
): Promise<void> {
  await expect(table, `${place}: table is drawn`).toHaveCount(1);
  await expect(table, `${place}: table is visible`).toBeVisible();
  const frame = frameOf(table);
  const bar = frame.locator("[data-markdown-table-bar]");
  const scrollBox = frame.locator("[data-markdown-table-scroll]");
  await expect(frame, `${place}: frame is drawn`).toBeVisible();
  await expect(bar, `${place}: frame bar is drawn`).toBeVisible();
  await expect(scrollBox, `${place}: frame scroll box is drawn`).toBeVisible();
  await expect(bar, `${place}: bar counts 6 rows`).toContainText("6 rows");
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${place}: header slots`
  ).toHaveText([...CONTROL_PLACE_HEADERS]);

  // 1. The layout the table's own one-line and narrowest widths call for in this place's frame.
  const reading = await readTable(place, table);
  await keepReading(place, reading, testInfo);
  const words = await table.evaluate(
    (element) =>
      element.querySelector("td:nth-child(2) > p")?.textContent?.trim().split(/\s+/u).length
  );
  expect(words, `${place}: long cell holds 60 words`).toBe(60);
  const layout = expectLayout(place, reading, PX_TOLERANCE);
  const long = reading.columns[1];
  if (long === undefined) throw new Error(`${place}: table has no long column`);
  for (const { heading, lines } of reading.columns.filter((column) => column !== long)) {
    expect(lines, `${place}: no cell of ${heading} wraps`).toEqual(lines.map(() => 1));
  }
  if (fills) {
    expect(layout, `${place}: the table takes its frame's width`).toBe("frame");
    expect(
      long.content,
      `${place}: the long column is wider than 24em plus padding`
    ).toBeGreaterThan(long.em24 + PX_TOLERANCE);
  }

  // 2. One press on a sort control sorts the rows.
  await frame.getByRole("button", { name: "Sort by Name" }).click();
  await expect
    .poll(() => visibleColumnValues(table, 0), { message: `${place}: sorted ascending by Name` })
    .toEqual(["Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot"]);

  // 3. One search in Search and filter keeps only the matching rows.
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("searchbox", { name: "Search this table" }).fill("cobalt");
  await expect
    .poll(() => visibleColumnValues(table, 0), { message: `${place}: search keeps matching rows` })
    .toEqual(["Alpha", "Charlie"]);
  await expect(bar, `${place}: search count`).toContainText("2 of 6 rows");
  await frame.getByRole("button", { exact: true, name: "Close" }).click();
  await expect(bar, `${place}: closed bar restores 6 rows`).toContainText("6 rows");

  // 4. Dragging the first header's right edge 80 px right makes that column 80 px wider.
  const before = (await headerWidths(table))[0];
  await dragResizeEdge(table.page(), table, 0, 80, "mouse");
  const after = (await headerWidths(table))[0];
  expectPixels(after, before + 80, `${place}: drag makes column 80 px wider`);
}

// SLOW(>=2s): seeds real records and drives sort, search and drag across all five editor mounts.
test("each place draws the frame: editor", async ({ browser, page }, testInfo) => {
  await page.setViewportSize({ ...DESKTOP, width: READING_PANE_WIDTH });
  const places: string[] = [];
  await visitBlockPlaces(
    browser,
    page,
    testInfo.project.name,
    "editors",
    controlPlaceTable,
    (place, scope, mount) => {
      places.push(place);
      return expectFramedPlace(place, tableIn(scope, mount), testInfo, place === NEW_ISSUE_EDITOR);
    }
  );
  expect(places, "the editor places hold the new issue page's editor box").toContain(
    NEW_ISSUE_EDITOR
  );
});

// SLOW(>=2s): seeds real records and drives sort, search and drag across all six post surfaces.
test("each place draws the frame: posts", async ({ browser, page }, testInfo) => {
  await page.setViewportSize({ ...DESKTOP, width: READING_PANE_WIDTH });
  const places: string[] = [];
  await visitBlockPlaces(
    browser,
    page,
    testInfo.project.name,
    "control-posts",
    controlPlaceTable,
    (place, scope, mount) => {
      places.push(place);
      return expectFramedPlace(place, tableIn(scope, mount), testInfo, place === LIVE_AGENT_TURN);
    }
  );
  expect(places, "the post places hold the live agent turn").toContain(LIVE_AGENT_TURN);
});

/** Raw addresses can size a column differently from their resolved status/key names. */
async function expectTableReferences(
  table: Locator,
  refs: readonly SeededRefIssue[]
): Promise<void> {
  for (const ref of refs) {
    await expectIssueReference(
      table
        .locator(
          `a[data-dispatch-href="dispatch://${ref.key}"], a[data-dispatch-ref="dispatch://${ref.key}"]`
        )
        .first(),
      ref
    );
  }
}

/** A second person's reading of a table: their table, and the widths its columns started at. */
interface PeerWidths {
  readonly startWidths: readonly number[];
  readonly table: Locator;
}

/** The second person's `table` in `place`, with its start widths read once they settle. */
async function peerWidthsOf(
  table: Locator,
  place: string,
  refs: readonly SeededRefIssue[]
): Promise<PeerWidths> {
  await expect(table, `${place}: the second person's table is visible`).toBeVisible();
  await expectTableReferences(table, refs);
  const startWidths = await settledValue(`${place}: the second person's start widths`, () =>
    headerWidths(table)
  );
  return { startWidths, table };
}

/** The second person's columns, where there is one, keep their start widths, after `step`. */
async function expectPeerWidths(
  peer: PeerWidths | undefined,
  place: string,
  step: string
): Promise<void> {
  if (peer === undefined) return;
  const widths = await headerWidths(peer.table);
  for (let col = 0; col < peer.startWidths.length; col += 1) {
    expectPixels(
      widths[col],
      peer.startWidths[col],
      `${place} (${step}): peer reader column ${col} keeps start width`
    );
  }
}

/** Runs the drag-resize assertions on one table (spec or comment), including mouse/touch, pen on
 *  desktop, 3em floor with text wrap, untouched sibling columns, optional peer isolation, and
 *  reload reset. */
async function expectDragResize(
  page: Page,
  table: Locator,
  place: string,
  refs: readonly SeededRefIssue[],
  options?: {
    readonly peer?: PeerWidths;
    readonly reopenAfterReload?: () => Promise<Locator>;
  }
): Promise<void> {
  const phone = isPhone(page);
  const primaryMode: DragMode = phone ? "touch" : "mouse";
  await expect(table, `${place}: table is visible`).toBeVisible();
  await expectTableReferences(table, refs);
  const startWidths = await settledValue(`${place}: the start widths`, () => headerWidths(table));
  const floor = await columnFloor(table, 1);
  expect(startWidths[1], `${place}: second column starts wider than 3em floor`).toBeGreaterThan(
    floor + COLUMN_STEP
  );

  /** Every column but the one dragged keeps its start width, after `step`. */
  const expectSiblings = (widths: readonly number[], step: string) => {
    for (let col = 0; col < startWidths.length; col += 1) {
      if (col === 1) continue;
      expectPixels(
        widths[col],
        startWidths[col],
        `${place} (${step}): sibling column ${col} unchanged`
      );
    }
  };

  // Drag 80 px right -> 80 px wider (2 px); sibling columns and peer reader stay unchanged.
  await dragResizeEdge(page, table, 1, 80, primaryMode);
  const wider = await headerWidths(table);
  expectPixels(wider[1], startWidths[1] + 80, `${place} (${primaryMode}): +80px drag`);
  expectSiblings(wider, "+80px");
  await expectPeerWidths(options?.peer, place, "+80px");

  // Drag 1,000 px left -> 3em floor + padding, text wraps, sibling columns and peer unchanged.
  await dragResizeEdge(page, table, 1, -1_000, primaryMode);
  const narrowed = await headerWidths(table);
  expectPixels(narrowed[1], floor, `${place} (${primaryMode}): -1000px drag clamps to 3em floor`);
  expect(
    await firstBodyCellLines(table, 1),
    `${place} (${primaryMode}): text wraps inside 3em column`
  ).toBeGreaterThan(1);
  expectSiblings(narrowed, "-1000px");
  await expectPeerWidths(options?.peer, place, "-1000px");

  // On desktop Chromium, also verify CDP pen input (`pointerType: "pen"`).
  if (!phone) {
    await dragResizeEdge(page, table, 1, 80, "pen");
    const penWider = await headerWidths(table);
    expectPixels(penWider[1], narrowed[1] + 80, `${place} (pen): +80px drag`);
    expectSiblings(penWider, "pen");
  }

  await page.reload();
  const reloaded =
    options?.reopenAfterReload === undefined ? table : await options.reopenAfterReload();
  await expect(reloaded, `${place}: table redraws after reload`).toBeVisible();
  await expectTableReferences(reloaded, refs);
  // The reference decorations change before the width watcher's next animation-frame read.
  const afterReload = await settledValue(`${place}: the reloaded start widths`, () =>
    headerWidths(reloaded)
  );
  for (let col = 0; col < startWidths.length; col += 1) {
    expectPixels(
      afterReload[col],
      startWidths[col],
      `${place} (reload): column ${col} start width`
    );
  }
}

// SLOW(>=2s): drives mouse, pen and touch drags on spec and comment, checks a peer reader, reload
// and stored Markdown/versions.
test("resize with mouse, pen and touch @phone", async ({ browser, page }, testInfo) => {
  const phone = isPhone(page);
  if (!phone) await page.setViewportSize(DESKTOP);
  const { comment, issue, refs } = await seedTableSpecAndComment();
  const before = await snapshotDocument(
    issue.primary_artifact_id,
    issue.key,
    testInfo.project.name === "chromium"
  );

  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const peer = await peerWidthsOf(
      (await openSpecTables(bobPage, issue.key)).first(),
      "spec",
      refs
    );

    const specTable = (await openSpecTables(page, issue.key)).first();
    await expectDragResize(page, specTable, "spec", refs, { peer });

    const commentTable = await openCommentTable(page, issue.key, comment.id);
    await expectDragResize(page, commentTable, "comment", refs, {
      reopenAfterReload: () => expandCommentTable(page, comment.id),
    });
  } finally {
    await bob.close();
  }

  const after = await snapshotDocument(
    issue.primary_artifact_id,
    issue.key,
    testInfo.project.name === "chromium"
  );
  expect(after.markdown, "stored Markdown unchanged after drags").toBe(before.markdown);
  expect(after.versions, "artifact versions unchanged after drags").toEqual(before.versions);
  if (before.cliStdout !== undefined) {
    expect(after.cliStdout, "dispatch doc-read unchanged after drags").toBe(before.cliStdout);
  }
});

/** Drives the Columns menu width controls with clicks alone (no held pointer moves) and then with
 *  the keyboard alone (Tab, Enter, arrow keys) on one table, reading Stage's width after each
 *  step, and after each the second person's columns, where there is one, at their start widths. */
async function expectMenuResize(
  page: Page,
  table: Locator,
  place: string,
  refs: readonly SeededRefIssue[],
  peer?: PeerWidths
): Promise<void> {
  await expect(table, `${place}: table is visible`).toBeVisible();
  await expectTableReferences(table, refs);
  const frame = frameOf(table);
  const startWidths = await settledValue(`${place}: the start widths`, () => headerWidths(table));
  const startWidth = startWidths[1];
  const floor = await columnFloor(table, 1);
  /** Stage is `width` wide after `step`, and the second person's columns keep their start
   *  widths. */
  const expectStage = async (width: number, step: string) => {
    expectPixels((await headerWidths(table))[1], width, `${place}: ${step}`);
    await expectPeerWidths(peer, place, step);
  };

  const columnsTrigger = frame.getByRole("button", { exact: true, name: "Columns" });
  await columnsTrigger.click();
  const dialog = page.getByRole("dialog", { name: "Columns" });
  await expect(dialog, `${place}: Columns menu opens`).toBeVisible();

  const narrower = dialog.getByRole("button", { exact: true, name: "Make Stage narrower" });
  const wider = dialog.getByRole("button", { exact: true, name: "Make Stage wider" });
  const reset = dialog.getByRole("button", { exact: true, name: "Stage default width" });

  // Narrower gives 24 px less.
  await narrower.click();
  await expectStage(startWidth - COLUMN_STEP, "Narrower -24px");

  // Wider gives 24 px more (back to start), then once more (+24 from start) so Default resets it.
  await wider.click();
  await expectStage(startWidth, "Wider +24px");
  await wider.click();
  await expectStage(startWidth + COLUMN_STEP, "Wider +48px");

  // Default width restores start width.
  await reset.click();
  await expectStage(startWidth, "Default restores start width");

  // Narrower pressed until the width stops changing gives 3em plus its padding.
  const stepsToFloor = Math.ceil((startWidth - floor) / COLUMN_STEP);
  for (let step = 0; step < stepsToFloor; step += 1) {
    await narrower.click();
  }
  await expectStage(floor, "Narrower stops at 3em floor");
  await expect(narrower, `${place}: Narrower is held at 3em floor`).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  // Pressing once more at the floor (held via aria-disabled) changes nothing.
  await narrower.click({ force: true });
  await expectStage(floor, "extra Narrower click holds 3em");

  // Restore start width and close the menu.
  await reset.click();
  await expectStage(startWidth, "reset before keyboard pass");
  await page.keyboard.press("Escape");
  await expect(dialog, `${place}: Columns menu closes`).toHaveCount(0);

  // Keyboard alone (Tab, Enter, and arrow keys): move focus before the table, Tab to Columns,
  // open the menu with Enter, and walk Stage's controls with the arrows, Enter on each.
  const beforeTarget =
    place === "spec"
      ? table.locator('xpath=ancestor::*[@contenteditable="true"][1]')
      : table
          .locator("xpath=ancestor::div[contains(@class,'dispatch-markdown')][1]")
          .getByRole("link", { name: "Before table" });
  await beforeTarget.focus();
  await expect(beforeTarget, `${place}: focus stands before the table`).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(columnsTrigger, `${place}: Tab reaches Columns trigger`).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(dialog, `${place}: Enter opens Columns menu`).toBeVisible();
  // Focus starts on row 0 ("Make Recommendation narrower"). ArrowDown moves to the same place of
  // row 1, "Make Stage narrower", ArrowRight to "Make Stage wider", ArrowLeft back, and ArrowRight
  // twice from there to "Stage default width". The arrows stop only on a control the keyboard
  // reaches (`focusableIn`): one given `tabindex="-1"` is passed over, and the walk fails there.
  await page.keyboard.press("ArrowDown");
  await expect(narrower, `${place}: ArrowDown moves to Stage narrower`).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(wider, `${place}: ArrowRight moves to Stage wider`).toBeFocused();
  await page.keyboard.press("Enter");
  await expectStage(startWidth + COLUMN_STEP, "keyboard Enter on Wider widens Stage by 24 px");
  await page.keyboard.press("ArrowLeft");
  await expect(narrower, `${place}: ArrowLeft moves back to Stage narrower`).toBeFocused();
  await page.keyboard.press("Enter");
  await expectStage(startWidth, "keyboard Enter on Narrower narrows Stage by 24 px");
  await page.keyboard.press("Enter");
  await expectStage(startWidth - COLUMN_STEP, "keyboard Enter on Narrower again, 24 px less");
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  await expect(reset, `${place}: ArrowRight twice moves to Stage default width`).toBeFocused();
  await page.keyboard.press("Enter");
  await expectStage(startWidth, "keyboard Enter on Default width restores the start width");
  await page.keyboard.press("Escape");
  await expect(dialog, `${place}: Escape closes the Columns menu`).toHaveCount(0);
}

// SLOW(>=2s): exercises click-only and keyboard-only Columns menu width controls on spec and
// comment, with a second person reading each, and the stored Markdown and versions.
test("resize from Columns without a drag @phone", async ({ browser, page }, testInfo) => {
  test.setTimeout(120_000);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  await page.addInitScript(() => {
    window.__heldPointerMoves = 0;
    window.addEventListener(
      "pointermove",
      (event) => {
        if (event.buttons !== 0) window.__heldPointerMoves = (window.__heldPointerMoves ?? 0) + 1;
      },
      { capture: true }
    );
  });

  const { comment, issue, refs } = await seedTableSpecAndComment({
    beforeTable: "[Before table](https://example.com)",
  });
  const withCli = testInfo.project.name === "chromium";
  const before = await snapshotDocument(issue.primary_artifact_id, issue.key, withCli);

  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const specPeer = await peerWidthsOf(
      (await openSpecTables(bobPage, issue.key)).first(),
      "spec",
      refs
    );
    const specTable = (await openSpecTables(page, issue.key)).first();
    await expectMenuResize(page, specTable, "spec", refs, specPeer);

    const commentPeer = await peerWidthsOf(
      await openCommentTable(bobPage, issue.key, comment.id),
      "comment",
      refs
    );
    const commentTable = await openCommentTable(page, issue.key, comment.id);
    await expectMenuResize(page, commentTable, "comment", refs, commentPeer);
  } finally {
    await bob.close();
  }

  const heldMoves = await page.evaluate(() => window.__heldPointerMoves ?? 0);
  expect(heldMoves, "no pointer move with a button held occurred during menu resizing").toBe(0);

  const after = await snapshotDocument(issue.primary_artifact_id, issue.key, withCli);
  expect(after.markdown, "stored Markdown unchanged by the Columns menu").toBe(before.markdown);
  expect(after.versions, "artifact versions unchanged by the Columns menu").toEqual(
    before.versions
  );
  if (before.cliStdout !== undefined) {
    expect(after.cliStdout, "dispatch doc-read unchanged by the Columns menu").toBe(
      before.cliStdout
    );
  }
});

/** The second person's `table`, once its frame counts the seeded table's rows. */
async function framedPeerTable(table: Locator): Promise<Locator> {
  await expect(
    frameOf(table).locator("[data-markdown-table-bar]"),
    "the second person's frame counts the rows"
  ).toContainText(`${SEEDED_ROW_COUNT} rows`);
  return table;
}

/** The second person's table, where there is one, shows every row in the order of the document,
 *  with no sort and no chip, after `step`: what one reader makes of the table's view reaches no
 *  other reader. */
async function expectPeerUntouched(
  peerTable: Locator | undefined,
  place: string,
  step: string
): Promise<void> {
  if (peerTable === undefined) return;
  const peerFrame = frameOf(peerTable);
  expect(
    await visibleColumnValues(peerTable, 9),
    `${place} (${step}): the second person's rows are in the order of the document`
  ).toEqual(Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => seededCodeOf(row)));
  await expect(
    peerFrame.locator("th[aria-sort]"),
    `${place} (${step}): the second person's table is sorted`
  ).toHaveCount(0);
  await expect(
    control(peerFrame, CONTROL.chip),
    `${place} (${step}): the second person's table shows a chip`
  ).toHaveCount(0);
}

/** The reads a page makes for the references to `keys`, held from the moment it asks for them
 *  until `release`: no reference to one of those issues can draw its title before then. */
interface HeldTitleReads {
  /** Which of `keys` a read was held for, in the order of `keys`. */
  readonly held: () => string[];
  /** Lets every held read through, and each later one at once. */
  readonly release: () => void;
}

/** Holds each API read of `page` that names one of `keys`, so a row can read a sort by
 *  references before any of their titles draws, and again once they have. */
async function holdTitleReads(page: Page, keys: readonly string[]): Promise<HeldTitleReads> {
  // A key and no digit after it, so the hold on CORE-1 takes no read of CORE-10.
  const names = keys.map((key) => new RegExp(`${key}(?![0-9])`, "u"));
  const namedIn = (url: string) => keys.filter((_, at) => names[at]?.test(url));
  const held = new Set<string>();
  const { promise: released, resolve } = Promise.withResolvers<void>();
  // The route stays for the life of the page: an unroute while a read it let through is still
  // being continued answers that continue "Route is already handled".
  await page.route(
    (url) => url.pathname.startsWith("/api/") && namedIn(decodeURIComponent(url.href)).length > 0,
    async (route: Route) => {
      for (const key of namedIn(decodeURIComponent(route.request().url()))) held.add(key);
      await released;
      await route.continue();
    }
  );
  return { held: () => keys.filter((key) => held.has(key)), release: resolve };
}

/** Runs every sort check on one table (spec or comment): mixed natural order + empty
 *  last + tie stability, a reference sort read before the references' titles draw and again 5 s
 *  after they have, single-column replacement, header first, `aria-sort` + `columnheader` role,
 *  and sort chip clearing; after each press, the second person's `peerTable` keeps the order of
 *  the document. `titles` holds the references' title reads from before the table opened. */
async function expectTableSort(
  page: Page,
  table: Locator,
  refs: readonly [
    { readonly key: string; readonly status: "triage"; readonly title: string },
    { readonly key: string; readonly status: "triage"; readonly title: string },
    { readonly key: string; readonly status: "triage"; readonly title: string },
  ],
  place: string,
  titles: HeldTitleReads,
  peerTable?: Locator
): Promise<void> {
  await expect(table, `${place}: table is visible`).toBeVisible();
  const frame = frameOf(table);

  const docMixed = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => seededMixedOf(row));
  const expectedAsc = [
    ...Array(4).fill("9"),
    ...Array(4).fill("10"),
    ...Array(4).fill("apple"),
    ...Array(4).fill("Banana"),
    ...Array(5).fill("item-998"),
    ...Array(5).fill("item-1075"),
    ...Array(4).fill(""),
  ];
  const expectedDesc = [
    ...Array(5).fill("item-1075"),
    ...Array(5).fill("item-998"),
    ...Array(4).fill("Banana"),
    ...Array(4).fill("apple"),
    ...Array(4).fill("10"),
    ...Array(4).fill("9"),
    ...Array(4).fill(""),
  ];
  // Tie stability: the four "9" rows (indices 3, 10, 17, 24) and four empty rows (4, 11, 18, 25)
  // keep their document-order Code values after sorting.
  const nineCodes = [3, 10, 17, 24].map(seededCodeOf);
  const emptyCodes = [4, 11, 18, 25].map(seededCodeOf);

  const mixedHeader = frame.getByRole("columnheader", { name: /^Mixed\b/ });
  const mixedSort = frame.getByRole("button", { name: "Sort by Mixed" });

  await expect(mixedHeader, `${place}: Mixed has no aria-sort initially`).not.toHaveAttribute(
    "aria-sort"
  );

  // 1st press -> ascending.
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed aria-sort ascending`).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Mixed asc)`);
  expect(await visibleColumnValues(table, 6), `${place}: Mixed ascending order`).toEqual(
    expectedAsc
  );
  const ascCodes = await visibleColumnValues(table, 9);
  expect(ascCodes.slice(0, 4), `${place}: tied "9" rows keep document order`).toEqual(nineCodes);
  expect(ascCodes.slice(-4), `${place}: empty rows stay last in document order`).toEqual(
    emptyCodes
  );
  const ascChip = frame.getByRole("button", { name: /^Sorted by Mixed, A to Z/ });
  await expect(ascChip, `${place}: ascending sort chip`).toBeVisible();
  await expectPeerUntouched(peerTable, place, "Mixed asc");

  // 2nd press -> descending.
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed aria-sort descending`).toHaveAttribute(
    "aria-sort",
    "descending"
  );
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Mixed desc)`);
  expect(await visibleColumnValues(table, 6), `${place}: Mixed descending order`).toEqual(
    expectedDesc
  );
  const descCodes = await visibleColumnValues(table, 9);
  expect(descCodes.slice(-4), `${place}: empty rows stay last on descending`).toEqual(emptyCodes);
  await expect(
    frame.getByRole("button", { name: /^Sorted by Mixed, Z to A/ }),
    `${place}: descending sort chip`
  ).toBeVisible();
  await expectPeerUntouched(peerTable, place, "Mixed desc");

  // 3rd press -> document order, aria-sort absent, chip gone.
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed aria-sort cleared`).not.toHaveAttribute("aria-sort");
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Mixed cleared)`);
  expect(await visibleColumnValues(table, 6), `${place}: Mixed restored to doc order`).toEqual(
    docMixed
  );
  await expect(control(frame, CONTROL.chip), `${place}: sort chip gone`).toHaveCount(0);
  await expectPeerUntouched(peerTable, place, "Mixed cleared");

  // Sort by Reference column: orders by issue keys (including the worded Dispatch link), read
  // while no reference has its title, and identical 5 s after the titles have drawn.
  const refKeys: readonly [string, string, string] = [refs[0].key, refs[1].key, refs[2].key];
  const expectedRefAsc = [
    ...Array(10).fill(refs[0].key),
    ...Array(10).fill(refs[1].key),
    ...Array(10).fill(refs[2].key),
  ];
  const refHeader = frame.getByRole("columnheader", { name: /^Reference\b/ });
  await frame.getByRole("button", { name: "Sort by Reference" }).click();
  await expect(refHeader, `${place}: Reference aria-sort ascending`).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Reference asc)`);
  const orderBeforeTitles = await visibleReferenceKeys(table, 7);
  expect(orderBeforeTitles, `${place}: Reference sorted by canonical issue keys`).toEqual(
    expectedRefAsc
  );
  expect(titles.held(), `${place}: each reference's title read was held at the first read`).toEqual(
    refKeys
  );
  titles.release();
  await expectTableReferences(table, refs);
  // A sort by drawn titles would order the rows again as the titles arrive; the order is read
  // again 5 s after they have drawn.
  await page.waitForTimeout(5_000);
  expect(
    await visibleReferenceKeys(table, 7),
    `${place}: Reference order unchanged 5 s after the titles drew`
  ).toEqual(orderBeforeTitles);
  await expectPeerUntouched(peerTable, place, "Reference asc");

  // Press a second column's sort control -> removes Reference's sort and sorts by Team.
  const teamHeader = frame.getByRole("columnheader", { name: /^Team\b/ });
  await frame.getByRole("button", { name: "Sort by Team" }).click();
  await expect(refHeader, `${place}: prior Reference aria-sort removed`).not.toHaveAttribute(
    "aria-sort"
  );
  await expect(teamHeader, `${place}: Team aria-sort ascending`).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Team asc)`);
  expect(await visibleColumnValues(table, 8), `${place}: sorted by Team`).toEqual([
    ...Array(12).fill("Alpha"),
    ...Array(10).fill("Beta"),
    ...Array(8).fill("Gamma"),
  ]);
  await expectPeerUntouched(peerTable, place, "Team asc");

  // Press the sort chip -> returns to document order and clears aria-sort.
  const teamChip = frame.getByRole("button", { name: /^Sorted by Team, A to Z/ });
  await expect(teamChip, `${place}: Team sort chip visible`).toBeVisible();
  await teamChip.click();
  await expect(teamHeader, `${place}: Team aria-sort cleared by chip`).not.toHaveAttribute(
    "aria-sort"
  );
  await expect(control(frame, CONTROL.chip), `${place}: chip removed`).toHaveCount(0);
  const docRefs = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) =>
    seededReferenceKeyOf(row, refKeys)
  );
  expect(await visibleReferenceKeys(table, 7), `${place}: document order restored`).toEqual(
    docRefs
  );
  expect(await visibleColumnValues(table, 8), `${place}: Team document order restored`).toEqual(
    Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => seededTeamOf(row))
  );
  await expectPeerUntouched(peerTable, place, "Team chip");
}

// SLOW(>=2s): tests full sort cycles, a reference sort read before and 5 s after the titles draw,
// and chip clearing in spec and comment, with a second person reading each after each press.
// @webkit @firefox: WebKit and Firefox must expose `columnheader` with matching `aria-sort` states
// and keep natural collator ordering on projected editor and post tables.
test("sort cycles, stays stable and clears @phone @webkit @firefox", async ({ browser, page }) => {
  test.setTimeout(120_000);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue, refs } = await seedTableSpecAndComment();
  const refKeys = refs.map((ref) => ref.key);
  const before = await snapshotDocument(issue.primary_artifact_id, issue.key, false);

  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const bobSpec = await framedPeerTable((await openSpecTables(bobPage, issue.key)).first());
    await expect(connectedDot(bobPage)).toHaveText("connected");
    await expectPeerUntouched(bobSpec, "spec", "before the first press");
    const specTitles = await holdTitleReads(page, refKeys);
    const specTable = (await openSpecTables(page, issue.key)).first();
    await expect(connectedDot(page)).toHaveText("connected");
    await expectTableSort(page, specTable, refs, "spec", specTitles, bobSpec);

    const bobComment = await framedPeerTable(
      await openCommentTable(bobPage, issue.key, comment.id)
    );
    await expectPeerUntouched(bobComment, "comment", "before the first press");
    const commentTitles = await holdTitleReads(page, refKeys);
    const commentTable = await openCommentTable(page, issue.key, comment.id);
    await expectTableSort(page, commentTable, refs, "comment", commentTitles, bobComment);
  } finally {
    await bob.close();
  }

  const after = await snapshotDocument(issue.primary_artifact_id, issue.key, false);
  expect(after.markdown, "stored Markdown unchanged after sorts").toBe(before.markdown);
  expect(after.versions, "artifact versions unchanged after sorts").toEqual(before.versions);
});

// SLOW(>=2s): seeds a spec whose first column a worded link to an issue sets, and sorts it. A sort
// shows the rows as copies; they draw that link as the editor's own rows do, so its column keeps
// its width.
// @webkit @firefox: auto table layout over each column's narrowest and one-line widths, and a
// reference's words in a cell, which each engine draws at its own width.
test("a sort moves no column that a worded link to an issue sets @webkit @firefox", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Zebra target" });
  const worded = `[Zebra rollout link words](dispatch://${target.key})`;
  const spec = [
    "Words before the table.",
    "",
    "| Link | Code |",
    "| --- | --- |",
    `| ${worded} | b-2 |`,
    `| dispatch://${target.key} | a-1 |`,
    `| [x](dispatch://${target.key}) | c-3 |`,
    "",
  ].join("\n");
  const issue = await createIssue({ project: "CORE", spec, title: "A worded link sets a column" });
  const table = (await openSpecTables(page, issue.key, 1)).first();
  const frame = frameOf(table);
  const linkWidths = (body: string) =>
    table.evaluate((element, selector) => {
      const range = document.createRange();
      return [...element.querySelectorAll(`${selector} > tr`)].flatMap((row) => {
        const link = row.querySelector("td a");
        if (link === null) return [];
        range.selectNodeContents(link);
        return [
          { text: link.textContent?.trim() ?? "", width: range.getBoundingClientRect().width },
        ];
      });
    }, body);
  // The bare address draws its status mark once its issue is read: a worded link reads the same
  // issue, so from then on the shown rows could draw a mark beside its words.
  const content = "tbody[data-markdown-table-content]";
  await expect(table.locator(`${content} a svg[data-status-glyph]`).first()).toBeVisible();
  const atRest = await linkWidths(content);
  const widest = atRest.reduce((one, other) => (other.width > one.width ? other : one));
  expect(widest.text, "the worded link is the widest text of its column").toBe(
    "Zebra rollout link words"
  );
  const rest = await settledValue("the widths at rest", () => headerWidths(table));

  await frame.getByRole("button", { name: "Sort by Code" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  const shown = "tbody[data-markdown-table-projected]";
  await expect(table.locator(`${shown} a svg[data-status-glyph]`).first()).toBeVisible();
  expect(await visibleColumnValues(table, 1), "sorted by Code").toEqual(["a-1", "b-2", "c-3"]);
  const sorted = await settledValue("the widths sorted", () => headerWidths(table));
  expectPixels(sorted[0] ?? 0, rest[0] ?? 0, "the Link column sorted, against its width at rest");
});

/** Runs every search and filter check on one table (spec or comment): initial closed
 *  state, shared `data-control` markers, two-word uppercase cross-cell search, 3-value list filter
 *  counts + option search + selection under search + chip removal, a search for a referenced
 *  issue's key and the reference column's list of the three keys, the 25-value text filter on a
 *  part of a value, counts, Clear, and Close; after each step the second person's `peerTable`
 *  shows the 30 rows in the order of the document and no chip. */
async function expectSearchAndFilter(
  page: Page,
  table: Locator,
  refKeys: readonly [string, string, string],
  place: string,
  peerTable?: Locator
): Promise<void> {
  await expect(table, `${place}: table is visible`).toBeVisible();
  const frame = frameOf(table);
  const bar = frame.locator("[data-markdown-table-bar]");
  const docRows = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => row);
  const docCodes = docRows.map(seededCodeOf);

  // Before pressing Search and filter: no search box, no column filter, no control row.
  await expect(
    control(frame, CONTROL.controlRow),
    `${place}: no control row initially`
  ).toHaveCount(0);
  await expect(control(frame, CONTROL.searchBox), `${place}: no search box initially`).toHaveCount(
    0
  );
  await expect(
    control(frame, CONTROL.columnFilter),
    `${place}: no column filter initially`
  ).toHaveCount(0);
  await expect(bar, `${place}: initial count`).toContainText("30 rows");

  // Open Search and filter -> shared ControlRow, SearchBox, and ColumnFilter on every header.
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await expect(control(frame, CONTROL.controlRow), `${place}: shared ControlRow`).toHaveCount(1);
  await expect(control(frame, CONTROL.searchBox), `${place}: shared SearchBox`).toHaveCount(1);
  await expect(control(frame, CONTROL.columnFilter), `${place}: 12 ColumnFilters`).toHaveCount(
    SEEDED_HEADERS.length
  );
  await expect(bar, `${place}: open count`).toContainText("30 of 30 rows");
  await expectPeerUntouched(peerTable, place, "Search and filter opened");

  // Type two words in capitals that appear together in 3 rows (in different cells) -> 3 rows show.
  const searchBox = frame.getByRole("searchbox", { name: "Search this table" });
  await searchBox.fill("COBALT LANTERN");
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: uppercase AND search keeps 3 rows`,
    })
    .toEqual(["delta-3", "delta-5", "delta-11"]);
  await expect(bar, `${place}: count after search`).toContainText("3 of 30 rows");
  await expectPeerUntouched(peerTable, place, "two words searched");

  // Open the 3-value column (Team) filter -> lists 3 values with row counts; searching narrows it.
  const teamFilter = frame.getByRole("button", { name: /^Filter Team\b/ });
  await teamFilter.scrollIntoViewIfNeeded();
  await teamFilter.click();
  const listbox = page.getByRole("listbox", { name: "Team options" });
  await expect(listbox, `${place}: Team list filter opens`).toBeVisible();
  const options = listbox.getByRole("option");
  await expect(options, `${place}: 3 Team options`).toHaveCount(3);
  await expect(
    listbox.getByRole("option", { name: "Alpha, 12 rows" }),
    `${place}: Alpha count`
  ).toBeVisible();
  await expect(
    listbox.getByRole("option", { name: "Beta, 10 rows" }),
    `${place}: Beta count`
  ).toBeVisible();
  await expect(
    listbox.getByRole("option", { name: "Gamma, 8 rows" }),
    `${place}: Gamma count`
  ).toBeVisible();

  // Type into the filter's search box -> leaves only matching values.
  await page.getByRole("combobox", { name: "Search Team" }).fill("alp");
  await expect(options, `${place}: filtered Team option list`).toHaveCount(1);
  await expect(listbox.getByRole("option", { name: "Alpha, 12 rows" })).toBeVisible();

  // Select Alpha -> only the 2 matching rows under the global search show.
  await listbox.getByRole("option", { name: "Alpha, 12 rows" }).click();
  await page.keyboard.press("Escape");
  await expect(listbox, `${place}: Team filter closes`).toHaveCount(0);
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: Team=Alpha intersected with search`,
    })
    .toEqual(["delta-3", "delta-11"]);
  await expect(bar, `${place}: count under search + Team filter`).toContainText("2 of 30 rows");
  await expectPeerUntouched(peerTable, place, "Team filtered");

  // A shared Chip shows for that filter, and pressing it removes the filter.
  const teamChip = frame.getByRole("button", { name: "Remove Team: Alpha filter" });
  await expect(teamChip, `${place}: filter chip carries shared data-control`).toHaveAttribute(
    "data-control",
    CONTROL.chip
  );
  await teamChip.click();
  await expect(teamChip, `${place}: Team chip removed`).toHaveCount(0);
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: removing chip restores the 3 search rows`,
    })
    .toEqual(["delta-3", "delta-5", "delta-11"]);
  await expect(bar, `${place}: count back to 3 of 30`).toContainText("3 of 30 rows");
  await expectPeerUntouched(peerTable, place, "Team chip removed");

  // A search for the key of one referenced issue keeps the rows that reference it: a reference
  // reads as its address, whatever name it draws, the worded link of row 28 among them.
  const [searchedKey] = refKeys;
  const keyRows = docRows.filter((row) => seededReferenceKeyOf(row, refKeys) === searchedKey);
  await searchBox.fill(searchedKey);
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: a search for ${searchedKey} keeps the rows that reference it`,
    })
    .toEqual(keyRows.map(seededCodeOf));
  await expect(bar, `${place}: count after the key's search`).toContainText(
    `${keyRows.length} of 30 rows`
  );
  await expectPeerUntouched(peerTable, place, "a key searched");

  // The filter of the column of references lists the three keys, each with its rows, and not the
  // names the references draw.
  const referenceFilter = frame.getByRole("button", { name: /^Filter Reference\b/ });
  await referenceFilter.scrollIntoViewIfNeeded();
  await referenceFilter.click();
  const referenceList = page.getByRole("listbox", { name: "Reference options" });
  await expect(referenceList, `${place}: Reference list filter opens`).toBeVisible();
  await expect(referenceList.getByRole("option"), `${place}: 3 Reference options`).toHaveCount(3);
  for (const key of refKeys) {
    const rows = docRows.filter((row) => seededReferenceKeyOf(row, refKeys) === key).length;
    await expect(
      referenceList.getByRole("option", { exact: true, name: `${key}, ${rows} rows` }),
      `${place}: the Reference filter lists ${key} with its ${rows} rows`
    ).toBeVisible();
  }
  await page.keyboard.press("Escape");
  await expect(referenceList, `${place}: Reference filter closes`).toHaveCount(0);

  // The search emptied: every row shows again.
  await searchBox.fill("");
  await expect
    .poll(() => visibleColumnValues(table, 9), { message: `${place}: an empty search keeps all` })
    .toEqual(docCodes);
  await expect(bar, `${place}: count after the search is emptied`).toContainText("30 of 30 rows");
  await expectPeerUntouched(peerTable, place, "search emptied");

  // Open the 25-value column (Code) filter -> a text box (not a list), which keeps each row whose
  // Code holds the typed text: "ta-2" is a part of eight rows' values and the whole of none.
  const part = "ta-2";
  const partRows = docRows.filter((row) => seededCodeOf(row).includes(part));
  const codeFilter = frame.getByRole("button", { exact: true, name: "Filter Code" });
  await codeFilter.scrollIntoViewIfNeeded();
  await codeFilter.click();
  await expect(
    page.getByRole("listbox", { name: "Code options" }),
    `${place}: 25-value column draws no list filter`
  ).toHaveCount(0);
  const codeInput = page.getByRole("textbox", { name: "Filter Code" });
  await expect(codeInput, `${place}: 25-value column draws text filter`).toBeVisible();
  await codeInput.fill(part);
  await page.keyboard.press("Escape");
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: the Code text filter keeps the rows whose Code holds "${part}"`,
    })
    .toEqual(partRows.map(seededCodeOf));
  await expect(bar, `${place}: count after Code text filter`).toContainText(
    `${partRows.length} of 30 rows`
  );
  await expect(
    frame.getByRole("button", { name: `Remove Code: ${part} filter` }),
    `${place}: Code filter chip`
  ).toHaveAttribute("data-control", CONTROL.chip);
  await expectPeerUntouched(peerTable, place, "Code filtered");

  // The key searched again, under the Code filter: the rows that hold both.
  await searchBox.fill(searchedKey);
  const bothRows = partRows.filter((row) => keyRows.includes(row));
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: the key's search under the Code filter`,
    })
    .toEqual(bothRows.map(seededCodeOf));
  await expect(bar, `${place}: count under search + Code filter`).toContainText(
    `${bothRows.length} of 30 rows`
  );
  await expectPeerUntouched(peerTable, place, "a key searched under the Code filter");

  // Also turn on a sort so Clear proves it removes search, filters, and sort together.
  const mixedHeader = frame.getByRole("columnheader", { name: /^Mixed\b/ });
  const mixedSort = frame.getByRole("button", { name: "Sort by Mixed" });
  await mixedSort.scrollIntoViewIfNeeded();
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed sorted before Clear`).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
  await expectPeerUntouched(peerTable, place, "Mixed sorted");

  // Clear removes search, filters, and sort; all 30 rows show in document order.
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(searchBox, `${place}: search cleared`).toHaveValue("");
  await expect(control(frame, CONTROL.chip), `${place}: all chips cleared`).toHaveCount(0);
  await expect(mixedHeader, `${place}: sort cleared`).not.toHaveAttribute("aria-sort");
  await expect
    .poll(() => visibleColumnValues(table, 9), { message: `${place}: all 30 rows restored` })
    .toEqual(docCodes);
  await expect(bar, `${place}: count back to 30 of 30`).toContainText("30 of 30 rows");
  await expectPeerUntouched(peerTable, place, "Clear");

  // Apply search + sort again, then Close hides control row and filters and restores doc order.
  await searchBox.fill("COBALT LANTERN");
  await expect(bar, `${place}: count before Close`).toContainText("3 of 30 rows");
  await mixedSort.scrollIntoViewIfNeeded();
  await mixedSort.click();
  await expect(mixedHeader).toHaveAttribute("aria-sort", "ascending");

  await frame.getByRole("button", { exact: true, name: "Close" }).click();
  await expect(control(frame, CONTROL.controlRow), `${place}: control row hidden`).toHaveCount(0);
  await expect(control(frame, CONTROL.searchBox), `${place}: search box hidden`).toHaveCount(0);
  await expect(control(frame, CONTROL.columnFilter), `${place}: filters hidden`).toHaveCount(0);
  await expect(mixedHeader, `${place}: sort cleared by Close`).not.toHaveAttribute("aria-sort");
  await expect
    .poll(() => visibleColumnValues(table, 9), { message: `${place}: Close restores doc order` })
    .toEqual(docCodes);
  await expect(bar, `${place}: closed bar shows 30 rows`).toContainText("30 rows");
  await expectPeerUntouched(peerTable, place, "Close");
}

// SLOW(>=2s): exercises Search and filter, list and text column filters, chips, Clear and Close
// across both a spec and a comment, with a second person reading each after each step.
test("search and filter values and counts @phone", async ({ browser, page }) => {
  test.setTimeout(120_000);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue, refs } = await seedTableSpecAndComment();
  const refKeys: readonly [string, string, string] = [refs[0].key, refs[1].key, refs[2].key];

  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const bobSpec = await framedPeerTable((await openSpecTables(bobPage, issue.key)).first());
    await expect(connectedDot(bobPage)).toHaveText("connected");
    const specTable = (await openSpecTables(page, issue.key)).first();
    await expect(connectedDot(page)).toHaveText("connected");
    await expectSearchAndFilter(page, specTable, refKeys, "spec", bobSpec);

    const bobComment = await framedPeerTable(
      await openCommentTable(bobPage, issue.key, comment.id)
    );
    const commentTable = await openCommentTable(page, issue.key, comment.id);
    await expectSearchAndFilter(page, commentTable, refKeys, "comment", bobComment);
  } finally {
    await bob.close();
  }
});

/** The seeded table's columns the rows below read: Tag (one short word), Reference and Code (25
 *  values, `delta-1` to `delta-25`, then `delta-1` to `delta-5`). */
const TAG = 2;
const REFERENCE = 7;
const CODE = 9;

/** The values of the Mixed column in the order a sort from A to Z gives them. */
const MIXED_ASCENDING = ["9", "10", "apple", "Banana", "item-998", "item-1075", ""] as const;

/** `rows`, body rows of the seeded table by their place in the document, in the order a sort of
 *  the Mixed column from A to Z draws them: ties keep the order of the document. */
function rowsByMixed(rows: readonly number[]): number[] {
  const rank = (row: number) =>
    MIXED_ASCENDING.indexOf(seededMixedOf(row) as (typeof MIXED_ASCENDING)[number]);
  return [...rows].sort((one, other) => rank(one) - rank(other));
}

/** Every body row of the seeded table, by its place in the document. */
const ALL_ROWS = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => row);

/** The body rows whose Team is Alpha, the value the rows below filter by. */
const ALPHA_ROWS = ALL_ROWS.filter((row) => seededTeamOf(row) === "Alpha");

/** A text before the table, so an edit outside it has somewhere to go. */
const BEFORE_TABLE = "Words before the table.";

/** A link before the table, the stop the Tab key starts from in a post and an earlier version. */
const BEFORE_LINK = "[Before table](https://example.com)";

/** What a pasted table lands after, in a spec of its own. */
const PASTE_HERE = "Pasted tables land here.";

/** The words of the frame, none of which a copy or a stored text may hold: its count, its Columns
 *  menu, Search and filter, a sort control's name, the sort's chip and a sort mark. */
const FRAME_WORDS: readonly RegExp[] = [
  /\b\d+ (?:of \d+ )?rows?\b/u,
  /\bColumns\b/u,
  /Search and filter/u,
  /Sort by/u,
  /Sorted by/u,
  /[▲▼↕]/u,
];

function expectNoFrameWords(text: string, what: string): void {
  for (const word of FRAME_WORDS) {
    expect(text, `${what} holds a word of the frame (${word})`).not.toMatch(word);
  }
}

/** The Code values a text holds, in the order it holds them. */
function codesOf(text: string): string[] {
  return [...text.matchAll(/delta-\d+/gu)].map(([code]) => code);
}

/** Body cell `column` of body row `row`, as the document holds it: the content body's row, shown
 *  or hidden. */
function bodyCell(table: Locator, row: number, column: number): Locator {
  return table
    .locator("tbody[data-markdown-table-content] > tr")
    .nth(row + 1)
    .locator(":scope > td")
    .nth(column);
}

/** The text slot of header `column`. */
function headerText(table: Locator, column: number): Locator {
  return table.locator("th").nth(column).locator("[data-markdown-table-header-text]");
}

/**
 * Each row of `table`, one string per row: the header row and every body row the document holds
 * (`"document"`, the content body, in the order of the document, shown or not), or the body rows
 * that show (`"shown"`, the copied rows while an editor's frame is active), in their order. A cell
 * reads as its words, a header's from its text slot, with each reference it cites read once as
 * its address: the editor draws a reference as its address's own text, as a link that shows its
 * name, or as both, by where the selection stands and whether the name has come. A
 * collaborator's caret and its name are not the cell's.
 */
function rowTexts(table: Locator, which: "document" | "shown"): Promise<string[]> {
  return table.evaluate((element, which) => {
    const content = [
      ...element.querySelectorAll<HTMLTableRowElement>("tbody[data-markdown-table-content] > tr"),
    ];
    const projected = element.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
    const rows =
      which === "document"
        ? content
        : projected !== null && !projected.hidden
          ? [...projected.querySelectorAll<HTMLTableRowElement>(":scope > tr")]
          : content
              .slice(1)
              .filter((row) => !row.hidden && getComputedStyle(row).display !== "none");
    return rows.map((row) =>
      [...row.cells]
        .map((cell) => {
          const slot = cell.querySelector("[data-markdown-table-header-text]") ?? cell;
          const clone = slot.cloneNode(true) as HTMLElement;
          const links = [...clone.querySelectorAll("a[data-dispatch-href], a[data-dispatch-ref]")];
          const addresses = links.map(
            (link) =>
              link.getAttribute("data-dispatch-href") ??
              link.getAttribute("data-dispatch-ref") ??
              ""
          );
          for (const link of links) link.remove();
          for (const chrome of clone.querySelectorAll('[contenteditable="false"]')) chrome.remove();
          const words = clone.textContent ?? "";
          for (const [address] of words.matchAll(/dispatch:\/\/\S+/gu)) addresses.push(address);
          return [words.replace(/dispatch:\/\/\S+/gu, " "), ...new Set(addresses)]
            .join(" ")
            .replace(/\s+/gu, " ")
            .trim();
        })
        .join(" | ")
    );
  }, which);
}

/** The cell the page's selection stands in: whether it is a header cell, its row among the body
 *  rows the document holds (the header row is -1) and its column; null outside `table`. */
function caretCell(
  table: Locator
): Promise<{ readonly column: number; readonly header: boolean; readonly row: number } | null> {
  return table.evaluate((element) => {
    const node = document.getSelection()?.anchorNode ?? null;
    const cell = (node instanceof Element ? node : node?.parentElement)?.closest("td, th");
    const row = cell?.closest("tr");
    if (
      !(cell instanceof HTMLTableCellElement) ||
      !(row instanceof HTMLTableRowElement) ||
      !element.contains(row) ||
      row.parentElement?.matches("tbody[data-markdown-table-content]") !== true
    ) {
      return null;
    }
    return {
      column: cell.cellIndex,
      header: cell.localName === "th",
      row: row.sectionRowIndex - 1,
    };
  });
}

/** The first table of a stored Markdown text whose header names Recommendation: its header cells
 *  and its body rows, each a list of its cells' text. */
function storedTable(markdown: string): { header: string[]; rows: string[][] } {
  const lines = markdown.split("\n");
  const cells = (line: string) =>
    line
      .trim()
      .replace(/^\|/u, "")
      .replace(/\|$/u, "")
      .split("|")
      .map((cell) => cell.trim());
  const start = lines.findIndex(
    (line) => line.trimStart().startsWith("|") && line.includes("Recommendation")
  );
  const rows: string[][] = [];
  for (const line of start < 0 ? [] : lines.slice(start + 2)) {
    if (!line.trimStart().startsWith("|")) break;
    rows.push(cells(line));
  }
  return { header: start < 0 ? [] : cells(lines[start] ?? ""), rows };
}

/** The stored text of an artifact's first seeded table. */
async function storedTableOf(artifactId: string): Promise<{ header: string[]; rows: string[][] }> {
  return storedTable((await getArtifactText(artifactId)).markdown);
}

/** What the system clipboard holds: its `text/plain`, its `text/html`, the words of that HTML and
 *  the header cells of its first table. */
function readClipboard(
  page: Page
): Promise<{ header: string[]; html: string; htmlText: string; text: string }> {
  return page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (item === undefined) throw new Error("The clipboard holds nothing.");
    const html = item.types.includes("text/html")
      ? await (await item.getType("text/html")).text()
      : "";
    const parsed = new DOMParser().parseFromString(html, "text/html");
    const header = [...(parsed.querySelector("tr")?.cells ?? [])].map((cell) =>
      (cell.textContent ?? "").trim()
    );
    return {
      header,
      html,
      htmlText: parsed.body.textContent ?? "",
      text: await (await item.getType("text/plain")).text(),
    };
  });
}

/**
 * Selects `table` as a drag does, from its first header's first word to the last word of its last
 * row that shows, copies it with the platform's shortcut and reads the system clipboard. In an
 * editor the editor holds the focus, as after a drag in it, and reads the selection at once; over
 * a post the focus is let go, as a drag takes it off a field the page focused.
 */
async function copyTable(page: Page, table: Locator, place: "editor" | "post") {
  if (place === "editor") await documentEditor(page).focus();
  await table.evaluate((element, letGo) => {
    if (letGo && document.activeElement instanceof HTMLElement) document.activeElement.blur();
    const words = (root: Element | null | undefined): Text[] => {
      if (root === null || root === undefined) return [];
      const found: Text[] = [];
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (node instanceof Text && node.data.trim() !== "") found.push(node);
      }
      return found;
    };
    const projected = element.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
    const rows =
      projected !== null && !projected.hidden
        ? [...projected.querySelectorAll<HTMLTableRowElement>(":scope > tr")]
        : [
            ...element.querySelectorAll<HTMLTableRowElement>(
              "tbody[data-markdown-table-content] > tr"
            ),
          ].filter((row) => !row.hidden && getComputedStyle(row).display !== "none");
    const first = words(element.querySelector("th [data-markdown-table-header-text]"))[0];
    const last = words(rows.at(-1)).at(-1);
    const selection = document.getSelection();
    if (first === undefined || last === undefined || selection === null) {
      throw new Error("The table holds no words to select.");
    }
    selection.setBaseAndExtent(first, 0, last, last.data.length);
    document.dispatchEvent(new Event("selectionchange"));
  }, place === "post");
  await page.keyboard.press("ControlOrMeta+C");
  return readClipboard(page);
}

/** Opens Team's filter in `frame` and keeps the rows whose Team is `value`. */
async function filterTeam(page: Page, frame: Locator, value: string, count: number) {
  const teamFilter = frame.getByRole("button", { name: /^Filter Team\b/ });
  await teamFilter.scrollIntoViewIfNeeded();
  await teamFilter.click();
  const listbox = page.getByRole("listbox", { name: "Team options" });
  await listbox.getByRole("option", { name: `${value}, ${count} rows` }).click();
  await page.keyboard.press("Escape");
  await expect(listbox, "the Team filter stays open").toHaveCount(0);
}

// SLOW(>=2s): two readers of one spec over its Yjs room, a filled history, eleven refused inputs,
// a 10 s watch of the stored text and versions, a peer's edit under a filter, and three edits that
// are stored.
test("takes no edits but accepts peer changes", async ({ browser, context, page }, testInfo) => {
  test.setTimeout(150_000);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const artifactId = issue.primary_artifact_id;
  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const bobTable = (await openSpecTables(bobPage, issue.key)).first();
    await expect(connectedDot(bobPage)).toHaveText("connected");
    const table = (await openSpecTables(page, issue.key)).first();
    await expect(connectedDot(page)).toHaveText("connected");
    const frame = frameOf(table);
    const bar = frame.locator("[data-markdown-table-bar]");

    // A filled history: two groups typed into row 3's Tag cell and the second taken back, so the
    // undo key and the redo key each have a change of the table to make.
    await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
    await page.keyboard.type(" first");
    // ProseMirror's history starts a new undo group only after 500 ms without an edit
    // (`newGroupDelay`), so the second word is an undo step of its own.
    await page.waitForTimeout(700);
    await page.keyboard.type(" second");
    await page.keyboard.press("ControlOrMeta+z");
    await expect(bodyCell(table, 3, TAG), "Mod-z took back the second word").toHaveText(
      "yes first"
    );
    // The stored text and its last version hold the history's text before the table is sorted.
    await expect
      .poll(
        async () => {
          const versions = (await getArtifact(artifactId)).versions ?? [];
          const latest = versions.at(-1);
          return latest === undefined
            ? undefined
            : storedTable((await getArtifactVersion(artifactId, latest.number)).markdown).rows[3]?.[
                TAG
              ];
        },
        { message: "the history's text was never settled into a version" }
      )
      .toBe("yes first");
    await expect
      .poll(async () => (await storedTableOf(artifactId)).rows[3]?.[TAG])
      .toBe("yes first");
    const before = await snapshotDocument(
      artifactId,
      issue.key,
      testInfo.project.name === "chromium"
    );

    // The caret in a body cell, then a sort: the press takes the focus to the sort control, and
    // the editor takes it back with its caret where it was.
    await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
    await frame.getByRole("button", { name: "Sort by Mixed" }).click();
    const sortChip = frame.getByRole("button", { name: /^Sorted by Mixed, A to Z/ });
    await expect(sortChip, "the sort draws no chip that clears it").toBeVisible();
    await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
    const documentRows = await rowTexts(table, "document");
    const shownRows = await rowTexts(table, "shown");
    expect(documentRows, "the document's rows, header row first").toHaveLength(
      SEEDED_ROW_COUNT + 1
    );
    expect(shownRows, "the sorted rows").toHaveLength(SEEDED_ROW_COUNT);
    expect(await visibleColumnValues(table, CODE), "the rows sorted by Mixed").toEqual(
      rowsByMixed(ALL_ROWS).map(seededCodeOf)
    );
    /** The editor's blocks, each a table or its words: an input refused in the table must not
     *  land beside it either. */
    const blocks = () =>
      documentEditor(page).evaluate((root) =>
        [...root.children].map((child) =>
          child.matches("[data-markdown-table-frame]") ? "a table" : (child.textContent ?? "")
        )
      );
    const blocksBefore = await blocks();
    expect(blocksBefore, "the words before the table, then the two tables").toEqual([
      BEFORE_TABLE,
      "a table",
      "a table",
    ]);
    const caretInCell = async (step: string) => {
      await expect
        .poll(() => caretCell(table), { message: `${step}: the caret is not in its body cell` })
        .toEqual({ column: TAG, header: false, row: 3 });
    };
    /** The caret put in the body cell again, as `placeCaret` puts it: Chromium moves a caret out
     *  of the hidden row to a cell that shows once a key reaches it, so each key starts there. */
    const caretBack = async (step: string) => {
      await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
      await caretInCell(step);
    };
    const unchanged = async (step: string, clears: Locator = sortChip) => {
      await nextFrames(page);
      expect(await rowTexts(table, "document"), `${step}: the document's rows`).toEqual(
        documentRows
      );
      expect(await rowTexts(table, "shown"), `${step}: the rows that show`).toEqual(shownRows);
      expect(await blocks(), `${step}: the document's blocks`).toEqual(blocksBefore);
      await expect(clears, `${step}: the control that clears the sort`).toBeVisible();
    };

    // The editor takes the focus back, with its caret where it was before the sort.
    await documentEditor(page).focus();
    await caretInCell("letters");
    await page.keyboard.type("letters");
    await unchanged("typed letters");
    for (const key of [
      "Backspace",
      "Delete",
      "Enter",
      "ControlOrMeta+z",
      "ControlOrMeta+Shift+z",
    ]) {
      await caretBack(key);
      await page.keyboard.press(key);
      await unchanged(key);
    }

    await page.evaluate(() => navigator.clipboard.writeText("pasted words"));
    await caretBack("paste");
    await page.keyboard.press("ControlOrMeta+V");
    await unchanged("a paste");

    // The table selected, from the words before it into the next table's header, and Delete.
    await documentEditor(page).focus();
    await page.evaluate(
      ({ before, next }) => {
        const words = (root: Element | null): Text | undefined => {
          if (root === null) return undefined;
          const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (node instanceof Text && node.data.trim() !== "") return node;
          }
          return undefined;
        };
        const editor = document.querySelector('[aria-label="Document editor"]');
        const start = [...(editor?.querySelectorAll("p") ?? [])].find(
          (paragraph) => paragraph.textContent === before
        );
        const tables = editor?.querySelectorAll("table") ?? [];
        const from = words(start ?? null);
        const to = words(tables[1]?.querySelector("th [data-markdown-table-header-text]") ?? null);
        const selection = document.getSelection();
        if (from === undefined || to === undefined || selection === null) {
          throw new Error(`no text "${before}" before the table, or no ${next} header after it`);
        }
        selection.setBaseAndExtent(from, 0, to, 1);
        document.dispatchEvent(new Event("selectionchange"));
      },
      { before: BEFORE_TABLE, next: "short table's" }
    );
    await page.keyboard.press("Delete");
    await unchanged("the table selected and Delete");

    const copiedCell = table
      .locator("tbody[data-markdown-table-projected] > tr")
      .first()
      .locator(":scope > td")
      .nth(TAG);
    await copiedCell.click();
    await page.keyboard.type("copied");
    await page.keyboard.press("Backspace");
    await unchanged("typed into a copied cell");

    await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
    const searchBox = frame.getByRole("searchbox", { name: "Search this table" });
    const clear = frame.getByRole("button", { exact: true, name: "Clear" });
    await expect(searchBox, "Search and filter puts the focus in its search box").toBeFocused();
    // Every row's Recommendation reads "Ready", so the search keeps every row, and the count alone
    // cannot tell the search box got the keys: its value does.
    await page.keyboard.type("ready");
    await expect(searchBox, "the search box took the typed word").toHaveValue("ready");
    await expect(bar).toContainText("30 of 30 rows");
    await unchanged("typed into the search box", clear);
    for (const _letter of "ready") await page.keyboard.press("Backspace");
    await expect(searchBox, "Backspace in the search box").toHaveValue("");
    await unchanged("Backspace in the search box", clear);

    // The stored text and the versions are read 10 s after the last refused input, so a
    // change sent late, or a version the server settles late, has had the time to land.
    await page.waitForTimeout(10_000);
    const after = await snapshotDocument(
      artifactId,
      issue.key,
      testInfo.project.name === "chromium"
    );
    expect(after.markdown, "stored Markdown unchanged by the refused inputs").toBe(before.markdown);
    expect(after.versions, "versions unchanged by the refused inputs").toEqual(before.versions);
    if (before.cliStdout !== undefined) {
      expect(after.cliStdout, "dispatch doc-read unchanged by the refused inputs").toBe(
        before.cliStdout
      );
    }

    // An edit outside the frozen table is stored.
    await placeCaret(page, "after", BEFORE_TABLE);
    await page.keyboard.type(" Outside words.");
    await expect
      .poll(async () => (await getArtifactText(artifactId)).markdown, {
        message: "an edit outside the frozen table was not stored",
      })
      .toContain(`${BEFORE_TABLE} Outside words.`);
    expect(await rowTexts(table, "document"), "the edit outside left the table").toEqual(
      documentRows
    );
    await expect(clear, "the table is still frozen").toBeVisible();

    // A filter on, and the second person changes a cell of a row it keeps: the first person sees
    // the new text within 5 s, in the filtered and sorted rows.
    await filterTeam(page, frame, "Alpha", ALPHA_ROWS.length);
    await expect(bar).toContainText(`${ALPHA_ROWS.length} of 30 rows`);
    const alphaCodes = rowsByMixed(ALPHA_ROWS).map(seededCodeOf);
    expect(await visibleColumnValues(table, CODE), "the Alpha rows sorted by Mixed").toEqual(
      alphaCodes
    );
    const firstRowAt = alphaCodes.indexOf(seededCodeOf(0));
    expect(firstRowAt, "the filter keeps the document's first row").toBeGreaterThanOrEqual(0);
    await placeCaret(bobPage, "after", "yes", bodyCell(bobTable, 0, TAG));
    await bobPage.keyboard.type(" peer");
    await expect
      .poll(async () => (await visibleColumnValues(table, TAG))[firstRowAt], {
        message: "the peer's edit did not show in the filtered, sorted rows within 5 s",
        timeout: 5_000,
      })
      .toBe("yes peer");
    expect(await visibleColumnValues(table, CODE), "the rows keep their filter and sort").toEqual(
      alphaCodes
    );

    // Clear, then typing into the same cell stores the text in that row of the document.
    await clear.click();
    await expect(bar).toContainText("30 of 30 rows");
    await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
    await placeCaret(page, "after", "yes peer", bodyCell(table, 0, TAG));
    await page.keyboard.type(" cleared");
    await expect
      .poll(async () => (await storedTableOf(artifactId)).rows[0]?.[TAG], {
        message: "typing after Clear was not stored in the document's first row",
      })
      .toBe("yes peer cleared");

    // On its own, the same after Close.
    await frame.getByRole("button", { name: "Sort by Mixed" }).click();
    await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
    await frame.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(control(frame, CONTROL.controlRow), "Close shuts the row").toHaveCount(0);
    await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
    await placeCaret(page, "after", "yes", bodyCell(table, 1, TAG));
    await page.keyboard.type(" closed");
    await expect
      .poll(async () => (await storedTableOf(artifactId)).rows[1]?.[TAG], {
        message: "typing after Close was not stored in the document's second row",
      })
      .toBe("yes closed");
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): a sorted spec table, three refused Deletes of a selection that spans it, keys typed
// into a copied cell after each, and the stored text read back.
test("takes no edits: keys typed into a copied cell after a refused Delete land nowhere", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const artifactId = issue.primary_artifact_id;
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const frame = frameOf(table);
  const stored = (await getArtifactText(artifactId)).markdown;
  await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  for (const round of [0, 1, 2]) {
    // The table selected, from the words before it into the next table's header, and Delete,
    // which the frozen table refuses.
    await documentEditor(page).focus();
    await page.evaluate((before) => {
      const words = (root: Element | null | undefined): Text | undefined => {
        if (root === null || root === undefined) return undefined;
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if (node instanceof Text && node.data.trim() !== "") return node;
        }
        return undefined;
      };
      const editor = document.querySelector('[aria-label="Document editor"]');
      const start = [...(editor?.querySelectorAll("p") ?? [])].find(
        (paragraph) => paragraph.textContent === before
      );
      const tables = editor?.querySelectorAll("table") ?? [];
      const from = words(start);
      const to = words(tables[1]?.querySelector("th [data-markdown-table-header-text]"));
      const selection = document.getSelection();
      if (from === undefined || to === undefined || selection === null) {
        throw new Error("no words before the table, or no header of the next table");
      }
      selection.setBaseAndExtent(from, 0, to, 1);
      document.dispatchEvent(new Event("selectionchange"));
    }, BEFORE_TABLE);
    await page.keyboard.press("Delete");
    // Then a press on a copied cell, and keys typed there.
    await table
      .locator("tbody[data-markdown-table-projected] > tr")
      .nth(round)
      .locator(":scope > td")
      .nth(TAG)
      .click();
    await page.keyboard.type("copied");
    await page.keyboard.press("Backspace");
    await nextFrames(page);
    await expect(
      documentEditor(page).locator(":scope > p").first(),
      `round ${round}: the keys typed into a copied cell changed the words before the table`
    ).toHaveText(BEFORE_TABLE);
  }
  // A key the editor took reaches the stored text within a second, so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(artifactId)).markdown, "the stored text").toBe(stored);
});

// SLOW(>=2s): a sorted spec table, a refused Delete of a selection that spans it, a press on the
// empty end of the frame's bar, keys typed, and the stored text read back.
test("takes no edits: keys typed after a press on the bar's empty end, after a refused Delete, land nowhere", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const artifactId = issue.primary_artifact_id;
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const frame = frameOf(table);
  const bar = frame.locator("[data-markdown-table-bar]");
  const stored = (await getArtifactText(artifactId)).markdown;
  await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  // The table selected, from the words before it into the next table's header, and Delete, which
  // the frozen table refuses.
  await documentEditor(page).focus();
  await page.evaluate((before) => {
    const words = (root: Element | null | undefined): Text | undefined => {
      if (root === null || root === undefined) return undefined;
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (node instanceof Text && node.data.trim() !== "") return node;
      }
      return undefined;
    };
    const editor = document.querySelector('[aria-label="Document editor"]');
    const start = [...(editor?.querySelectorAll("p") ?? [])].find(
      (paragraph) => paragraph.textContent === before
    );
    const tables = editor?.querySelectorAll("table") ?? [];
    const from = words(start);
    const to = words(tables[1]?.querySelector("th [data-markdown-table-header-text]"));
    const selection = document.getSelection();
    if (from === undefined || to === undefined || selection === null) {
      throw new Error("no words before the table, or no header of the next table");
    }
    selection.setBaseAndExtent(from, 0, to, 1);
    document.dispatchEvent(new Event("selectionchange"));
  }, BEFORE_TABLE);
  await page.keyboard.press("Delete");
  // Then a press on the bar past its last control, where a reader clicks to put the focus back in
  // the table, and keys typed there.
  const size = await bar.evaluate((element) => ({
    height: element.clientHeight,
    width: element.clientWidth,
  }));
  await bar.click({ position: { x: size.width - 4, y: size.height / 2 } });
  await page.keyboard.type("bar");
  await nextFrames(page);
  await expect(
    documentEditor(page).locator(":scope > p").first(),
    "the keys typed after a press on the bar changed the words before the table"
  ).toHaveText(BEFORE_TABLE);
  // A key the editor took reaches the stored text within a second, so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(artifactId)).markdown, "the stored text").toBe(stored);
});

// SLOW(>=2s): a sorted spec table with the editor's caret in the words before it, a press on a
// copied row, Enter, Backspace and a letter, and the stored text read back.
test("takes no edits: Enter and Backspace after a click on a copied row change nothing", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const artifactId = issue.primary_artifact_id;
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const frame = frameOf(table);
  const stored = (await getArtifactText(artifactId)).markdown;
  // The editor's caret inside the words before the table, where Enter would split them and
  // Backspace would take a letter, then a sort.
  await placeCaret(page, "after", "Words");
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  /** The editor's blocks, each a table or its words. */
  const blocks = () =>
    documentEditor(page).evaluate((root) =>
      [...root.children].map((child) =>
        child.matches("[data-markdown-table-frame]") ? "a table" : (child.textContent ?? "")
      )
    );
  const blocksBefore = await blocks();
  expect(blocksBefore, "the words before the table, then the two tables").toEqual([
    BEFORE_TABLE,
    "a table",
    "a table",
  ]);
  // A press on a copied row puts the page's caret there; the editor keeps its own in the words.
  await table
    .locator("tbody[data-markdown-table-projected] > tr")
    .first()
    .locator(":scope > td")
    .nth(TAG)
    .click();
  expect(
    await page.evaluate(() => {
      const anchor = document.getSelection()?.anchorNode ?? null;
      const element = anchor instanceof Element ? anchor : (anchor?.parentElement ?? null);
      return element?.closest("tbody[data-markdown-table-projected]") != null;
    }),
    "the press put the page's caret in the copied row"
  ).toBe(true);
  for (const key of ["Enter", "Backspace", "x"]) {
    await page.keyboard.press(key);
    await nextFrames(page);
    expect(await blocks(), `${key} after a click on a copied row`).toEqual(blocksBefore);
  }
  await expect(
    documentEditor(page).locator(":scope > p").first(),
    "the keys pressed after a click on a copied row changed the words before the table"
  ).toHaveText(BEFORE_TABLE);
  // A key the editor took reaches the stored text within a second, so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(artifactId)).markdown, "the stored text").toBe(stored);
});

/** The items of the table menu in a body cell of a middle row, in their order. */
const TABLE_MENU_ITEMS = [
  "Add row above",
  "Add row below",
  "Add column left",
  "Add column right",
  "Delete row",
  "Delete column",
] as const;

/** What each item of the table menu says while its table is sorted or filtered. */
const FROZEN_MENU_REASON = "This table is sorted or filtered. Clear gives the edits back.";

// SLOW(>=2s): a sorted spec table's menu read, an Enter and a click on its disabled items, the
// sort cleared and the menu read again, and the stored text read back.
test("takes no edits: the table menu's add and delete items are disabled while sorted, and enabled after Clear", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const artifactId = issue.primary_artifact_id;
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const frame = frameOf(table);
  const stored = (await getArtifactText(artifactId)).markdown;
  const menu = page.getByRole("menu", { exact: true, name: "Edit table" });
  const item = (name: string) => menu.getByRole("menuitem", { exact: true, name });
  const mod = await modKey(page);
  /** Opens the table menu by its keys from the caret in row 3's Tag cell, as `step`. */
  const openMenu = async (step: string) => {
    await expect
      .poll(() => caretCell(table), { message: `${step}: the caret is not in its body cell` })
      .toEqual({ column: TAG, header: false, row: 3 });
    await page.keyboard.press(`${mod}+/`);
    await expect(menu.getByRole("menuitem"), `${step}: the menu's items`).toHaveText([
      ...TABLE_MENU_ITEMS,
    ]);
  };

  await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  // The press took the focus to the sort control; the editor takes it back, its caret in the cell.
  await documentEditor(page).focus();
  await openMenu("sorted");
  for (const name of TABLE_MENU_ITEMS) {
    await expect(item(name), `sorted: ${name} is disabled`).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await expect(item(name), `sorted: ${name} says why`).toHaveAccessibleDescription(
      FROZEN_MENU_REASON
    );
  }
  await page.keyboard.press("Enter");
  await nextFrames(page);
  await expect(menu, "Enter on the active item leaves the menu open").toBeVisible();
  // aria-disabled holds Playwright's normal click; send the press to test the menu's own refusal.
  await item("Add row below").click({ force: true });
  await nextFrames(page);
  await expect(menu, "a click on a disabled item leaves the menu open").toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu, "Escape closes the menu").toHaveCount(0);

  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
  await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
  await openMenu("cleared");
  for (const name of TABLE_MENU_ITEMS) {
    await expect(item(name), `cleared: ${name} is enabled`).not.toHaveAttribute("aria-disabled");
    await expect(item(name), `cleared: ${name} gives no reason`).not.toHaveAttribute(
      "aria-describedby"
    );
  }
  // A pick the editor took reaches the stored text within a second, so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(artifactId)).markdown, "the stored text").toBe(stored);
});

/** Each item of the open table menu as a sighted person meets it: its look (colour, opacity,
 *  cursor) and whether its refusal's reason shows, on its `title` or on a line of the menu that
 *  shows. */
async function menuItemsSeen(menu: Locator, reason: string) {
  return menu.getByRole("menuitem").evaluateAll(
    (items, why) =>
      items.map((item) => {
        const style = getComputedStyle(item);
        const shown = [...(item.parentElement?.children ?? [])].some(
          (line) => line.textContent?.trim() === why && line.checkVisibility()
        );
        return {
          label: item.textContent?.trim() ?? "",
          look: `${style.color} ${style.opacity} ${style.cursor}`,
          reasonShown: shown || item.getAttribute("title") === why,
        };
      }),
    reason
  );
}

/** Whether the open menu and its control stand at the frame of `table`: the top of each lies
 *  between the frame's top and its bottom, as the menu of a table that takes edits does. */
function menuAtFrame(table: Locator) {
  return frameOf(table).evaluate((frame) => {
    const { top, bottom } = frame.getBoundingClientRect();
    const inside = (element: Element | null) => {
      const at = element?.getBoundingClientRect().top;
      return at !== undefined && at >= top && at <= bottom;
    };
    const { ownerDocument: doc } = frame;
    return {
      control: inside(doc.querySelector('button[aria-label="Edit table"]')),
      menu: inside(doc.querySelector('[role="menu"][aria-label="Edit table"]')),
    };
  });
}

// SLOW(>=2s): a spec table's menu opened by its keys at rest and while sorted, its items' look,
// their reason and the menu's place read each time.
test("takes no edits: a sorted table's menu opens at its table and draws its add and delete items refused, with the reason a sighted person sees", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const frame = frameOf(table);
  const menu = page.getByRole("menu", { exact: true, name: "Edit table" });
  const mod = await modKey(page);
  const openMenu = async () => {
    await placeCaret(page, "after", "yes", bodyCell(table, 3, TAG));
    await page.keyboard.press(`${mod}+/`);
    await expect(menu.getByRole("menuitem")).toHaveText([...TABLE_MENU_ITEMS]);
  };

  // At rest: the menu stands at its table, each item in the look of an item that takes a pick.
  await openMenu();
  await expect.poll(() => menuAtFrame(table)).toEqual({ control: true, menu: true });
  // The last item is never the active one, whose highlight is the keyboard's.
  const takes = (await menuItemsSeen(menu, FROZEN_MENU_REASON)).at(-1)?.look;
  await page.keyboard.press("Escape");

  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  await documentEditor(page).focus();
  await openMenu();
  await expect.soft
    .poll(() => menuAtFrame(table), {
      message: "sorted: the menu and its control stand at the table, not at the window's top",
    })
    .toEqual({ control: true, menu: true });
  const refused = await menuItemsSeen(menu, FROZEN_MENU_REASON);
  expect
    .soft(
      refused.filter((item) => !item.reasonShown).map((item) => item.label),
      "sorted: the items whose reason a sighted person cannot see"
    )
    .toEqual([]);
  expect
    .soft(refused.at(-1)?.look, "sorted: a refused item looks like an item that takes a pick")
    .not.toBe(takes);
});

/** How far the page itself scrolls sideways past the window: the scrolling element's scroll width
 *  less the window's width, 0 or less where the page does not scroll sideways. */
function pageOverflow(page: Page): Promise<number> {
  return page.evaluate(() => (document.scrollingElement?.scrollWidth ?? 0) - window.innerWidth);
}

/**
 * The table menu's control beside the row of `cell`, the caret's row, as a person meets it:
 * whether the control shows wholly inside the window, and level with the row; the words of the
 * row it covers; whether the row's first word the table's box shows stands at the control's
 * height, the place where the control can cover it; and where a press at that word's start and at
 * its middle lands, if not in the word's own cell. A word shows where one of its line boxes meets
 * the box's rect, cut to it.
 */
function controlBesideRow(cell: Locator) {
  return cell.evaluate((cell) => {
    const control = document.querySelector<HTMLElement>('button[aria-label="Edit table"]');
    const row = cell.closest("tr");
    const box = cell.closest(".dispatch-table-scroll");
    if (!control || !row || !box) {
      return {
        beside: false,
        covered: ["missing the control, the caret's row or its box"],
        level: false,
        onScreen: false,
        pressed: [],
      };
    }
    const button = control.getBoundingClientRect();
    const shown = box.getBoundingClientRect();
    const covered: string[] = [];
    let first: { cell: Element; left: number; right: number; y: number; word: string } | undefined;
    let level = false;
    for (const each of row.cells) {
      const walker = document.createTreeWalker(each, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        for (const word of (node.textContent ?? "").matchAll(/\S+/gu)) {
          const range = document.createRange();
          range.setStart(node, word.index);
          range.setEnd(node, word.index + word[0].length);
          let under = false;
          for (const line of range.getClientRects()) {
            const left = Math.max(line.left, shown.left);
            const right = Math.min(line.right, shown.right);
            const top = Math.max(line.top, shown.top);
            const bottom = Math.min(line.bottom, shown.bottom);
            if (left >= right || top >= bottom) continue;
            const atControl = button.top < bottom && button.bottom > top;
            if (first === undefined || left < first.left) {
              first = { cell: each, left, right, word: word[0], y: (top + bottom) / 2 };
              level = atControl;
            }
            under ||= atControl && button.left < right && button.right > left;
          }
          if (under) covered.push(word[0]);
        }
      }
    }
    const pressed: string[] = [];
    if (first === undefined) pressed.push("the box shows no word of the row");
    else {
      for (const x of [first.left + 1, (first.left + first.right) / 2]) {
        const hit = document.elementFromPoint(x, first.y);
        if (hit?.closest("td, th") === first.cell) continue;
        const what =
          hit === null
            ? "nothing"
            : control.contains(hit)
              ? "the Edit table control"
              : hit.localName;
        pressed.push(`${first.word} at x ${Math.round(x)}: ${what}`);
      }
    }
    const middle = (button.top + button.bottom) / 2;
    const { top, bottom } = row.getBoundingClientRect();
    return {
      beside: middle >= top && middle <= bottom,
      covered,
      level,
      onScreen:
        !control.hidden &&
        button.left >= 0 &&
        button.top >= 0 &&
        button.right <= window.innerWidth &&
        button.bottom <= window.innerHeight,
      pressed,
    };
  });
}

// SLOW(>=2s): a wide spec table's control read at rest in its header, then its box scrolled to its
// last column, the caret put in a cell there, and the control and the menu its keys open read.
test("a wide table scrolled sideways keeps its table menu and the menu's control on the screen @phone", async ({
  page,
}) => {
  test.setTimeout(90_000);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const sum = bodyCell(table, 3, SEEDED_HEADERS.indexOf("Sum"));
  /** The words of `cell`'s row that the menu's control covers: each word's line boxes, cut to the
   *  part the table's scroll box shows, against the control's box (`controlBesideRow`). */
  const wordsUnderControl = async (cell: Locator) => (await controlBesideRow(cell)).covered;
  // At rest, before any sideways scroll, the caret goes into the header row: a short row, whose
  // words stand at the control's height, where the body's tall rows leave the control's line empty.
  await placeCaret(page, "before", SEEDED_HEADERS[0], headerText(table, 0));
  await expect
    .poll(
      () =>
        frameOf(table)
          .locator(".dispatch-table-scroll")
          .evaluate((box) => box.scrollLeft),
      { message: "at rest: the table's box is not scrolled sideways" }
    )
    .toBe(0);
  await expect.soft
    .poll(() => wordsUnderControl(table.locator("th").first()), {
      message: "at rest: the menu's control overlaps no cell text of the caret's row",
    })
    .toEqual([]);
  await expect.soft
    .poll(() => pageOverflow(page), {
      message: "at rest: how far the page itself scrolls sideways past the window",
    })
    .toBeLessThanOrEqual(0);
  // The box scrolls sideways to the cell, as a person's scroll to it does, and the caret goes in.
  await sum.scrollIntoViewIfNeeded();
  await placeCaret(page, "after", "total", sum);
  await expect
    .poll(
      () =>
        frameOf(table)
          .locator(".dispatch-table-scroll")
          .evaluate((box) => box.scrollLeft),
      {
        message: "the table's box scrolled sideways to the Sum cell",
      }
    )
    .toBeGreaterThan(0);
  const onScreen = (selector: string) =>
    page.evaluate((query) => {
      const element = document.querySelector(query);
      if (element === null) return "absent";
      const { left, right } = element.getBoundingClientRect();
      return left >= 0 && right <= window.innerWidth ? "on the screen" : `at ${left} to ${right}`;
    }, selector);
  await expect.soft
    .poll(() => onScreen('button[aria-label="Edit table"]'), {
      message: "the menu's control, which a pointer presses",
    })
    .toBe("on the screen");
  await expect.soft
    .poll(() => wordsUnderControl(sum), {
      message: "the menu's control overlaps no cell text of the caret's row",
    })
    .toEqual([]);
  await expect.soft
    .poll(() => pageOverflow(page), {
      message: "scrolled sideways: how far the page itself scrolls sideways past the window",
    })
    .toBeLessThanOrEqual(0);
  await page.keyboard.press("ControlOrMeta+/");
  await expect(page.getByRole("menu", { exact: true, name: "Edit table" })).toHaveCount(1);
  await expect.soft
    .poll(() => onScreen('[role="menu"][aria-label="Edit table"]'), {
      message: "the menu its keys open",
    })
    .toBe("on the screen");
});

/** What `controlBesideRow` reads where the control stands clear of its row's words. */
const CONTROL_CLEAR = { beside: true, covered: [], level: true, onScreen: true, pressed: [] };

/** Scrolls the window until `cell` stands in its middle, and `cell`'s box sideways: back to its
 *  start (`"rest"`), or on until the cell's first word starts at the box's left edge (`"edge"`),
 *  where a control over that edge covers it. Answers how far the box is scrolled. */
function bringToView(cell: Locator, sideways: "edge" | "rest"): Promise<number> {
  return cell.evaluate((cell, sideways) => {
    cell.scrollIntoView({ block: "center", inline: "nearest" });
    const box = cell.closest(".dispatch-table-scroll");
    if (box === null) throw new Error("the cell stands in no table's box");
    if (sideways === "rest") {
      box.scrollLeft = 0;
    } else {
      const words = document.createRange();
      words.selectNodeContents(cell.querySelector("[data-markdown-table-header-text]") ?? cell);
      box.scrollLeft += words.getBoundingClientRect().left - box.getBoundingClientRect().left;
    }
    return box.scrollLeft;
  }, sideways);
}

/** Where the spec's tables stand, read once the page's fonts have loaded: each frame's edges and
 *  margins with its box's left edge and width, and each table's column widths. */
function tablesPlace(page: Page) {
  return documentEditor(page).evaluate(async (editor) => {
    await document.fonts.ready;
    const frames = [...editor.querySelectorAll<HTMLElement>("[data-markdown-table-frame]")];
    return {
      columns: frames.map((frame) =>
        [...frame.querySelectorAll("th")].map((cell) => cell.getBoundingClientRect().width)
      ),
      frames: frames.map((frame) => {
        const box = frame.querySelector("[data-markdown-table-scroll]")?.getBoundingClientRect();
        const { left, right } = frame.getBoundingClientRect();
        const { marginLeft, marginRight } = getComputedStyle(frame);
        return {
          boxLeft: box?.left,
          boxWidth: box?.width,
          left,
          margins: `${marginLeft} ${marginRight}`,
          right,
        };
      }),
    };
  });
}

// SLOW(>=2s): the control read beside a short row and a header of the spec's tables at rest, at a
// sorted table's shown header, and beside a short row and a header with the wide table's box
// scrolled sideways; the tables' places read as the caret leaves and as a sort, a search and a
// filter go on and off; and Bob's comment read as a post.
test("the table menu's control covers no words of a short row or a header, at rest or scrolled sideways, and the room it keeps moves no table @phone", async ({
  page,
}) => {
  test.setTimeout(120_000);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const tables = await openSpecTables(page, issue.key);
  const wide = tables.first();
  const short = tables.nth(1);
  const frame = frameOf(wide);
  await expect(connectedDot(page)).toHaveText("connected");

  // At rest: the short table's one body row, one line of one word, and then its header. Each
  // caret goes in before its row is scrolled into view: the editor's first focus scrolls the page.
  const a = bodyCell(short, 0, 0);
  await placeCaret(page, "after", "a", a);
  await bringToView(a, "rest");
  await expect
    .soft(page.locator('button[aria-label="Edit table"]'), "the control beside the short row")
    .toBeVisible();
  await expect.soft
    .poll(() => controlBesideRow(a), { message: "at rest: the short row" })
    .toEqual(CONTROL_CLEAR);
  const rest = await settledValue("at rest: the tables' places", () => tablesPlace(page));
  await expect.soft
    .poll(() => pageOverflow(page), {
      message: "at rest: how far the page itself scrolls sideways past the window",
    })
    .toBeLessThanOrEqual(0);
  expect(
    Math.max(...rest.frames.map(({ right }) => right)),
    "at rest: the tables' frames end inside the window"
  ).toBeLessThanOrEqual(page.viewportSize()?.width ?? 0);
  if (!isPhone(page)) {
    expect(
      rest.frames.map(({ margins }) => margins),
      "a desktop editor's tables keep no room for the control"
    ).toEqual(["0px 0px", "0px 0px"]);
  }
  const one = short.locator("th").first();
  const shortFrame = frameOf(short);
  const sortOne = shortFrame.getByRole("button", { exact: true, name: "Sort by One" });
  await sortOne.click();
  await expect(shortFrame).toHaveAttribute("data-markdown-table-active", "true");
  await expect(page.getByRole("menu", { exact: true, name: "Edit table" })).toHaveCount(0);
  await bringToView(one, "rest");
  await expect
    .poll(() => controlBesideRow(one), {
      message: "short table, no selection change: the closed control follows the shown header",
    })
    .toEqual(CONTROL_CLEAR);
  await sortOne.click();
  await expect(one).toHaveAttribute("aria-sort", "descending");
  await sortOne.click();
  await expect(shortFrame).toHaveAttribute("data-markdown-table-active", "false");
  await bringToView(a, "rest");
  await expect
    .poll(() => controlBesideRow(a), {
      message: "short table, no selection change: the closed control returns to its short row",
    })
    .toEqual(CONTROL_CLEAR);
  expect(await tablesPlace(page), "the closed menu's freeze and thaw cycle").toEqual(rest);
  await placeCaret(page, "before", "One", headerText(short, 0));
  await bringToView(one, "rest");
  await expect.soft
    .poll(() => controlBesideRow(one), { message: "at rest: the header" })
    .toEqual(CONTROL_CLEAR);
  expect(await tablesPlace(page), "the caret in the short table's header").toEqual(rest);

  // The caret leaves the tables, and the control goes: no table moves.
  await placeCaret(page, "after", BEFORE_TABLE);
  await expect(page.locator('button[aria-label="Edit table"]')).toBeHidden();
  await expect(page.locator('button[aria-label="Edit table"]')).toHaveCount(1);
  expect(await tablesPlace(page), "the caret out of the tables").toEqual(rest);

  // A sort, a search and a filter each freeze the wide table: no table moves, and while it is
  // sorted the control stands at its shown header, clear of the header's words.
  const ready = bodyCell(wide, 3, 0);
  const recommendation = wide.locator("th").first();
  await placeCaret(page, "after", "Ready", ready);
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  await expect(page.getByRole("menu", { exact: true, name: "Edit table" })).toHaveCount(0);
  await bringToView(recommendation, "rest");
  await expect
    .poll(() => controlBesideRow(recommendation), {
      message: "sorted, with no selection change: the closed control follows the shown header",
    })
    .toEqual(CONTROL_CLEAR);
  expect(await tablesPlace(page), "sorted").toEqual(rest);
  // The press took the focus to the sort control; the editor takes it back.
  await documentEditor(page).focus();
  await placeCaret(page, "after", "Ready", ready);
  await bringToView(recommendation, "rest");
  await expect.soft
    .poll(() => controlBesideRow(recommendation), { message: "sorted: the shown header" })
    .toEqual(CONTROL_CLEAR);
  expect(await tablesPlace(page), "sorted, the caret in the table").toEqual(rest);
  // An open search and filter adds a filter control to each header, which widens its column.
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
  await frame.getByRole("searchbox", { name: "Search this table" }).fill("middle");
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  expect((await tablesPlace(page)).frames, "searched").toEqual(rest.frames);
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
  await filterTeam(page, frame, "Alpha", ALPHA_ROWS.length);
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  expect((await tablesPlace(page)).frames, "filtered").toEqual(rest.frames);
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "false");
  expect((await tablesPlace(page)).frames, "cleared").toEqual(rest.frames);

  // Scrolled sideways: a short row the menu adds to the wide table, and the wide table's header,
  // each with its first shown word at the box's left edge.
  const sampleColumn = SEEDED_HEADERS.indexOf("Sample");
  await documentEditor(page).focus();
  await placeCaret(page, "after", "seen", bodyCell(wide, 3, sampleColumn));
  await page.keyboard.press("ControlOrMeta+/");
  await page
    .getByRole("menu", { exact: true, name: "Edit table" })
    .getByRole("menuitem", { exact: true, name: "Add row below" })
    .click();
  await page.keyboard.type("a");
  const added = bodyCell(wide, 4, sampleColumn);
  await expect(added, "the added row's Sample cell").toHaveText("a");
  await placeCaret(page, "after", "a", added);
  expect(
    await bringToView(added, "edge"),
    "the added row: its box scrolled sideways"
  ).toBeGreaterThan(0);
  await expect.soft
    .poll(() => controlBesideRow(added), { message: "scrolled sideways: the short row" })
    .toEqual(CONTROL_CLEAR);
  const sample = wide.locator("th").nth(sampleColumn);
  await placeCaret(page, "before", "Sample", headerText(wide, sampleColumn));
  expect(
    await bringToView(sample, "edge"),
    "the header: its box scrolled sideways"
  ).toBeGreaterThan(0);
  await expect.soft
    .poll(() => controlBesideRow(sample), { message: "scrolled sideways: the header" })
    .toEqual(CONTROL_CLEAR);
  await expect.soft
    .poll(() => pageOverflow(page), {
      message: "scrolled sideways: how far the page itself scrolls sideways past the window",
    })
    .toBeLessThanOrEqual(0);

  // Bob's comment holds the same wide table as a post, which keeps no room for a control.
  const post = await openCommentTable(page, issue.key, comment.id);
  await expect(post).toBeVisible();
  expect(
    await frameOf(post).evaluate((element) => {
      const { marginLeft, marginRight } = getComputedStyle(element);
      return `${marginLeft} ${marginRight}`;
    }),
    "a post's table keeps no room for the control"
  ).toBe("0px 0px");
});

/** Search "middle" keeps the rows whose Center reads "Middle of row", and Team Gamma keeps rows 7,
 *  8, 9, 17, 18, 19, 27 and 28, of which row 8's Center reads "cobalt solo": 7 rows, among them
 *  row 28's worded reference and row 18's empty Mixed cell. */
const COPIED_ROWS = [7, 9, 17, 18, 19, 27, 28];

/** Pastes the clipboard into the spec of `into` after its words, waits until its stored table's
 *  rows are `codes`, in that order, and answers its stored text; `what` names the paste. */
async function pasteIntoSpec(
  page: Page,
  into: { readonly key: string; readonly primary_artifact_id: string },
  codes: readonly string[],
  what: string
): Promise<string> {
  await openSpec(page, into.key, PASTE_HERE);
  await placeCaret(page, "after", PASTE_HERE);
  await page.keyboard.press("Enter");
  await page.keyboard.press("ControlOrMeta+V");
  await expect
    .poll(
      async () => (await storedTableOf(into.primary_artifact_id)).rows.map((row) => row[CODE]),
      { message: `${what}: the pasted table's rows are not its rows in their drawn order` }
    )
    .toEqual(codes);
  return (await getArtifactText(into.primary_artifact_id)).markdown;
}

/** Presses the mouse on `from` and releases it at the end of `to`, as a person's drag does, with
 *  `table`'s box scrolled back to its start so both stand on the screen. */
async function mouseDrag(page: Page, table: Locator, from: Locator, to: Locator): Promise<void> {
  await table.evaluate((element) => {
    const scroll = element.closest("[data-markdown-table-scroll]");
    if (scroll instanceof HTMLElement) scroll.scrollLeft = 0;
  });
  await expect(from).toBeVisible();
  await expect(to).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
  const start = await from.boundingBox();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
  const end = await to.boundingBox();
  if (start === null || end === null) throw new Error("A drag's start or end is not drawn.");
  await page.mouse.move(start.x + 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(end.x + end.width - 4, end.y + end.height / 2, { steps: 12 });
  await page.mouse.up();
}

// SLOW(>=2s): a comment and a spec each sorted and filtered, four copies through the system
// clipboard, a mouse drag over the spec's table copied the same way, and three pastes into specs
// whose stored text is read back.
test("copy visible rows in their drawn order", async ({ context, page }) => {
  test.setTimeout(150_000);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedTableSpecAndComment();
  const fromComment = await createIssue({
    project: "CORE",
    spec: `${PASTE_HERE}\n`,
    title: "Pasted from a comment",
  });
  const fromSpec = await createIssue({
    project: "CORE",
    spec: `${PASTE_HERE}\n`,
    title: "Pasted from a spec",
  });
  // `force`: its title and its words are the other paste targets' own, which Dispatch would refuse
  // as a likely duplicate.
  const fromFilteredSpec = await createIssue({
    force: true,
    project: "CORE",
    spec: `${PASTE_HERE}\n`,
    title: "Pasted from a sorted and filtered spec",
  });
  const header = [...SEEDED_HEADERS];
  const sevenCodes = rowsByMixed(COPIED_ROWS).map(seededCodeOf);

  // A comment holds the seeded table, sorted by Mixed and filtered to 7 rows.
  const commentTable = await openCommentTable(page, issue.key, comment.id);
  const commentFrame = frameOf(commentTable);
  await commentFrame.getByRole("button", { name: "Sort by Mixed" }).click();
  await commentFrame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await commentFrame.getByRole("searchbox", { name: "Search this table" }).fill("middle");
  await filterTeam(page, commentFrame, "Gamma", 8);
  await expect(commentFrame.locator("[data-markdown-table-bar]")).toContainText("7 of 30 rows");
  expect(await visibleColumnValues(commentTable, CODE), "the 7 rows, sorted by Mixed").toEqual(
    sevenCodes
  );

  const fromPost = await copyTable(page, commentTable, "post");
  expect(codesOf(fromPost.text), "text/plain holds the 7 rows in their drawn order").toEqual(
    sevenCodes
  );
  expect(fromPost.text.split("\n")[0], "text/plain starts with the header").toContain(
    "Recommendation"
  );
  expect(fromPost.header, "text/html's first row is the header").toEqual(header);
  expect(codesOf(fromPost.htmlText), "text/html holds the 7 rows in their drawn order").toEqual(
    sevenCodes
  );
  expectNoFrameWords(fromPost.text, "the comment's text/plain");
  expectNoFrameWords(fromPost.htmlText, "the comment's text/html");

  // Pasted into a spec: its stored Markdown holds the header and the 7 rows in the sorted order.
  const pasted = await pasteIntoSpec(page, fromComment, sevenCodes, "the comment's table");
  expect(storedTable(pasted).header, "the pasted table's header").toEqual(header);
  expectNoFrameWords(pasted, "the spec the comment's table was pasted into");

  // A spec holds the seeded table, sorted by Mixed and filtered to the same 7 rows: its copy, and
  // its paste into a spec, hold them in the same order. Without the frame's copy handler the
  // browser copies each selection itself: `copyTable`'s still holds the 7 rows that show, and the
  // mouse drag below loses its last row.
  const specTable = (await openSpecTables(page, issue.key)).first();
  const specFrame = frameOf(specTable);
  await specFrame.getByRole("button", { name: "Sort by Mixed" }).click();
  await specFrame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await specFrame.getByRole("searchbox", { name: "Search this table" }).fill("middle");
  await filterTeam(page, specFrame, "Gamma", 8);
  await expect(specFrame.locator("[data-markdown-table-bar]")).toContainText("7 of 30 rows");
  expect(await visibleColumnValues(specTable, CODE), "the spec's 7 rows, sorted").toEqual(
    sevenCodes
  );
  // A mouse drag from the first header's words to the last row that shows, copied with the
  // platform's shortcut, holds the same rows in the same order as the selection `copyTable` makes.
  // A screen tall enough to hold the header and the 7 rows, with the table in its middle, holds
  // both ends of the drag: on the 900 px screen the last row's end lies past the screen's edge,
  // and the copy held the 7 rows without the frame's drag handling too.
  await page.setViewportSize({ height: 3000, width: DESKTOP.width });
  await specTable.evaluate((table) => table.scrollIntoView({ block: "center" }));
  await mouseDrag(
    page,
    specTable,
    headerText(specTable, 0),
    specTable.locator("tbody[data-markdown-table-projected] > tr").last().locator("td").first()
  );
  await page.keyboard.press("ControlOrMeta+C");
  const fromDrag = await readClipboard(page);
  const fromFiltered = await copyTable(page, specTable, "editor");
  expect(codesOf(fromFiltered.text), "the filtered spec table's text/plain").toEqual(sevenCodes);
  expect(codesOf(fromFiltered.htmlText), "the filtered spec table's text/html").toEqual(sevenCodes);
  expect(fromFiltered.header, "the filtered spec table's text/html header").toEqual(header);
  expectNoFrameWords(fromFiltered.text, "the filtered spec table's text/plain");
  expectNoFrameWords(fromFiltered.htmlText, "the filtered spec table's text/html");
  expect(codesOf(fromDrag.text), "a mouse drag over the filtered spec table: text/plain").toEqual(
    codesOf(fromFiltered.text)
  );
  expect(
    codesOf(fromDrag.htmlText),
    "a mouse drag over the filtered spec table: text/html"
  ).toEqual(codesOf(fromFiltered.htmlText));
  expect(fromDrag.header, "a mouse drag over the filtered spec table: text/html header").toEqual(
    fromFiltered.header
  );
  const pastedFiltered = await pasteIntoSpec(
    page,
    fromFilteredSpec,
    sevenCodes,
    "the filtered spec table"
  );
  expect(storedTable(pastedFiltered).header, "the pasted filtered table's header").toEqual(header);
  expectNoFrameWords(pastedFiltered, "the spec the filtered spec table was pasted into");

  // A spec table with nothing on, in a page of its own, copies every row in the order of the
  // document.
  const plainTable = (await openSpecTables(page, issue.key)).first();
  await expect(frameOf(plainTable)).toHaveAttribute("data-markdown-table-active", "false");
  const documentCodes = ALL_ROWS.map(seededCodeOf);
  const fromPlain = await copyTable(page, plainTable, "editor");
  expect(codesOf(fromPlain.text), "the untouched spec table's text/plain").toEqual(documentCodes);
  expect(codesOf(fromPlain.htmlText), "the untouched spec table's text/html").toEqual(
    documentCodes
  );
  const pastedPlain = await pasteIntoSpec(page, fromSpec, documentCodes, "the untouched table");
  expect(storedTable(pastedPlain).header, "the pasted untouched table's header").toEqual(header);
  expectNoFrameWords(pastedPlain, "the spec the untouched table was pasted into");
});

// SLOW(>=2s): a spec sorted and filtered to 7 rows, then two mouse drags over it, each copied
// through the system clipboard.
test("copy visible rows after a mouse drag from the header or from the words before the table", async ({
  context,
  page,
}) => {
  test.setTimeout(120_000);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  // Tall enough to hold the 7 rows: a drag past the screen's edge scrolls nothing here.
  await page.setViewportSize({ height: 3000, width: DESKTOP.width });
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const table = (await openSpecTables(page, issue.key)).first();
  const frame = frameOf(table);
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await frame.getByRole("searchbox", { name: "Search this table" }).fill("middle");
  await filterTeam(page, frame, "Gamma", 8);
  await expect(frame.locator("[data-markdown-table-bar]")).toContainText("7 of 30 rows");
  const sevenCodes = rowsByMixed(COPIED_ROWS).map(seededCodeOf);
  const lastShown = table.locator("tbody[data-markdown-table-projected] > tr").last().locator("td");
  const starts = [
    ["the first header's words", table.locator("th [data-markdown-table-header-text]").first()],
    ["the words before the table", documentEditor(page).getByText(BEFORE_TABLE)],
  ] as const;
  for (const [what, from] of starts) {
    await mouseDrag(page, table, from, lastShown.first());
    await page.keyboard.press("ControlOrMeta+C");
    const copied = await readClipboard(page);
    expect
      .soft(codesOf(copied.text), `a drag from ${what}: text/plain holds the 7 rows shown`)
      .toEqual(sevenCodes);
  }
});

// SLOW(>=2s): a sorted and filtered spec, a selection dragged from its paragraph into copied rows,
// a second drag from inside the highlight onto the table's search box, and stored text read back.
test("takes no edits: a drag from words selected into copied rows writes no stale drag data", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ height: 3000, width: DESKTOP.width });
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
  const frame = frameOf(table);
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  const search = frame.getByRole("searchbox", { name: "Search this table" });
  await search.fill("middle");
  await filterTeam(page, frame, "Gamma", 8);
  await expect(frame.locator("[data-markdown-table-bar]")).toContainText("7 of 30 rows");
  // Leave a real page text box empty for the drag's drop; the column filter still freezes the table.
  await search.fill("");
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  await expect(table.locator("tbody[data-markdown-table-projected] > tr")).toHaveCount(8);
  const words = documentEditor(page).getByText(BEFORE_TABLE, { exact: true });
  const last = table
    .locator("tbody[data-markdown-table-projected] > tr")
    .last()
    .locator("td")
    .first();
  await mouseDrag(page, table, words, last);
  expect(
    await page.evaluate(() => {
      const selection = document.getSelection();
      return {
        anchor: selection?.anchorNode?.textContent,
        copied:
          selection?.focusNode?.parentElement?.closest("tbody[data-markdown-table-projected]") !=
          null,
        range: selection?.isCollapsed === false,
      };
    }),
    "the mouse selected the paragraph's words through a copied row"
  ).toEqual({ anchor: BEFORE_TABLE, copied: true, range: true });
  await page.evaluate(() => {
    window.__selectionDragStarts = [];
    document.addEventListener("dragstart", (event) => {
      window.__selectionDragStarts?.push(event.defaultPrevented);
    });
  });
  const start = await words.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const rect = range.getBoundingClientRect();
    return { x: rect.x + rect.width / 2, y: rect.y + rect.height / 2 };
  });
  await expect(search).toBeVisible();
  const end = await settledValue("the drop's text box", () => search.boundingBox());
  if (end === null) throw new Error("The drop's text box is not drawn");
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x + end.width / 2, end.y + end.height / 2, { steps: 12 });
  await page.mouse.up();
  await nextFrames(page);
  const starts = await page.evaluate(() => window.__selectionDragStarts);
  expect(starts, "the press inside the highlight attempted exactly one drag").toHaveLength(1);
  expect
    .soft(starts, "the attempted drag is canceled, not left to browser serialization")
    .toEqual([true]);
  await expect(search, "the drop writes neither stale words nor row text").toHaveValue("");
  await expect(words).toHaveText(BEFORE_TABLE);
  // A drop the editor took reaches the stored text within a second, so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(issue.primary_artifact_id)).markdown, "the stored document").toBe(
    stored
  );
});

// SLOW(>=2s): a sorted spec, selections moved into copied rows by a click and a mouse drag, all
// three selection actions and the Comment chord refused, and the stored document read back.
test("takes no edits: the selection bar hides and marks nothing when selection moves into copied rows", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ height: 3000, width: DESKTOP.width });
  const { issue } = await seedTableSpecAndComment({ beforeTable: BEFORE_TABLE });
  const table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
  const frame = frameOf(table);
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frame).toHaveAttribute("data-markdown-table-active", "true");
  const copied = table
    .locator("tbody[data-markdown-table-projected] > tr")
    .first()
    .locator("td")
    .first();
  const bar = actionBar(page);
  await expect(bar).toHaveCount(1);
  const marks = documentEditor(page).locator(
    '[data-proof="comment"], [data-proof="suggestion"], [data-dispatch="ask"]'
  );
  await expect(marks).toHaveCount(0);
  for (const gesture of ["click", "drag"] as const) {
    await selectEditorText(page, "before the table");
    await expect(bar, `${gesture}: the words first have a selection bar`).toBeVisible();
    if (gesture === "click") await copied.click();
    else {
      await mouseDrag(
        page,
        table,
        documentEditor(page).getByText(BEFORE_TABLE, { exact: true }),
        copied
      );
    }
    expect(
      await page.evaluate(
        () =>
          document
            .getSelection()
            ?.focusNode?.parentElement?.closest("tbody[data-markdown-table-projected]") != null
      ),
      `${gesture}: the page's selection ends in copied rows`
    ).toBe(true);
    await expect.soft(bar, `${gesture}: the stale selection bar is hidden`).toBeHidden();
    for (const label of ["Comment", "Suggest", "Ask"]) {
      // A retained button reference can still call act after the bar hides. Exercise that guard
      // independently of display:none, as well as the real chord below.
      await bar
        .getByRole("button", { exact: true, includeHidden: true, name: label })
        .dispatchEvent("click");
      await nextFrames(page);
      await expect(composer(page), `${gesture}: ${label} opens no composer`).toHaveCount(0);
      await expect(marks, `${gesture}: ${label} adds no mark`).toHaveCount(0);
    }
    await page.keyboard.press(`${await modKey(page)}+Alt+KeyM`);
    await nextFrames(page);
    await expect(composer(page), `${gesture}: the Comment chord opens no composer`).toHaveCount(0);
    await expect(marks, `${gesture}: the Comment chord adds no mark`).toHaveCount(0);
  }
  // A comment, a suggestion or an ask the editor took reaches the stored text within a second,
  // so three leave it the time.
  await page.waitForTimeout(3_000);
  expect((await getArtifactText(issue.primary_artifact_id)).markdown, "the stored document").toBe(
    stored
  );
});

// SLOW(>=2s): edits of a cell and a header stored, a row emptied and deleted, a copy through the
// system clipboard, and three presses on a reference that each open its issue.
test("an inactive table does today what it did before @phone", async ({ context, page }) => {
  test.setTimeout(120_000);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { issue, refs } = await seedTableSpecAndComment();
  const artifactId = issue.primary_artifact_id;
  const refKeys: readonly [string, string, string] = [refs[0].key, refs[1].key, refs[2].key];
  let table = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(frameOf(table)).toHaveAttribute("data-markdown-table-active", "false");

  // Typed into a body cell and into a header cell, the new words are stored, and no word of a
  // control is.
  await placeCaret(page, "after", "Ready", bodyCell(table, 0, 0));
  await page.keyboard.type(" kept");
  await placeCaret(page, "after", "Stage", headerText(table, 1));
  await page.keyboard.type(" now");
  await expect
    .poll(
      async () => {
        const stored = await storedTableOf(artifactId);
        return { cell: stored.rows[0]?.[0], header: stored.header[1] };
      },
      { message: "the typed words were not stored in the cell and the header" }
    )
    .toEqual({ cell: "Ready kept", header: "Stage now" });
  expectNoFrameWords((await getArtifactText(artifactId)).markdown, "the stored text");
  expect((await storedTableOf(artifactId)).rows, "every row is stored").toHaveLength(
    SEEDED_ROW_COUNT
  );

  // A row emptied, its twelve cells selected from its first and cleared, and Backspace deletes it.
  const emptied = 4;
  await placeCaret(page, "after", "Ready", bodyCell(table, emptied, 0));
  for (let column = 1; column < SEEDED_HEADERS.length; column += 1) {
    await page.keyboard.press("Shift+ArrowRight");
  }
  await expect(table.locator(".selectedCell"), "the row's cells are not selected").toHaveCount(
    SEEDED_HEADERS.length
  );
  await page.keyboard.press("Delete");
  await expect
    .poll(async () => (await rowTexts(table, "document"))[emptied + 1], {
      message: "the row was not emptied",
    })
    .toBe(Array.from({ length: SEEDED_HEADERS.length }, () => "").join(" | "));
  await page.keyboard.press("Backspace");
  const remaining = ALL_ROWS.filter((row) => row !== emptied).map(seededCodeOf);
  await expect
    .poll(async () => (await storedTableOf(artifactId)).rows.map((row) => row[CODE]), {
      message: "Backspace did not delete the empty row from the stored text",
    })
    .toEqual(remaining);

  // The whole table selected and copied: the clipboard holds the cells in the order of the
  // document.
  await expect
    .poll(() => visibleColumnValues(table, CODE), { message: "the editor's rows" })
    .toEqual(remaining);
  const copied = await copyTable(page, table, "editor");
  expect(codesOf(copied.text), "text/plain in the order of the document").toEqual(remaining);
  expect(codesOf(copied.htmlText), "text/html in the order of the document").toEqual(remaining);
  expectNoFrameWords(copied.text, "the copy's text/plain");

  // A press on a reference in a cell opens its target, with no sort on. The caret goes to the
  // short table first: inside a selection the editor draws a reference as its address's text.
  await placeCaret(
    page,
    "after",
    "c",
    documentEditor(page).locator("table").nth(1).locator("td").last()
  );
  const firstKey = seededReferenceKeyOf(0, refKeys);
  const reference = bodyCell(table, 0, REFERENCE).locator(
    `a[data-dispatch-href="dispatch://${firstKey}"]`
  );
  await expect(reference, "the first row's reference is not drawn").toHaveCount(1);
  await reference.click();
  await expect(page).toHaveURL(new RegExp(`/issues/${firstKey}(?:[/?#]|$)`, "u"));

  // And with a sort on, in the copied row the sort draws first.
  table = (await openSpecTables(page, issue.key)).first();
  await frameOf(table).getByRole("button", { name: "Sort by Mixed" }).click();
  await expect(frameOf(table)).toHaveAttribute("data-markdown-table-active", "true");
  const sortedFirst = rowsByMixed(ALL_ROWS.filter((row) => row !== emptied))[0] ?? 0;
  const sortedKey = seededReferenceKeyOf(sortedFirst, refKeys);
  expect(
    (await visibleReferenceKeys(table, REFERENCE))[0],
    "the first copied row's reference"
  ).toBe(sortedKey);
  const copiedReference = table
    .locator("tbody[data-markdown-table-projected] > tr")
    .first()
    .locator(":scope > td")
    .nth(REFERENCE)
    .locator("a")
    .first();
  await expect(copiedReference, "the copied row draws no reference").toHaveCount(1);
  await copiedReference.click();
  await expect(page).toHaveURL(new RegExp(`/issues/${sortedKey}(?:[/?#]|$)`, "u"));

  // And with only a filter on, Team's Gamma rows in the order of the document, in the copied row
  // the filter keeps first.
  table = (await openSpecTables(page, issue.key)).first();
  const filterFrame = frameOf(table);
  await filterFrame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  const gammaRows = ALL_ROWS.filter((row) => row !== emptied && seededTeamOf(row) === "Gamma");
  await filterTeam(page, filterFrame, "Gamma", gammaRows.length);
  await expect(filterFrame).toHaveAttribute("data-markdown-table-active", "true");
  await expect(filterFrame.locator("th[aria-sort]"), "a sort is on").toHaveCount(0);
  await expect
    .poll(() => visibleReferenceKeys(table, REFERENCE), { message: "the Gamma rows' references" })
    .toEqual(gammaRows.map((row) => seededReferenceKeyOf(row, refKeys)));
  const filteredKey = seededReferenceKeyOf(gammaRows[0] ?? 0, refKeys);
  const filteredReference = table
    .locator("tbody[data-markdown-table-projected] > tr")
    .first()
    .locator(":scope > td")
    .nth(REFERENCE)
    .locator("a")
    .first();
  await expect(filteredReference, "the filtered copied row draws no reference").toHaveCount(1);
  await filteredReference.click();
  await expect(page).toHaveURL(new RegExp(`/issues/${filteredKey}(?:[/?#]|$)`, "u"));
});

/**
 * With the keyboard alone, from `start`, the stop before the table: Tab stops on Columns, on Search
 * and filter, on the box that scrolls sideways where `scrollStop` (named "Table, scrolls
 * sideways"), and on each header's sort control, in the order they show. Enter opens Columns and
 * Escape gives the focus back; Space opens Search and filter with the focus in its search box, and
 * Enter on Close shuts it with the focus back on Search and filter; the Right arrow scrolls the
 * box; Enter and Space each sort by their header, and the last two presses give back the order of
 * the document.
 */
async function expectTabWalk(
  page: Page,
  table: Locator,
  start: Locator,
  place: string,
  scrollStop: boolean
): Promise<void> {
  const frame = frameOf(table);
  const scrollBox = frame.locator("[data-markdown-table-scroll]");
  const focused = page.locator(":focus");
  if (scrollStop) {
    await expect(scrollBox, `${place}: the box that scrolls is a tab stop`).toHaveAttribute(
      "tabindex",
      "0"
    );
  }
  await start.focus();
  await expect(start, `${place}: the focus stands before the table`).toBeFocused();

  const columns = frame.getByRole("button", { exact: true, name: "Columns" });
  await page.keyboard.press("Tab");
  await expect(columns, `${place}: Tab stops first on Columns`).toBeFocused();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("dialog", { name: "Columns" });
  await expect(menu, `${place}: Enter opens the Columns menu`).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu, `${place}: Escape shuts the Columns menu`).toHaveCount(0);
  await expect(columns, `${place}: Escape gives the focus back to Columns`).toBeFocused();

  const searchAndFilter = frame.getByRole("button", { exact: true, name: "Search and filter" });
  await page.keyboard.press("Tab");
  await expect(searchAndFilter, `${place}: Tab stops next on Search and filter`).toBeFocused();
  await page.keyboard.press("Space");
  await expect(
    frame.getByRole("searchbox", { name: "Search this table" }),
    `${place}: Space opens Search and filter in its search box`
  ).toBeFocused();
  // The row's own controls follow its search box: Clear, then Columns, then Close.
  for (const name of ["Clear", "Columns", "Close"]) {
    await page.keyboard.press("Tab");
    await expect(focused, `${place}: Tab in the open row stops on ${name}`).toHaveAccessibleName(
      name
    );
  }
  await page.keyboard.press("Enter");
  await expect(control(frame, CONTROL.controlRow), `${place}: Enter on Close`).toHaveCount(0);
  await expect(searchAndFilter, `${place}: Close gives the focus back`).toBeFocused();

  if (scrollStop) {
    await page.keyboard.press("Tab");
    await expect(scrollBox, `${place}: Tab stops once on the box that scrolls`).toBeFocused();
    await expect(scrollBox, `${place}: the box's name`).toHaveAccessibleName(TABLE_SCROLL_LABEL);
    await page.keyboard.press("ArrowRight");
    await expect
      .poll(() => scrollBox.evaluate((element) => element.scrollLeft), {
        message: `${place}: the Right arrow on the box does not scroll it`,
      })
      .toBeGreaterThan(0);
  }

  for (const [index, name] of SEEDED_HEADERS.entries()) {
    await page.keyboard.press("Tab");
    const sort = frame.getByRole("button", { name: `Sort by ${name}` });
    await expect(sort, `${place}: Tab stops on the sort control of ${name}`).toBeFocused();
    await page.keyboard.press(index % 2 === 0 ? "Enter" : "Space");
    await expect(
      frame.getByRole("columnheader", { name: new RegExp(`^${name}\\b`, "u") }),
      `${place}: ${index % 2 === 0 ? "Enter" : "Space"} sorts by ${name}`
    ).toHaveAttribute("aria-sort", "ascending");
  }
  const last = SEEDED_HEADERS[SEEDED_HEADERS.length - 1] ?? "";
  await page.keyboard.press("Enter");
  await page.keyboard.press("Space");
  await expect(
    frame.getByRole("columnheader", { name: new RegExp(`^${last}\\b`, "u") }),
    `${place}: the third press gives back the order of the document`
  ).not.toHaveAttribute("aria-sort");
  await expect(focused, `${place}: the sort keeps the focus`).toHaveAccessibleName(
    `Sort by ${last}`
  );
}

// SLOW(>=2s): Tab walks over a comment, an earlier version and the live spec, the caret moved by
// the arrow keys across a header row, and the row keys of the new issue page walked twice.
test("keyboard reaches every table control and the scrolling box", async ({ browser, page }) => {
  test.setTimeout(150_000);
  await page.setViewportSize(DESKTOP);
  const { comment, issue, wideTable } = await seedTableSpecAndComment({
    beforeTable: BEFORE_LINK,
  });

  // In a comment, which takes no edits.
  const commentTable = await openCommentTable(page, issue.key, comment.id);
  await expectTabWalk(
    page,
    commentTable,
    commentTable
      .locator("xpath=ancestor::div[contains(@class,'dispatch-markdown')][1]")
      .getByRole("link", { name: "Before table" }),
    "comment",
    true
  );

  // In an earlier version of the spec, which takes no edits.
  await editArtifact(issue.primary_artifact_id, {
    ops: [{ after: "end", markdown: "A later version.", op: "insert" }],
  });
  await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
  const version = page.getByTestId("version-view");
  await expect(version.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
    "contenteditable",
    "false"
  );
  const versionTable = version.locator(".milkdown table").first();
  await expect(versionTable).toBeVisible();
  await expectTabWalk(
    page,
    versionTable,
    version.getByRole("link", { name: "Before table" }),
    "earlier version",
    true
  );

  // In the live spec, whose box takes no tab stop: the caret moves into it.
  const specTable = (await openSpecTables(page, issue.key)).first();
  await expect(connectedDot(page)).toHaveText("connected");
  await expectTabWalk(page, specTable, documentEditor(page), "live spec", false);
  // The caret moved by the Right arrow alone from the first header's start to the last header,
  // past the frame's right edge: each read follows one press, so the walk stops in the first
  // place of the last column.
  const scrollBox = frameOf(specTable).locator("[data-markdown-table-scroll]");
  await scrollBox.evaluate((element) => {
    element.scrollLeft = 0;
  });
  await expect
    .poll(() => scrollBox.evaluate((element) => element.scrollWidth - element.clientWidth), {
      message: "the spec's table is no wider than its frame",
    })
    .toBeGreaterThan(0);
  await placeCaret(page, "before", SEEDED_HEADERS[0], headerText(specTable, 0));
  await expect
    .poll(() => caretCell(specTable), { message: "the caret is not in the first header" })
    .toEqual({ column: 0, header: true, row: -1 });
  await expect
    .poll(
      async () => {
        await page.keyboard.press("ArrowRight");
        return caretCell(specTable);
      },
      { intervals: [20], message: "the arrows did not reach the last column", timeout: 30_000 }
    )
    .toEqual({ column: SEEDED_HEADERS.length - 1, header: true, row: -1 });
  await expect
    .poll(() => scrollBox.evaluate((element) => element.scrollLeft), {
      message: "the frame did not scroll to the caret",
    })
    .toBeGreaterThan(0);
  const caret = await scrollBox.evaluate((element) => {
    const range = document.getSelection()?.getRangeAt(0);
    const rect = range?.getClientRects()[0] ?? range?.getBoundingClientRect();
    const box = element.getBoundingClientRect();
    return {
      box: { left: box.left, right: box.right },
      caret: rect === undefined ? null : { left: rect.left, right: rect.right },
    };
  });
  expect(caret.caret, "the caret has no rectangle").not.toBeNull();
  expect(caret.caret?.left ?? -1, "the caret is left of the frame's box").toBeGreaterThanOrEqual(
    caret.box.left - 1
  );
  expect(
    caret.caret?.right ?? Number.POSITIVE_INFINITY,
    "the caret is right of the frame's box"
  ).toBeLessThanOrEqual(caret.box.right + 1);

  // In a row of the new issue page, the keys that reach the row's links reach the frame's
  // controls: `f` steps through the links, then Columns, Search and filter and each sort control.
  const tableNote = "table-note";
  // `force`: its spec holds the same table as the issue above, which Dispatch would refuse as a
  // likely duplicate.
  const outlineIssue = await createIssue({
    force: true,
    project: "CORE",
    spec: [
      "The release checks.",
      "",
      ':::callout{#summary kind="note"}',
      "Checks for the release.",
      ":::",
      "",
      `:::callout{#${tableNote} kind="note"}`,
      "The table lists each check.",
      "",
      wideTable,
      ":::",
      "",
    ].join("\n"),
    title: "A note that holds the seeded table",
  });
  const reader = await asUser(browser, READER, { viewport: DESKTOP });
  try {
    await withIssuePage(reader, READER);
    const outline = await reader.newPage();
    await openOutline(outline, outlineIssue.key);
    const row = await focusRow(outline, blockNode("spec", tableNote));
    const rowTable = rowWords(row).locator("table");
    await expect(rowTable, "the row draws its table").toHaveCount(1);
    const rowFrame = frameOf(rowTable);
    await expect(rowFrame.getByRole("button", { name: "Sort by Sum" })).toHaveCount(1);
    /** Where `f` left the focus: whether on a control of the frame's line or of a header, and its
     *  name. */
    const stop = () =>
      outline.evaluate(() => {
        const focusedNow = document.activeElement;
        return {
          frame:
            focusedNow?.closest(
              "[data-markdown-table-bar], [data-markdown-table-header-controls]"
            ) != null,
          name: (focusedNow?.getAttribute("aria-label") ?? focusedNow?.textContent ?? "").trim(),
        };
      });
    // More presses than the row has stops - its thirty links and its controls - so the walk goes
    // round at least once.
    const stops: { readonly frame: boolean; readonly name: string }[] = [];
    for (let press = 0; press < 80; press += 1) {
      await outline.keyboard.press("f");
      stops.push(await stop());
    }
    const frameStops = stops.filter(({ frame }) => frame).map(({ name }) => name);
    expect(frameStops.slice(0, 2 + SEEDED_HEADERS.length), "f's stops on the frame").toEqual([
      "Columns",
      "Search and filter",
      ...SEEDED_HEADERS.map((name) => `Sort by ${name}`),
    ]);
    // And its inputs: Search and filter, pressed with Enter, puts the focus in its search box,
    // Escape gives the row back, and `f` then reaches a header's filter and the search box.
    const searchAndFilter = rowFrame.getByRole("button", {
      exact: true,
      name: "Search and filter",
    });
    await expect
      .poll(
        async () => {
          await outline.keyboard.press("f");
          return (await stop()).name;
        },
        { intervals: [50], message: "f never came back to Search and filter" }
      )
      .toBe("Search and filter");
    await expect(searchAndFilter).toBeFocused();
    await outline.keyboard.press("Enter");
    const searchBox = rowFrame.getByRole("searchbox", { name: "Search this table" });
    await expect(searchBox, "Enter on Search and filter").toBeFocused();
    await outline.keyboard.press("Escape");
    await expect(row, "Escape from the search box gives the row back").toBeFocused();
    const reached: string[] = [];
    await expect
      .poll(
        async () => {
          await outline.keyboard.press("f");
          const now = await stop();
          reached.push(now.name);
          return searchBox.evaluate((element) => element === document.activeElement);
        },
        { intervals: [50], message: "f never reached the table's search box" }
      )
      .toBe(true);
    expect(
      reached.some((name) => name.startsWith("Filter Team")),
      `f reaches no header's filter on its way: ${reached.join(", ")}`
    ).toBe(true);
  } finally {
    await reader.close();
  }
});

/** The state the rows below make of a table and read again: the widths of its columns, rounded,
 *  Mixed's sort, the Code of each row that shows, whether the Alpha filter's chip and the open
 *  control row show, the count, and the words in the search box (null with no search box). */
function tableState(table: Locator) {
  return table.evaluate((element) => {
    const frame = element.closest("[data-markdown-table-frame]");
    const headers = [...element.querySelectorAll("th")];
    const mixed = headers.find(
      (header) =>
        header.querySelector("[data-markdown-table-header-text]")?.textContent?.trim() === "Mixed"
    );
    const projected = element.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
    const rows =
      projected !== null && !projected.hidden
        ? [...projected.querySelectorAll<HTMLTableRowElement>(":scope > tr")]
        : [
            ...element.querySelectorAll<HTMLTableRowElement>(
              "tbody[data-markdown-table-content] > tr"
            ),
          ]
            .slice(1)
            .filter((row) => !row.hidden && getComputedStyle(row).display !== "none");
    const bar = frame?.querySelector("[data-markdown-table-bar]");
    return {
      codes: rows.map((row) => (row.cells[9]?.textContent ?? "").trim()),
      count: /\d+ of \d+ rows|\d+ rows/u.exec(bar?.textContent ?? "")?.[0] ?? null,
      filterChip: frame?.querySelector('[aria-label="Remove Team: Alpha filter"]') != null,
      open: frame?.querySelector('[data-control="control-row"]') != null,
      search:
        frame?.querySelector<HTMLInputElement>('input[data-control="search-box"]')?.value ?? null,
      sort: mixed?.getAttribute("aria-sort") ?? null,
    };
  });
}

/** The search the rows below type: Center reads "mid" in row 0 and "Middle of row" in every row
 *  but 2, 4, 8 and 10, and no other cell holds it. */
const STATE_SEARCH = "mid";

/** What `tableState` reads of the seeded table as it first shows: every row in the order of the
 *  document, no sort, no filter, no search and Search and filter closed. */
const START_STATE = {
  codes: ALL_ROWS.map(seededCodeOf),
  count: `${SEEDED_ROW_COUNT} rows`,
  filterChip: false,
  open: false,
  search: null,
  sort: null,
};

/** Widens the second column by 80 px, sorts by Mixed and opens Search and filter with Team's
 *  Alpha filter on and a search typed; answers the widths and the state that make. */
async function makeTableState(page: Page, table: Locator, place: string) {
  const frame = frameOf(table);
  const start = await settledValue(`${place}: the start widths`, () => headerWidths(table));
  await dragResizeEdge(page, table, 1, 80, "mouse");
  const widths = await headerWidths(table);
  expectPixels(widths[1], start[1] + 80, `${place}: the second column 80 px wider`);
  await frame.getByRole("button", { name: "Sort by Mixed" }).click();
  await frame.getByRole("button", { exact: true, name: "Search and filter" }).click();
  await filterTeam(page, frame, "Alpha", ALPHA_ROWS.length);
  await frame.getByRole("searchbox", { name: "Search this table" }).fill(STATE_SEARCH);
  const shown = ALPHA_ROWS.filter((row) =>
    seededCenterOf(row).toLowerCase().includes(STATE_SEARCH)
  );
  const state = {
    codes: rowsByMixed(shown).map(seededCodeOf),
    count: `${shown.length} of 30 rows`,
    filterChip: true,
    open: true,
    search: STATE_SEARCH,
    sort: "ascending",
  };
  await expect
    .poll(() => tableState(table), { message: `${place}: the state made` })
    .toEqual(state);
  return { start, state, widths };
}

/** Holds `table`'s column widths to `widths`, each within 2 px. */
async function expectWidths(table: Locator, widths: readonly number[], what: string) {
  const now = await headerWidths(table);
  expect(now, `${what}: the number of columns`).toHaveLength(widths.length);
  for (const [column, width] of widths.entries()) {
    expectPixels(now[column] ?? 0, width, `${what}: column ${column}`);
  }
}

/** Marks the element `locator` names, so a later read can tell a new element from it. */
function markElement(locator: Locator): Promise<void> {
  return locator.evaluate((element) => {
    (element as HTMLElement & { keepsStateMark?: true }).keepsStateMark = true;
  });
}

/** Whether the element `locator` names now is one `markElement` marked. */
function isMarked(locator: Locator): Promise<boolean> {
  return locator.evaluate(
    (element) => (element as HTMLElement & { keepsStateMark?: true }).keepsStateMark === true
  );
}

// SLOW(>=2s): a spec and a comment each widened, sorted, filtered and searched, both shown again
// after a tab switch, the editor and the comment's table built again after the issue is left and
// come back to, the comment painted again after its author's edit, and a reload.
test("keeps its state through repaint and reload", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize(DESKTOP);
  const { comment, issue, wideTable } = await seedTableSpecAndComment();
  const conversationTab = page.getByRole("tab", { name: "Conversation" });
  const specTab = page.getByRole("tab", { name: "Spec" });

  // In a spec: a width, a sort, and Search and filter open with one filter on and a search typed.
  let specTable = (await openSpecTables(page, issue.key)).first();
  const spec = await makeTableState(page, specTable, "spec");
  await markElement(documentEditor(page));
  // The Conversation tab and the Spec tab again, in the same page: the view is as before.
  await conversationTab.click();
  await expect(conversationTab).toHaveAttribute("aria-selected", "true");
  await specTab.click();
  await expect(specTab).toHaveAttribute("aria-selected", "true");
  await expect
    .poll(() => tableState(specTable), { message: "the spec's view after the tab switch" })
    .toEqual(spec.state);
  await expectWidths(specTable, spec.widths, "the spec's widths after the tab switch");
  // The issue page keeps a tab it has drawn (`IssuePage.tsx`'s tab panels), so the editor that
  // shows is the one before the switch. Left for the Inbox and come back to, in the same page,
  // the issue builds its editor again, and the new editor draws the table under the same view.
  await openFromSidebar(page, "Inbox");
  await expect(documentEditor(page), "the Inbox draws the spec's editor").toHaveCount(0);
  await page.goBack();
  specTable = documentEditor(page).locator("table").first();
  await expect(specTable).toBeVisible();
  expect(await isMarked(documentEditor(page)), "the issue built no new editor").toBe(false);
  await expect
    .poll(() => tableState(specTable), { message: "the spec's view in the new editor" })
    .toEqual(spec.state);
  await expectWidths(specTable, spec.widths, "the spec's widths in the new editor");

  // In a comment: the same. Left for the Inbox and come back to, in the same page, the
  // Conversation draws the comment's table anew under the same view. Its author's edit then paints
  // it again, under the same view, while the reader is typing in its search box: the box keeps
  // the focus and the caret, and the reader types on.
  await conversationTab.click();
  let commentTable = await expandCommentTable(page, comment.id);
  const made = await makeTableState(page, commentTable, "comment");
  await specTab.click();
  await expect(specTab).toHaveAttribute("aria-selected", "true");
  await conversationTab.click();
  await expect(conversationTab).toHaveAttribute("aria-selected", "true");
  await expect
    .poll(() => tableState(commentTable), { message: "the comment's view after the tab switch" })
    .toEqual(made.state);
  await expectWidths(commentTable, made.widths, "the comment's widths after the tab switch");
  await markElement(commentTable);
  await openFromSidebar(page, "Inbox");
  await expect(commentTable, "the Inbox draws the comment's table").toHaveCount(0);
  await page.goBack();
  commentTable = await expandCommentTable(page, comment.id);
  await expect(commentTable).toBeVisible();
  expect(await isMarked(commentTable), "the Conversation drew no new table").toBe(false);
  await expect
    .poll(() => tableState(commentTable), {
      message: "the comment's view after the Inbox and Back",
    })
    .toEqual(made.state);
  await expectWidths(commentTable, made.widths, "the comment's widths after the Inbox and Back");
  const commentSearch = frameOf(commentTable).getByRole("searchbox", {
    name: "Search this table",
  });
  await commentSearch.focus();
  await commentSearch.evaluate((box) => (box as HTMLInputElement).setSelectionRange(1, 1));

  await markElement(commentTable);
  const firstRow = "|Ready|Preflight check step|yes|";
  expect(wideTable, "the seeded table's first row").toContain(firstRow);
  await editComment(
    comment.id,
    { body: wideTable.replace(firstRow, "|Ready|Preflight check step|yes edited|") },
    { login: "bob" }
  );
  const firstRowAt = made.state.codes.indexOf(seededCodeOf(0));
  await expect
    .poll(async () => (await visibleColumnValues(commentTable, TAG))[firstRowAt], {
      message: "the edit did not paint the comment again under the same view",
    })
    .toBe("yes edited");
  expect(await isMarked(commentTable), "the edit painted no new table").toBe(false);
  await expect
    .poll(() => tableState(commentTable), { message: "the comment's view on its new text" })
    .toEqual(made.state);
  await expectWidths(commentTable, made.widths, "the comment's widths on its new text");
  await expect(commentSearch, "the repaint took the focus from the search box").toBeFocused();
  await page.keyboard.type("z");
  await expect(commentSearch, "the reader types on at the caret they left").toHaveValue(
    `${STATE_SEARCH.slice(0, 1)}z${STATE_SEARCH.slice(1)}`
  );

  // A reload gives the start state, in the comment and in the spec. The edit widened the comment's
  // Tag column ("yes edited"), so its start widths are read first in a page of their own, which
  // holds no view of the table.
  const fresh = await page.context().newPage();
  let commentStart: number[];
  try {
    await fresh.setViewportSize(DESKTOP);
    const freshTable = await openCommentTable(fresh, issue.key, comment.id);
    await expect(freshTable).toContainText("yes edited");
    await expect
      .poll(() => tableState(freshTable), { message: "a fresh page's comment" })
      .toEqual(START_STATE);
    commentStart = await headerWidths(freshTable);
  } finally {
    await fresh.close();
  }
  expect(commentStart[1], "the fresh page's Stage column holds no drag").toBeLessThan(
    (made.widths[1] ?? 0) - 40
  );
  await page.reload();
  commentTable = await expandCommentTable(page, comment.id);
  await expect
    .poll(() => tableState(commentTable), { message: "the comment after a reload" })
    .toEqual(START_STATE);
  await expectWidths(commentTable, commentStart, "the comment's widths after a reload");
  await specTab.click();
  specTable = documentEditor(page).locator("table").first();
  await expect(specTable).toBeVisible();
  await expect
    .poll(() => tableState(specTable), { message: "the spec after a reload" })
    .toEqual(START_STATE);
  await expectWidths(specTable, spec.start, "the spec's widths after a reload");
});

// SLOW(>=2s): an earlier version of a spec and a priority's description each widened, sorted,
// filtered and searched, then drawn again after the reader leaves for the Inbox and comes back.
test("keeps its state in an earlier version and a priority's description across a remount", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize(DESKTOP);
  const { issue, wideTable } = await seedTableSpecAndComment();

  // An earlier version of the spec, whose editor mints its block ids at each build.
  await editArtifact(issue.primary_artifact_id, {
    ops: [{ after: "end", markdown: "A later version.", op: "insert" }],
  });
  await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
  const version = page.getByTestId("version-view");
  const versionEditor = version.getByRole("textbox", { name: "Document editor" });
  await expect(versionEditor).toHaveAttribute("contenteditable", "false");
  const versionTable = version.locator(".milkdown table").first();
  const past = await makeTableState(page, versionTable, "the earlier version");
  await markElement(versionEditor);
  await openFromSidebar(page, "Inbox");
  await expect(version, "the Inbox draws the earlier version").toHaveCount(0);
  await page.goBack();
  await expect(versionTable).toBeVisible();
  expect(await isMarked(versionEditor), "the version view was not drawn again").toBe(false);
  await expect
    .poll(() => tableState(versionTable), { message: "the earlier version's view, drawn again" })
    .toEqual(past.state);
  await expectWidths(versionTable, past.widths, "the earlier version's widths, drawn again");

  // A priority's description, whose editor mints its block ids at each build too.
  const priority = await createPriority({
    description: wideTable,
    owner: "alice",
    title: "Release check priority",
  });
  await page.goto(`/priorities/${priority.id}`);
  const description = page.getByRole("textbox", { exact: true, name: "Description" });
  const descriptionTable = description.locator("table");
  const described = await makeTableState(page, descriptionTable, "the priority's description");
  await markElement(description);
  await openFromSidebar(page, "Inbox");
  await expect(description, "the Inbox draws the priority's description").toHaveCount(0);
  await page.goBack();
  await expect(descriptionTable).toBeVisible();
  expect(await isMarked(description), "the description was not drawn again").toBe(false);
  await expect
    .poll(() => tableState(descriptionTable), { message: "the description's view, drawn again" })
    .toEqual(described.state);
  await expectWidths(descriptionTable, described.widths, "the description's widths, drawn again");
});

// SLOW(>=2s): a live agent turn widened, sorted, filtered and searched while it streams, then
// painted again by two more frames of its stream, the last one ending it.
test("keeps its state while an agent's turn streams", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize(DESKTOP);
  const { wideTable } = await seedTableSpecAndComment();
  await setLiveSessions([referenceSession]);
  /** Frame `seq` of the session's one turn, which holds the seeded table and then `words`. */
  const turnFrame = (seq: number, words: string, streaming: boolean) => ({
    kind: "message",
    message: {
      at: 1_000,
      id: "a-turn-that-holds-a-table",
      parts: [{ text: `${wideTable}\n\n${words}`, type: "text" }],
      role: "assistant",
      streaming,
    },
    seq,
    v: 1,
  });
  // The replay the page asks for as it opens the live view: a frame published before that
  // reaches nobody.
  await publishAgentStreamFrame(
    SESSION_ID,
    { frames: [turnFrame(1, "The turn starts.", true)], session_id: SESSION_ID, v: 1 },
    "replay"
  );
  await page.goto(`/agents/${SESSION_ID}/live`);
  const turn = frontLiveView(page).getByTestId("agent-message-assistant");
  await expect(turn).toHaveCount(1);
  const turnTable = turn.locator(POST_TABLE);
  const streamed = await makeTableState(page, turnTable, "the streamed turn");
  for (const [seq, words, streaming] of [
    [2, "The turn goes on.", true],
    [3, "The turn ends here.", false],
  ] as const) {
    await publishAgentStreamFrame(SESSION_ID, turnFrame(seq, words, streaming));
    await expect(turn, `frame ${seq} did not paint the turn again`).toContainText(words);
    await expect
      .poll(() => tableState(turnTable), { message: `the turn's view after frame ${seq}` })
      .toEqual(streamed.state);
    await expectWidths(turnTable, streamed.widths, `the turn's widths after frame ${seq}`);
  }
});

// SLOW(>=2s): a table in the words of a row of the new issue page widened, sorted, filtered and
// searched, the row's editor opened and left, the table of another row of the same document read
// beside it in both, and a reload.
test("keeps its state between a row's words and its editor, apart from another row's", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const { wideTable } = await seedTableSpecAndComment();
  const notes = ["first-table-note", "second-table-note"] as const;
  // `force`: its spec holds the same table as the issue above, which Dispatch would refuse as a
  // likely duplicate.
  const outlineIssue = await createIssue({
    force: true,
    project: "CORE",
    spec: [
      "The release checks.",
      "",
      ':::callout{#summary kind="note"}',
      "Checks for the release.",
      ":::",
      "",
      ...notes.flatMap((note) => [
        `:::callout{#${note} kind="note"}`,
        "The table lists each check.",
        "",
        wideTable,
        ":::",
        "",
      ]),
    ].join("\n"),
    title: "Two notes that each hold the seeded table",
  });
  const reader = await asUser(browser, READER, { viewport: DESKTOP });
  try {
    await withIssuePage(reader, READER);
    const outline = await reader.newPage();
    await openOutline(outline, outlineIssue.key);
    const first = blockNode("spec", notes[0]);
    const second = blockNode("spec", notes[1]);
    const words = rowWords(nodeRow(outline, first)).locator("table");
    const otherWords = rowWords(nodeRow(outline, second)).locator("table");
    await expect(otherWords, "the other row draws its table").toHaveCount(1);
    const otherStart = await settledValue("the other row's start widths", () =>
      headerWidths(otherWords)
    );

    // In the first row's words: a width, a sort, and Search and filter open with one filter on
    // and a search typed. The other row's table keeps its own view.
    let row = await focusRow(outline, first);
    await expect(words, "the row draws its table").toHaveCount(1);
    const made = await makeTableState(outline, words, "the row's words");
    await expect
      .poll(() => tableState(otherWords), { message: "the other row's words" })
      .toEqual(START_STATE);
    await expectWidths(otherWords, otherStart, "the other row's widths");

    // The row's editor, which holds the whole document: the row's table there is under the view
    // its words made, and the other row's under its own.
    row = await focusRow(outline, first);
    await outline.keyboard.press("Enter");
    const editor = row.locator('[data-editor-box] [contenteditable="true"]');
    await expect(editor).toBeFocused();
    const edited = editor.locator(`[data-block-id="${notes[0]}"] table`);
    await expect(edited, "the row's editor draws the row's table").toHaveCount(1);
    await expect
      .poll(() => tableState(edited), { message: "the row's view in its editor" })
      .toEqual(made.state);
    await expectWidths(edited, made.widths, "the row's widths in its editor");
    await expect
      .poll(() => tableState(editor.locator(`[data-block-id="${notes[1]}"] table`)), {
        message: "the other row's table in the row's editor",
      })
      .toEqual(START_STATE);

    // Out of the editor: the row's words draw the table under the same view again.
    await outline.keyboard.press("Escape");
    await expect(row).toBeFocused();
    await expect(editor, "Escape left the row's editor open").toHaveCount(0);
    await expect
      .poll(() => tableState(words), { message: "the row's view after its editor" })
      .toEqual(made.state);
    await expectWidths(words, made.widths, "the row's widths after its editor");

    // A reload gives the start state.
    await outline.reload();
    await expect
      .poll(() => tableState(words), { message: "the row's words after a reload" })
      .toEqual(START_STATE);
    await expectWidths(words, made.start, "the row's widths after a reload");
  } finally {
    await reader.close();
  }
});
