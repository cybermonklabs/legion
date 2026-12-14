/** @stack real
 * The shell's resize row reads a whole page load of a real issue, whose shell and review margin
 * are drawn from what the server answers for that issue, which a recording does not replay. It
 * reads that load on every frame of two resizes across 1280 px.
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { CONTROL } from "../web/src/components/control-names";

import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  uploadIssueFile,
} from "./api";
import { openTimeline, shownTimeRange } from "./delivery-chart";
import { seedDeliveryFixture } from "./delivery-seed";
import { expectTargets, pressTarget } from "./drag-guard";
import { documentEditor, openSpec } from "./editor";
import { control, controlRow } from "./filters";
import { nextFrames } from "./frames";
import { inboxRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { gotoIssue, marginShell } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { seedPriorities } from "./priorities-seed";
import { type CDPSession, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** What one animation frame laid out, as the resize row below reads it. */
interface ResizeFrame {
  innerWidth: number;
  /** `<main>`'s width. */
  main: number;
  /** The margin's own box, the sheet the compact layout lays over the page or the column the
   *  desktop one lays beside it; null in a frame that draws no margin at all. */
  margin: { left: number; right: number; width: number } | null;
  scrollWidth: number;
}

declare global {
  interface Window {
    /** The resize row's reading of the page as it is laid out at this moment. */
    __readResizeFrame?: () => ResizeFrame;
    /** Every animation frame the resize row has recorded, while `__resizeRecording` holds. */
    __resizeFrames?: ResizeFrame[];
    __resizeRecording?: boolean;
  }
}

/** Waits until the page shows the layout `side` of 1280 px draws, by the controls only that
 *  layout's render puts there, and then two frames more, so what is read next is the settled
 *  page rather than the frame the render landed in. */
async function settledAt(page: Page, side: "compact" | "desktop"): Promise<void> {
  if (side === "desktop") {
    await expect(
      page.getByRole("complementary", { exact: true, name: "Review margin" })
    ).toBeVisible();
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" })
    ).toBeVisible();
  } else {
    await expect(page.getByRole("button", { name: /^Open review panel/ })).toBeVisible();
    await expect(page.getByRole("button", { exact: true, name: "Open navigation" })).toBeVisible();
  }
  await nextFrames(page);
}

