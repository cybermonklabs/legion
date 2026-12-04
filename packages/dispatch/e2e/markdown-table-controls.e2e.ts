/** Real browser table frame controls over server-stored documents, comments, asks, handoffs,
 *  priorities, live agent turns, and Yjs rooms: proves column resize, sort, search and filter
 *  leave stored Markdown, versions and other readers unchanged. */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { CONTROL } from "../web/src/components/control-names";
import { getArtifact, getArtifactText } from "./api";
import { runDispatch } from "./dispatch-cli";
import { control } from "./filters";
import { visitTablePlaces } from "./markdown-table-places";
import {
  CAP_EM,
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
  SEEDED_HEADERS,
  SEEDED_ROW_COUNT,
  seededCodeOf,
  seededMixedOf,
  seededReferenceKeyOf,
  seededTeamOf,
  seedTableSpecAndComment,
} from "./markdown-table-seed";
import { isPhone, READING_PANE_WIDTH } from "./reading-pane";
import { expectIssueReference } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { touchDrag } from "./touch";
import { asUser } from "./users";

declare global {
  interface Window {
    __heldPointerMoves?: number;
  }
}

const COLUMN_STEP = 24;

type DragMode = "mouse" | "pen" | "touch";

/** Reads trimmed visible text of column `colIndex` across every visible body row of `table`.
 *  Uses the projected tbody when active in an editor, otherwise the content tbody's body rows. */
function visibleColumnValues(table: Locator, colIndex: number): Promise<string[]> {
  return table.evaluate((element, index) => {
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
    return rows.map((row) => {
      const cell = row.cells[index];
      if (cell === undefined) return "";
      const clone = cell.cloneNode(true) as HTMLElement;
      for (const hidden of clone.querySelectorAll(".dispatch-reference-text")) hidden.remove();
      return (clone.textContent ?? "").replace(/\s+/gu, " ").trim();
    });
  }, colIndex);
}

/** Reads the canonical issue key (e.g. `CORE-1`) referenced in column `colIndex` across visible
 *  body rows, handling both bare references (`data-dispatch-href`) and worded Dispatch links. */