// The browser applies the shell's `xl:` classes in the frame the window crosses 1280 px, and
// `isCompactViewport` follows a task or two later, so a frame or two can draw a layout the page
// never settles at, which a reading of the settled page never sees. So this row records every
// animation frame, from before the first resize to after the page settled from the last, and
// holds each one to the layout the page settles at for that frame's width: `<main>` as wide, the
// margin's box where it settles and inside the viewport, and nothing wider than the viewport.
// SLOW(>=2s): a whole page load, then two resizes, each read on every frame until it settles.
test("the resize row that crosses 1280 px in both directions and reads every animation frame: no frame draws the compact margin inside the desktop shell, and main keeps its width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this issue.",
    title: "A margin route",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${issue.key}`);
    await settledAt(page, "desktop");
    await page.evaluate(() => {
      window.__readResizeFrame = () => {
        const main = document.querySelector('[data-testid="main-content"]');
        const sheet = document
          .querySelector('[data-testid="margin-sheet"]')
          ?.getBoundingClientRect();
        return {
          innerWidth: window.innerWidth,
          main: main === null ? 0 : main.getBoundingClientRect().width,
          margin:
            sheet === undefined || sheet.width === 0
              ? null
              : { left: sheet.left, right: sheet.right, width: sheet.width },
          scrollWidth: document.documentElement.scrollWidth,
        };
      };
    });
    // The page as it settled, which `settledAt` has just waited for.
    const settledLayout = () =>
      page.evaluate(() => {
        const frame = window.__readResizeFrame?.();
        if (frame === undefined) throw new Error("the page's layout reading was not installed");
        return frame;
      });
    const desktop = await settledLayout();

    // From here to the end, one reading in every animation frame the page draws.
    await page.evaluate(() => {
      const frames: ResizeFrame[] = [];
      window.__resizeFrames = frames;
      window.__resizeRecording = true;
      const record = () => {
        const frame = window.__readResizeFrame?.();
        if (frame !== undefined) frames.push(frame);
        if (window.__resizeRecording) requestAnimationFrame(record);
      };
      requestAnimationFrame(record);
    });
    await page.setViewportSize({ height: 900, width: 1279 });
    await settledAt(page, "compact");
    const compact = await settledLayout();
    await page.setViewportSize({ height: 900, width: 1440 });
    await settledAt(page, "desktop");
    const frames = await page.evaluate(() => {
      window.__resizeRecording = false;
      return window.__resizeFrames ?? [];
    });

    expect(desktop.margin, "the settled desktop page draws its margin").not.toBeNull();
    expect(compact.margin, "the settled compact page draws its margin").not.toBeNull();
    // Every frame is at one of the two widths the row set, and both are read: a clause about
    // every frame is true of none at all.
    expect(frames.filter((frame) => frame.innerWidth === 1279).length).toBeGreaterThan(0);
    expect(frames.filter((frame) => frame.innerWidth === 1440).length).toBeGreaterThan(0);
    expect(
      frames.filter((frame) => frame.innerWidth !== 1279 && frame.innerWidth !== 1440)
    ).toEqual([]);
    const squeezed = frames
      .map((frame, index) => ({ frame, index }))
      .filter(({ frame }) => {
        const settled = frame.innerWidth === 1440 ? desktop : compact;
        return (
          frame.scrollWidth > frame.innerWidth ||
          Math.abs(frame.main - settled.main) > 1 ||
          frame.margin === null ||
          settled.margin === null ||
          frame.margin.left < 0 ||
          frame.margin.right > frame.innerWidth ||
          Math.abs(frame.margin.left - settled.margin.left) > 1 ||
          Math.abs(frame.margin.width - settled.margin.width) > 1
        );
      });
    expect(
      squeezed,
      `of ${frames.length} frames, these drew a layout other than the one the page settles at ` +
        `for their width (settled: ${JSON.stringify({ compact, desktop })}): the compact margin ` +
        "inside the desktop shell, or the desktop margin over the compact one"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

/**
 * Loads a page afresh at `width` px with a `font` px default font, and waits until `<main>` is
 * drawn at that font: the page is drawn at the size the row says it reads, so a 16 px reading
 * cannot pass for this one. Chromium's `Page.setFontSizes` sets the reader's default font, so a
 * row that loads with it runs in Chromium. `at` names the load in the row's messages.
 */
async function loadAtFont(
  page: Page,
  cdp: CDPSession,
  font: number,
  width: number,
  open: () => Promise<unknown> = () => page.goto("/")
): Promise<{ at: string; main: Locator }> {
  const at = `at ${width} px with a ${font} px default font`;
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: font } });
  await page.setViewportSize({ height: 900, width });
  await open();
  const main = page.getByTestId("main-content");
  await expect(main, `${at}: main`).toBeVisible();
  await expect
    .poll(() => page.evaluate(() => getComputedStyle(document.documentElement).fontSize), {
      message: `${at}: the root's font size`,
    })
    .toBe(`${font}px`);
  return { at, main };
}

// The shell's two halves read one breakpoint whatever the reader's default font size. The `xl:`
// classes that place the sidebar, its rail and the compact bar compile to
// `@media (width >= 80rem)`, and a media query's rem is the browser's default font size; the
// compact bar with its Menu is drawn while `COMPACT_VIEWPORT_QUERY` holds
// (`web/src/features/shell/useDialog.ts`). Were that query written in pixels, a reader at a
// 20 px default font would meet neither the sidebar nor the Menu from 1280 to 1599 px, and one at
// 12 px neither from 960 to 1279 px. This row reads, at those fonts inside those bands and at the
// browser's own 16 px either side of 1280 px, that the Menu, the rail or the sidebar is drawn, on
// a fresh load held to its font size each time (`loadAtFont`).
// SLOW(>=2s): five page loads, each at its own font size and width.
test("a reader whose default font is 20 px or 12 px is drawn a way to the navigation at every width", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const cdp = await context.newCDPSession(page);
    const seen: string[] = [];
    for (const [fontSize, width] of [
      [20, 1440],
      [20, 1300],
      [12, 1100],
      [16, 1440],
      [16, 1100],
    ] as const) {
      const { at } = await loadAtFont(page, cdp, fontSize, width);
      // One read is safe: AppShell draws main and its navigation in one commit, after the font.
      const ways = await page.evaluate(() => {
        const shown = (selector: string) =>
          [...document.querySelectorAll<HTMLElement>(selector)].some(
            (element) => element.checkVisibility() && element.getBoundingClientRect().width > 0
          );
        return {
          menu: shown('button[aria-label="Open navigation"]'),
          rail: shown('aside[aria-label="Collapsed sidebar"]'),
          sidebar: shown('aside[aria-label="Navigation"]:not([aria-modal])'),
        };
      });
      if (!(ways.menu || ways.rail || ways.sidebar)) seen.push(`${at}: ${JSON.stringify(ways)}`);
    }
    expect(
      seen,
      "the widths and fonts at which neither the Menu, the rail nor the sidebar is drawn"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

/** A reader's own larger default font size, at which every `rem` is 20 px. */
const LARGE_FONT = 20;
/** Tailwind's `md` and `xl` in rem (`--breakpoint-md`, `--breakpoint-xl` in its `theme.css`):
 *  from `xl` the shell draws its sidebar beside `<main>`, and under it the compact bar with its
 *  Menu; `md` is where the pages' own `md:` classes and `MD_VIEWPORT_QUERY` switch. */
const MD = 48;
const XL = 80;

/** A box the page draws, in the page's px. */
interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** The box `locator` draws, which the row has already waited to see drawn. */
async function edgesOf(locator: Locator, what: string): Promise<Edges> {
  // One read is safe: each caller has already waited to see this box drawn.
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return { bottom: box.y + box.height, left: box.x, right: box.x + box.width, top: box.y };
}

/** Whether two boxes share more than the pixel two boxes laid side by side meet within. */
function overlap(a: Edges, b: Edges): boolean {
  return (
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
  );
}

// The row above reads widths inside each layout. This one reads a 20 px default font at the
// widths the shell's layouts switch at, where `xl` is 1600 px and `md` 960 px, one pixel under
// each and at it, with a fresh load at each. At each it holds the layout that side of `xl` draws,
// the navigation reachable in it - the sidebar beside `<main>`, or the Menu and the drawer it
// opens - and nothing the shell draws over the page: the sidebar clear of `<main>` and of the
// page's first row, the compact bar above both.
// SLOW(>=2s): four page loads at a 20 px default font, one at each width.
test("at a 20 px default font the navigation is reachable and the shell draws nothing over the page just under and at md and xl: 959, 960, 1599 and 1600 px", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const cdp = await context.newCDPSession(page);
    for (const width of [
      MD * LARGE_FONT - 1,
      MD * LARGE_FONT,
      XL * LARGE_FONT - 1,
      XL * LARGE_FONT,
    ]) {
      const { at, main } = await loadAtFont(page, cdp, LARGE_FONT, width);
      // The Inbox page's first row: its heading, which the page draws before its list arrives.
      const firstRow = page.getByRole("heading", { exact: true, level: 1, name: "Inbox" });
      await expect(firstRow).toBeVisible();
      const menu = page.getByRole("button", { exact: true, name: "Open navigation" });
      const sidebar = page.getByRole("complementary", { exact: true, name: "Navigation" });
      const rail = page.getByRole("complementary", { exact: true, name: "Collapsed sidebar" });
      if (width < XL * LARGE_FONT) {
        await expect(menu, `${at}: the compact bar's Menu`).toBeInViewport({ ratio: 1 });
        await expect(sidebar, `${at}: the sidebar beside the compact bar`).toBeHidden();
        await expect(rail, `${at}: the rail beside the compact bar`).toBeHidden();
        const bar = await edgesOf(page.locator("header").filter({ has: menu }), "the compact bar");
        expect(overlap(bar, await edgesOf(main, "main")), `${at}: the compact bar over main`).toBe(
          false
        );
        expect(
          overlap(bar, await edgesOf(firstRow, "the page's first row")),
          `${at}: the compact bar over the page's first row`
        ).toBe(false);
        await menu.click();
        const drawer = page.getByRole("dialog", { name: "Navigation" });
        await expect(
          drawer
            .getByRole("navigation", { name: "Navigation" })
            .getByRole("link", { name: "Inbox" }),
          `${at}: the drawer's navigation`
        ).toBeInViewport();
      } else {
        await expect(sidebar, `${at}: the sidebar`).toBeVisible();
        await expect(menu, `${at}: the compact bar's Menu beside the sidebar`).toBeHidden();
        await expect(
          sidebar
            .getByRole("navigation", { name: "Navigation" })
            .getByRole("link", { name: "Inbox" }),
          `${at}: the sidebar's navigation`
        ).toBeInViewport();
        const side = await edgesOf(sidebar, "the sidebar");
        expect(overlap(side, await edgesOf(main, "main")), `${at}: the sidebar over main`).toBe(
          false
        );
        expect(
          overlap(side, await edgesOf(firstRow, "the page's first row")),
          `${at}: the sidebar over the page's first row`
        ).toBe(false);
      }
    }
  } finally {
    await context.close();
  }
});