function visibleReferenceKeys(table: Locator, colIndex: number): Promise<string[]> {
  return table.evaluate((element, index) => {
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
    return rows.map((row) => {
      const cell = row.cells[index];
      if (cell === undefined) return "";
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
  }, colIndex);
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
function firstBodyCellLines(table: Locator, colIndex: number): Promise<number> {
  return table.evaluate((element, index) => {
    const projected = element.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
    const useProjected = projected !== null && !projected.hidden;
    const candidates = useProjected
      ? [...projected.querySelectorAll<HTMLTableRowElement>(":scope > tr")]
      : [
          ...element.querySelectorAll<HTMLTableRowElement>(
            "tbody[data-markdown-table-content] > tr:not(:first-child)"
          ),
        ];
    const row = candidates.find(
      (candidate) => !candidate.hidden && getComputedStyle(candidate).display !== "none"
    );
    const paragraph = row?.cells[index]?.querySelector(":scope > p");
    if (paragraph === null || paragraph === undefined) {
      throw new Error(`body cell at column ${index} has no paragraph`);
    }
    const range = document.createRange();
    range.selectNodeContents(paragraph);
    return new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size;
  }, colIndex);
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
  let box = await handle.boundingBox();
  if (box === null) throw new Error(`resize edge for column ${colIndex} is not visible`);
  const viewport = page.viewportSize();
  if (deltaX > 0 && viewport !== null && box.x + box.width / 2 + deltaX > viewport.width - 12) {
    const shift = box.x + box.width / 2 + deltaX - (viewport.width - 24);
    await table.evaluate((element, amount) => {
      const scrollBox = element.closest("[data-markdown-table-scroll]");
      if (scrollBox instanceof HTMLElement) scrollBox.scrollLeft += amount;
    }, shift);
    box = await handle.boundingBox();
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
  const markdown = (await getArtifactText(artifactId)).markdown;
  const versions = (await getArtifact(artifactId)).versions ?? [];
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

/** Runs Verification k-places's five reads on one place's 4-column, 6-body-row table: frame bar
 *  and scroll box, 24em long column cap, sort, search, and 80 px edge drag. Every failure names
 *  `place`. */
async function expectFramedPlace(place: string, table: Locator): Promise<void> {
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

  // 1. Long column capped at 24em plus its padding and borders.
  const capRead = await table.evaluate(async (element, capEm) => {
    await document.fonts.ready;
    const header = element.querySelector("th:nth-child(2)");
    const long = element.querySelector("td:nth-child(2) > p");
    if (header === null || long === null) throw new Error("table has no long column");
    const style = getComputedStyle(header);
    const cap = capEm * Number.parseFloat(getComputedStyle(long).fontSize);
    return {
      actual: header.getBoundingClientRect().width,
      expected:
        cap +
        Number.parseFloat(style.paddingLeft) +
        Number.parseFloat(style.paddingRight) +
        Number.parseFloat(style.borderLeftWidth) +
        Number.parseFloat(style.borderRightWidth),
      words: long.textContent?.trim().split(/\s+/u).length,
    };
  }, CAP_EM);
  expect(capRead.words, `${place}: long cell holds 60 words`).toBe(60);
  expectPixels(capRead.actual, capRead.expected, `${place}: long column is 24em + padding`);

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
  await visitTablePlaces(
    browser,
    page,
    testInfo.project.name,
    "editors",
    controlPlaceTable,
    expectFramedPlace
  );
});

// SLOW(>=2s): seeds real records and drives sort, search and drag across all six post surfaces.
test("each place draws the frame: posts", async ({ browser, page }, testInfo) => {
  await page.setViewportSize({ ...DESKTOP, width: READING_PANE_WIDTH });
  await visitTablePlaces(
    browser,
    page,
    testInfo.project.name,
    "control-posts",
    controlPlaceTable,
    expectFramedPlace
  );
});

/** Runs the drag-resize assertions on one table (spec or comment), including mouse/touch, pen on
 *  desktop, 3em floor with text wrap, untouched sibling columns, optional peer isolation, and
 *  reload reset. */
async function expectDragResize(
  page: Page,
  table: Locator,
  place: string,
  options?: {
    readonly peerTable?: Locator;
    readonly peerStartWidths?: readonly number[];
    readonly reopenAfterReload?: () => Promise<Locator>;
  }
): Promise<void> {
  const phone = isPhone(page);
  const primaryMode: DragMode = phone ? "touch" : "mouse";
  await expect(table, `${place}: table is visible`).toBeVisible();
  const startWidths = await headerWidths(table);
  const floor = await columnFloor(table, 1);
  expect(startWidths[1], `${place}: second column starts wider than 3em floor`).toBeGreaterThan(
    floor + COLUMN_STEP
  );

  // Drag 80 px right -> 80 px wider (2 px); sibling columns and peer reader stay unchanged.
  await dragResizeEdge(page, table, 1, 80, primaryMode);
  const wider = await headerWidths(table);
  expectPixels(wider[1], startWidths[1] + 80, `${place} (${primaryMode}): +80px drag`);
  for (let col = 0; col < startWidths.length; col += 1) {
    if (col === 1) continue;
    expectPixels(wider[col], startWidths[col], `${place} (+80px): sibling column ${col} unchanged`);
  }
  if (options?.peerTable !== undefined && options.peerStartWidths !== undefined) {
    const peerWidths = await headerWidths(options.peerTable);
    for (let col = 0; col < options.peerStartWidths.length; col += 1) {
      expectPixels(
        peerWidths[col],
        options.peerStartWidths[col],
        `${place} (+80px): peer reader column ${col} keeps start width`
      );
    }
  }

  // Drag 1,000 px left -> 3em floor + padding, text wraps, sibling columns and peer unchanged.
  await dragResizeEdge(page, table, 1, -1_000, primaryMode);
  const narrowed = await headerWidths(table);
  expectPixels(narrowed[1], floor, `${place} (${primaryMode}): -1000px drag clamps to 3em floor`);
  expect(
    await firstBodyCellLines(table, 1),
    `${place} (${primaryMode}): text wraps inside 3em column`
  ).toBeGreaterThan(1);
  for (let col = 0; col < startWidths.length; col += 1) {
    if (col === 1) continue;
    expectPixels(
      narrowed[col],
      startWidths[col],
      `${place} (-1000px): sibling column ${col} unchanged`
    );
  }
  if (options?.peerTable !== undefined && options.peerStartWidths !== undefined) {
    const peerWidths = await headerWidths(options.peerTable);
    for (let col = 0; col < options.peerStartWidths.length; col += 1) {
      expectPixels(
        peerWidths[col],
        options.peerStartWidths[col],
        `${place} (-1000px): peer reader column ${col} keeps start width`
      );
    }
  }

  // On desktop Chromium, also verify CDP pen input (`pointerType: "pen"`).
  if (!phone) {
    await dragResizeEdge(page, table, 1, 80, "pen");
    const penWider = await headerWidths(table);
    expectPixels(penWider[1], narrowed[1] + 80, `${place} (pen): +80px drag`);
    for (let col = 0; col < startWidths.length; col += 1) {
      if (col === 1) continue;
      expectPixels(
        penWider[col],
        startWidths[col],
        `${place} (pen): sibling column ${col} unchanged`
      );
    }
  }

  // Reload restores start widths.
  await page.reload();
  const reloaded =
    options?.reopenAfterReload === undefined ? table : await options.reopenAfterReload();
  await expect(reloaded, `${place}: table redraws after reload`).toBeVisible();
  const afterReload = await headerWidths(reloaded);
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
  const { comment, issue } = await seedTableSpecAndComment();
  const before = await snapshotDocument(
    issue.primary_artifact_id,
    issue.key,
    testInfo.project.name === "chromium"
  );

  const bob = await asUser(browser, "bob", { viewport: DESKTOP });
  try {
    const bobPage = await bob.newPage();
    const bobTable = (await openSpecTables(bobPage, issue.key)).first();
    const bobStartWidths = await headerWidths(bobTable);

    const specTable = (await openSpecTables(page, issue.key)).first();
    await expectDragResize(page, specTable, "spec", {
      peerStartWidths: bobStartWidths,
      peerTable: bobTable,
    });

    const commentTable = await openCommentTable(page, issue.key, comment.id);
    await expectDragResize(page, commentTable, "comment", {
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
 *  the keyboard alone (Tab, Enter, arrow keys) on one table. */
async function expectMenuResize(page: Page, table: Locator, place: string): Promise<void> {
  await expect(table, `${place}: table is visible`).toBeVisible();
  const frame = frameOf(table);
  const startWidths = await headerWidths(table);
  const startWidth = startWidths[1];
  const floor = await columnFloor(table, 1);

  const columnsTrigger = frame.getByRole("button", { exact: true, name: "Columns" });
  await columnsTrigger.click();
  const dialog = page.getByRole("dialog", { name: "Columns" });
  await expect(dialog, `${place}: Columns menu opens`).toBeVisible();

  const narrower = dialog.getByRole("button", { exact: true, name: "Make Stage narrower" });
  const wider = dialog.getByRole("button", { exact: true, name: "Make Stage wider" });
  const reset = dialog.getByRole("button", { exact: true, name: "Stage default width" });

  // Narrower gives 24 px less.
  await narrower.click();
  expectPixels(
    (await headerWidths(table))[1],
    startWidth - COLUMN_STEP,
    `${place}: Narrower -24px`
  );

  // Wider gives 24 px more (back to start), then once more (+24 from start) so Default resets it.
  await wider.click();
  expectPixels((await headerWidths(table))[1], startWidth, `${place}: Wider +24px`);
  await wider.click();
  expectPixels((await headerWidths(table))[1], startWidth + COLUMN_STEP, `${place}: Wider +48px`);

  // Default width restores start width.
  await reset.click();
  expectPixels(
    (await headerWidths(table))[1],
    startWidth,
    `${place}: Default restores start width`
  );

  // Narrower pressed until the width stops changing gives 3em plus its padding.
  const stepsToFloor = Math.ceil((startWidth - floor) / COLUMN_STEP);
  for (let step = 0; step < stepsToFloor; step += 1) {
    await narrower.click();
  }
  expectPixels((await headerWidths(table))[1], floor, `${place}: Narrower stops at 3em floor`);
  await expect(narrower, `${place}: Narrower is held at 3em floor`).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  // Pressing once more at the floor (held via aria-disabled) changes nothing.
  await narrower.click({ force: true });
  expectPixels((await headerWidths(table))[1], floor, `${place}: extra Narrower click holds 3em`);

  // Restore start width and close the menu.
  await reset.click();
  expectPixels((await headerWidths(table))[1], startWidth, `${place}: reset before keyboard pass`);
  await page.keyboard.press("Escape");
  await expect(dialog, `${place}: Columns menu closes`).toHaveCount(0);

  // Keyboard alone (Tab, Enter, and arrow keys): move focus before the table, Tab to Columns,
  // open the menu with Enter, navigate with arrows, and widen Stage with Enter.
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
  // Focus starts on row 0 ("Make Recommendation narrower"). ArrowDown moves to row 1 ("Make Stage
  // narrower"), ArrowRight moves to "Make Stage wider", and Enter widens Stage by 24 px.
  await page.keyboard.press("ArrowDown");
  await expect(narrower, `${place}: ArrowDown moves to Stage narrower`).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(wider, `${place}: ArrowRight moves to Stage wider`).toBeFocused();
  await page.keyboard.press("Enter");
  expectPixels(
    (await headerWidths(table))[1],
    startWidth + COLUMN_STEP,
    `${place}: keyboard Enter widens Stage by 24 px`
  );
  await page.keyboard.press("Escape");
}

// SLOW(>=2s): exercises click-only and keyboard-only Columns menu width controls on spec and comment.
test("resize from Columns without a drag @phone", async ({ page }) => {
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

  const { comment, issue } = await seedTableSpecAndComment({
    beforeTable: "[Before table](https://example.com)",
  });

  const specTable = (await openSpecTables(page, issue.key)).first();
  await expectMenuResize(page, specTable, "spec");

  const commentTable = await openCommentTable(page, issue.key, comment.id);
  await expectMenuResize(page, commentTable, "comment");

  const heldMoves = await page.evaluate(() => window.__heldPointerMoves ?? 0);
  expect(heldMoves, "no pointer move with a button held occurred during menu resizing").toBe(0);
});

/** Runs all Verification k-sort checks on one table (spec or comment): mixed natural order + empty
 *  last + tie stability, reference sort stability across 5 s after title resolution, single-column
 *  replacement, header first, `aria-sort` + `columnheader` role, and sort chip clearing. */
async function expectTableSort(
  page: Page,
  table: Locator,
  refs: readonly [
    { readonly key: string; readonly status: "triage"; readonly title: string },
    { readonly key: string; readonly status: "triage"; readonly title: string },
    { readonly key: string; readonly status: "triage"; readonly title: string },
  ],
  place: string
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

  // 3rd press -> document order, aria-sort absent, chip gone.
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed aria-sort cleared`).not.toHaveAttribute("aria-sort");
  await expectHeaderFirst(table, SEEDED_HEADERS.length, `${place} (Mixed cleared)`);
  expect(await visibleColumnValues(table, 6), `${place}: Mixed restored to doc order`).toEqual(
    docMixed
  );
  await expect(control(frame, CONTROL.chip), `${place}: sort chip gone`).toHaveCount(0);

  // Sort by Reference column: orders by issue keys (including the worded Dispatch link), and stays
  // identical 5 s later once reference names have drawn.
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
  const orderBeforeWait = await visibleReferenceKeys(table, 7);
  expect(orderBeforeWait, `${place}: Reference sorted by canonical issue keys`).toEqual(
    expectedRefAsc
  );
  // Wait for each of the three bare issue references to draw its resolved status mark and title.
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
  // Verification k-sort requires re-reading the sorted order 5 s later once reference names have
  // drawn, proving late title resolution never re-sorts the rows by drawn titles.
  await page.waitForTimeout(5_000);
  expect(
    await visibleReferenceKeys(table, 7),
    `${place}: Reference order unchanged 5 s later`
  ).toEqual(orderBeforeWait);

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
}

// SLOW(>=2s): tests full sort cycles, 5 s reference stability, and chip clearing in spec and comment.
// @webkit @firefox: WebKit and Firefox must expose `columnheader` with matching `aria-sort` states
// and keep natural collator ordering on projected editor and post tables.
test("sort cycles, stays stable and clears @phone @webkit @firefox", async ({ page }) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue, refs } = await seedTableSpecAndComment();
  const before = await snapshotDocument(issue.primary_artifact_id, issue.key, false);

  const specTable = (await openSpecTables(page, issue.key)).first();
  await expectTableSort(page, specTable, refs, "spec");

  const commentTable = await openCommentTable(page, issue.key, comment.id);
  await expectTableSort(page, commentTable, refs, "comment");

  const after = await snapshotDocument(issue.primary_artifact_id, issue.key, false);
  expect(after.markdown, "stored Markdown unchanged after sorts").toBe(before.markdown);
  expect(after.versions, "artifact versions unchanged after sorts").toEqual(before.versions);
});

/** Runs all Verification k-search-filter checks on one table (spec or comment): initial closed
 *  state, shared `data-control` markers, two-word uppercase cross-cell search, 3-value list filter
 *  counts + option search + selection under search + chip removal, 25-value text filter, counts,
 *  Clear, and Close. */
async function expectSearchAndFilter(page: Page, table: Locator, place: string): Promise<void> {
  await expect(table, `${place}: table is visible`).toBeVisible();
  const frame = frameOf(table);
  const bar = frame.locator("[data-markdown-table-bar]");
  const docCodes = Array.from({ length: SEEDED_ROW_COUNT }, (_, row) => seededCodeOf(row));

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

  // Type two words in capitals that appear together in 3 rows (in different cells) -> 3 rows show.
  const searchBox = frame.getByRole("searchbox", { name: "Search this table" });
  await searchBox.fill("COBALT LANTERN");
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: uppercase AND search keeps 3 rows`,
    })
    .toEqual(["delta-3", "delta-5", "delta-11"]);
  await expect(bar, `${place}: count after search`).toContainText("3 of 30 rows");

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

  // Open the 25-value column (Code) filter -> text box (not list), narrows rows by substring.
  const codeFilter = frame.getByRole("button", { exact: true, name: "Filter Code" });
  await codeFilter.scrollIntoViewIfNeeded();
  await codeFilter.click();
  await expect(
    page.getByRole("listbox", { name: "Code options" }),
    `${place}: 25-value column draws no list filter`
  ).toHaveCount(0);
  const codeInput = page.getByRole("textbox", { name: "Filter Code" });
  await expect(codeInput, `${place}: 25-value column draws text filter`).toBeVisible();
  await codeInput.fill("delta-5");
  await page.keyboard.press("Escape");
  await expect
    .poll(() => visibleColumnValues(table, 9), {
      message: `${place}: Code text filter keeps matching row`,
    })
    .toEqual(["delta-5"]);
  await expect(bar, `${place}: count after Code text filter`).toContainText("1 of 30 rows");
  await expect(
    frame.getByRole("button", { name: "Remove Code: delta-5 filter" }),
    `${place}: Code filter chip`
  ).toHaveAttribute("data-control", CONTROL.chip);

  // Also turn on a sort so Clear proves it removes search, filters, and sort together.
  const mixedHeader = frame.getByRole("columnheader", { name: /^Mixed\b/ });
  const mixedSort = frame.getByRole("button", { name: "Sort by Mixed" });
  await mixedSort.scrollIntoViewIfNeeded();
  await mixedSort.click();
  await expect(mixedHeader, `${place}: Mixed sorted before Clear`).toHaveAttribute(
    "aria-sort",
    "ascending"
  );

  // Clear removes search, filters, and sort; all 30 rows show in document order.
  await frame.getByRole("button", { exact: true, name: "Clear" }).click();
  await expect(searchBox, `${place}: search cleared`).toHaveValue("");
  await expect(control(frame, CONTROL.chip), `${place}: all chips cleared`).toHaveCount(0);
  await expect(mixedHeader, `${place}: sort cleared`).not.toHaveAttribute("aria-sort");
  await expect
    .poll(() => visibleColumnValues(table, 9), { message: `${place}: all 30 rows restored` })
    .toEqual(docCodes);
  await expect(bar, `${place}: count back to 30 of 30`).toContainText("30 of 30 rows");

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
}

// SLOW(>=2s): exercises Search and filter, list and text column filters, chips, Clear and Close
// across both a spec and a comment.
test("search and filter values and counts @phone", async ({ page }) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedTableSpecAndComment();

  const specTable = (await openSpecTables(page, issue.key)).first();
  await expectSearchAndFilter(page, specTable, "spec");

  const commentTable = await openCommentTable(page, issue.key, comment.id);
  await expectSearchAndFilter(page, commentTable, "comment");
});