// A rem minimum is 18 px at a 12 px default font, and the 44 px floor of `styles.css` holds only
// under a coarse pointer, so each drag's single-pointer controls are read at that font with a
// mouse.
// SLOW(>=2s): the priorities and Delivery seeds and a picture upload, then nine page loads at a
// 12 px font, with the panels, the brush window and the three picture forms that draw controls.
test("every single-pointer move control is at least 24 by 24 px at a 12 px default font with a mouse", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  await seedDeliveryFixture();
  const agent = {
    actor: { id: "e2e-layout-targets", kind: "session" as const },
    as: "agent" as const,
  };
  const issue = await createIssue({
    project: "CORE",
    spec: "# Pictures\n\nIntro.",
    title: "Single-pointer targets",
  });
  const ask = await createAsk(issue.key, { question: "Are the controls large enough?" }, agent);
  const shot = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  // A markdown document's version route answers JSON, which no `<img>` draws, so it shows the
  // fallback link.
  const notes = await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" });
  expect([shot.artifact.slug, notes.artifact.slug]).toEqual(["shot-png", "notes-md"]);
  const shotRef = `dispatch://${issue.key}/artifact/shot-png@v1`;
  const notesRef = `dispatch://${issue.key}/artifact/notes-md@v1`;
  const corpus = fixture("table-cell-pipes").markdown.split("\n");
  const imageRow = corpus.find((line) => line.startsWith("| image |")) ?? "";
  expect(imageRow, "the corpus's external picture").toMatch(/!\[.*\]\(https:\/\//);
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: [
            `![shot.png](${shotRef})`,
            "Middle paragraph.",
            `![notes.md](${notesRef})`,
            "Below the pictures.",
            [corpus[0], corpus[1], imageRow].join("\n"),
            "After the table.",
          ].join("\n\n"),
          op: "insert",
        },
      ],
    },
    agent
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const cdp = await context.newCDPSession(page);

    await loadAtFont(page, cdp, 12, 1440, () => page.goto("/projects/CORE/issues"));
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "no coarse pointer, so the 44 px floor does not hold"
    ).toBe(false);
    const boardView = page.getByRole("button", { exact: true, name: "Board" });
    await pressTarget(boardView, [boardView]);
    await expect(boardView).toHaveAttribute("aria-pressed", "true");
    const showLanes = page.getByRole("button", { exact: true, name: "Show lanes" });
    await pressTarget(showLanes, [showLanes]);
    await expect(page.getByRole("button", { exact: true, name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    const move = board.locator(`[data-board-card="${seed.smoke}"] [data-board-move]`);
    await pressTarget(move, [board.locator("[data-board-move]")]);
    const movePanel = page.getByRole("dialog", { exact: true, name: `Move ${seed.smoke}` });
    await expect(movePanel).toBeVisible();
    const boardControls = [
      movePanel.getByRole("button", { name: new RegExp(`^Move ${seed.smoke} (up|down)$`) }),
      movePanel.locator("label"),
      movePanel.getByRole("button", { name: new RegExp(`^Move ${seed.smoke} (to|after) `) }),
    ];
    for (const choice of ["P0", "Needs review"]) {
      // A `has` locator is read inside the label, so it names the radio from the page down.
      const label = movePanel
        .locator("label")
        .filter({ has: page.getByRole("radio", { exact: true, name: choice }) });
      await pressTarget(label, boardControls);
      await expect(movePanel.getByRole("radio", { exact: true, name: choice })).toBeChecked();
    }
    await expectTargets(...boardControls);

    await loadAtFont(page, cdp, 12, 1440, () => page.goto("/priorities"));
    const priorityMoves = page
      .getByRole("table", { exact: true, name: "Priorities table" })
      .getByRole("button", { name: /^Move #\d+ .+ (up|down)$/ });
    await expect(priorityMoves).toHaveCount(6);
    await expectTargets(priorityMoves);
    const columns = control(controlRow(page.getByTestId("main-content")), CONTROL.columnsMenu);
    const columnsPanel = page.getByRole("dialog", { exact: true, name: "Columns" });
    const columnControls = [
      columnsPanel.getByRole("button", { name: /^Move .+ (left|right)$/ }),
      columnsPanel.getByRole("button", { name: /^Make .+ (narrower|wider)$/ }),
      columnsPanel.getByRole("button", { name: / default width$/ }),
    ];
    await pressTarget(columns, [columns]);
    await expect(columnsPanel).toBeVisible();
    await expectTargets(...columnControls);

    await loadAtFont(page, cdp, 12, 1440, () => page.goto("/projects/CORE/issues"));
    const listView = page.getByRole("button", { exact: true, name: "List" });
    await pressTarget(listView, [listView]);
    await expect(listView).toHaveAttribute("aria-pressed", "true");
    await expect(
      page.getByRole("table", { exact: true, name: "Project issues table" })
    ).toBeVisible();
    await pressTarget(columns, [columns]);
    await expect(columnsPanel).toBeVisible();
    await expectTargets(...columnControls);

    await loadAtFont(page, cdp, 12, 1440, () => page.goto(inboxAt(ask.id)));
    await expect(inboxRow(page, ask.id)).toHaveAttribute("data-inbox-selected", "true");
    await expect(page.getByTestId("inbox-pane-divider")).toBeVisible();
    await expectTargets(
      page.getByRole("button", { exact: true, name: "Make the reading pane narrower" }),
      page.getByRole("button", { exact: true, name: "Make the reading pane wider" })
    );

    await loadAtFont(page, cdp, 12, 390, () => page.goto(`/issues/${issue.key}`));
    const sheet = page.getByTestId("margin-sheet");
    const openSheet = sheet.getByRole("button", {
      exact: true,
      name: "Open review panel (1 open ask)",
    });
    const closeSheet = sheet.getByRole("button", {
      exact: true,
      name: "Close review panel (1 open ask)",
    });
    await pressTarget(openSheet, [openSheet]);
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await pressTarget(closeSheet, [closeSheet]);
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    await expectTargets(openSheet);

    await loadAtFont(page, cdp, 12, 1440, () => page.goto(`/issues/${issue.key}`));
    await expect(
      page
        .getByTestId("desktop-margin-shell")
        .getByRole("separator", { exact: true, name: "Resize margin" })
    ).toBeVisible();
    await expectTargets(
      page.getByRole("button", { exact: true, name: "Make the margin narrower" }),
      page.getByRole("button", { exact: true, name: "Make the margin wider" })
    );

    await loadAtFont(page, cdp, 12, 1440, () => openTimeline(page));
    const zoomIn = page.getByRole("button", { exact: true, name: "Zoom in on the timeline" });
    const brush = page.getByRole("button", {
      exact: true,
      name: "Set the brush window to the shown range",
    });
    const timeline = [
      zoomIn,
      page.getByRole("button", { exact: true, name: "Zoom out of the timeline" }),
      page.getByRole("button", { exact: true, name: "Show earlier on the timeline" }),
      page.getByRole("button", { exact: true, name: "Show later on the timeline" }),
      brush,
    ];
    // A brush of a zoomed range, so the address gains a brush window and its clear control.
    const zoomed = {
      end: Date.parse("2024-06-01T18:00:00Z"),
      start: Date.parse("2024-06-01T06:00:00Z"),
    };
    await pressTarget(zoomIn, timeline);
    await expect.poll(() => shownTimeRange(page)).toEqual(zoomed);
    await pressTarget(brush, timeline);
    const clear = page.getByRole("button", { exact: true, name: "clear brush window" });
    await pressTarget(clear, [...timeline, clear]);
    await expect(clear).toHaveCount(0);
    await expectTargets(...timeline);

    await loadAtFont(page, cdp, 12, 1440, () => openSpec(page, issue.key, "After the table."));
    const editor = documentEditor(page);
    const shotPicture = editor.locator(`[data-dispatch-doc-picture="${shotRef}"]`);
    const notesPicture = editor.locator(`[data-dispatch-doc-picture="${notesRef}"]`);
    const externalPicture = editor.locator("[data-dispatch-doc-picture-external]");
    await expect(shotPicture.getByRole("img", { name: "shot.png" })).toBeVisible();
    // A versioned picture draws a lazy `img` first and turns into its link once that fails to
    // load, so it is scrolled to and its link waited for.
    await notesPicture.scrollIntoViewIfNeeded();
    await expect(
      notesPicture.getByRole("link", { exact: true, name: `${issue.key} notes-md` })
    ).toBeVisible();
    await expect(externalPicture).toHaveCount(1);
    for (const picture of [shotPicture, notesPicture, externalPicture]) {
      await expectTargets(
        picture.getByRole("button", { name: /^Move picture .+ up$/ }),
        picture.getByRole("button", { name: /^Move picture .+ down$/ })
      );
    }

    // Details is the new issue page's drawer, while the margin column above is the old page's.
    await withIssuePage(context, "alice");
    await loadAtFont(page, cdp, 12, 1440, () => gotoIssue(page, `/issues/${issue.key}`));
    const drawer = marginShell(page);
    await expect(drawer).toHaveCount(1);
    await expect(drawer).toBeHidden();
    const details = page.getByTestId("issue-details-control");
    await pressTarget(details, [details]);
    await expect(drawer).toBeVisible();
    await expectTargets(
      drawer.getByRole("button", { exact: true, name: "Make Details narrower" }),
      drawer.getByRole("button", { exact: true, name: "Make Details wider" })
    );
  } finally {
    await context.close();
  }
});
