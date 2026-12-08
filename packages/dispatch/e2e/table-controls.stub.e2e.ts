/** @stack stub
 *  Check that the controls fit without moving the first row when a filter changes.
 *
 *  Every row reads what the page draws over one fixed answer - a box's height, a computed
 *  colour, the `data-control` values in the document - so each runs against a recording rather
 *  than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The
 *  Agents page and the Delivery page are read in `table-controls.e2e.ts` instead: a recording
 *  freezes a session's last-seen time and the delivery window's dates, so neither has a first
 *  row to measure to ten minutes after a re-recording. Rows that need seeded counts, a write or
 *  a reload are in that file and `table-controls-interactions.e2e.ts`.
 */
import { expect, type Locator, type Page, type TestInfo } from "@playwright/test";

import {
  CONTROL,
  type ControlName,
  type ControlSize,
  NARROW_BELOW,
} from "../web/src/components/control-names";
import { control, controlRow, openFilterPanel } from "./filters";
import { nextFrames } from "./frames";
import { stubbed } from "./stub/stub-test";
import {
  closeControlPanel,
  drawnControlNames,
  expectBarDesign,
  expectNoGrowth,
  expectOneBarOn,
  expectPhoneInboxBar,
  expectPhoneInboxOneRow,
  HEADER_LINE,
  heightOf,
  INBOXES,
  isPhoneProject,
  openSurface,
  type PlaceholderRoom,
  placeholderRoom,
  REMOVE_CHIP,
  STUBBABLE_SURFACES,
  SURFACE_CONTROLS,
  SURFACE_SEARCH_TERM,
  type Surface,
  type SurfaceName,
  type SurfaceScene,
  seedPhoneBar,
  seedSurfaces,
  settledBar,
  straysBetween,
  topOf,
  widthsOf,
} from "./table-controls";
import type {
  CoverageAttachment,
  CoverageRecord,
  CoverageRow,
  CoverageSpot,
  CoverageTuple,
} from "./table-controls-coverage";
import { assertNoSidewaysScroll, assertPageFits } from "./unclipped";

/** One project of six issues, each holding an open ask and a label, with three artifacts on the
 *  first, and one priority with one issue in flight under it: every surface below has a list
 *  with a first row and a narrowing that keeps it. */
const test = stubbed(seedSurfaces);

/** The share of the two columns the Inbox's reading pane takes, which is
 *  `DEFAULT_PANE_WIDTH` in `web/src/features/inbox/PaneDivider.tsx` - a file this change does
 *  not touch, so it is the share the pane has at the commit before it. */
const PANE_SHARE = 0.6;

/** One part of a header line as the row reads it: what it is, and its box. */
interface HeaderLinePart {
  readonly what: string;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** The header line `root` draws, read: its parts in their order and its own height, in one pass,
 *  and its search box's room for its placeholder (`placeholderRoom`). A heading is named by its
 *  tag, so the page's `h1` reads as one. */
async function headerLineOf(root: Locator): Promise<
  PlaceholderRoom & {
    readonly height: number;
    readonly parts: readonly HeaderLinePart[];
  }
> {
  const line = root.locator(HEADER_LINE);
  await expect(line, "the surface draws no one header line").toHaveCount(1);
  const drawn = await line.evaluate((node) => {
    const words = (element: Element) => (element.textContent ?? "").trim();
    const parts = [...node.children].map((child) => {
      const box = child.getBoundingClientRect();
      const field = child.matches('[data-control="search-box"]')
        ? child
        : child.querySelector('[data-control="search-box"]');
      const tag = child.tagName.toLowerCase();
      const what =
        field !== null
          ? "search box"
          : /^h[1-6]$/.test(tag)
            ? `${tag} "${words(child)}"`
            : `${tag === "a" ? "link" : tag} "${words(child)}"`;
      return { height: box.height, left: box.left, right: box.right, top: box.top, what };
    });
    return { height: node.getBoundingClientRect().height, parts };
  });
  return { ...drawn, ...(await placeholderRoom(line)) };
}

/** `k-one-row`'s reading of a header line at `where`: the parts `expected` in that order from its
 *  start, each after the one before it, every part centred on the same line within 1 px, the line as
 *  tall as its tallest part within 1 px, so it is one line, and room in its search box for the
 *  whole placeholder. `spot`, standing in the state the line is read in, records each check. */
async function expectOneHeaderLine(
  root: Locator,
  where: string,
  expected: readonly string[],
  spot: CoverageSpot
): Promise<void> {
  // Every caller waited for its surface's first row before this, so the header line is drawn,
  // and the expect below fails unless it holds the parts `expected`, which the loop then walks.
  const line = await headerLineOf(root);
  spot.ran("the surface draws one header line");
  const said = `${where}: the header line, ${Math.round(line.height)}px tall, holds ${line.parts
    .map(
      (part) =>
        `${part.what} at ${Math.round(part.left)}-${Math.round(part.right)}px, its top at ${Math.round(part.top)}px, ${Math.round(part.height)}px tall`
    )
    .join("; ")}`;
  expect(
    line.parts.map((part) => part.what),
    `${said}, not ${expected.join(", ")}`
  ).toEqual(expected);
  spot.ran("the header line holds its parts in order");
  for (const [index, part] of line.parts.entries()) {
    const before = line.parts[index - 1];
    if (before === undefined) continue;
    expect(part.left, `${said}: ${part.what} is not after ${before.what}`).toBeGreaterThanOrEqual(
      before.right - 0.5
    );
  }
  spot.ran("each part of the header line stands after the one before");
  const centres = line.parts.map((part) => part.top + part.height / 2);
  expect(
    Math.max(...centres) - Math.min(...centres),
    `${said}: its parts do not stand in one line`
  ).toBeLessThanOrEqual(1);
  spot.ran("the header line's parts stand in one line");
  const tallest = Math.max(...line.parts.map((part) => part.height));
  expect(
    Math.abs(line.height - tallest),
    `${said}: the line is not the height of its tallest part, ${Math.round(tallest)}px`
  ).toBeLessThanOrEqual(1);
  spot.ran("the header line is as tall as its tallest part");
  expect(
    line.placeholderWidth,
    `${where}: the search box has ${Math.round(line.room)}px for its placeholder "${line.placeholder}", which takes ${Math.round(line.placeholderWidth)}px in the box's font`
  ).toBeLessThanOrEqual(line.room);
  spot.ran("the header line's search box shows its whole placeholder");
}

/** The page's header line: its `h1`, the search box, and the link to the answers page. */
const PAGE_HEADER_LINE = ['h1 "Inbox"', "search box", 'link "Answered by you"'] as const;

/** The drawer's header line: its title, the search box, and its close button. */
const DRAWER_HEADER_LINE = ['h2 "Inbox"', "search box", 'button "Close"'] as const;

/**
 * A wide window can still contain a narrow drawer. Check the drawer and bar separately
 * so a bar that fits the window but overflows the drawer fails. `spot`, standing in the state the
 * drawer is read in, records both checks.
 */
async function expectDrawerNotSideways(
  drawer: Locator,
  where: string,
  spot: CoverageSpot
): Promise<void> {
  await assertNoSidewaysScroll(drawer, `${where}: the drawer`);
  spot.ran("the drawer does not scroll sideways");
  await assertNoSidewaysScroll(controlRow(drawer), `${where}: the drawer's control bar`);
  spot.ran("the drawer's bar does not scroll sideways");
}

/** `k-one-row`'s reading of the header line of `name`, the Inbox or its drawer, open as `surface`,
 *  at `where`: one line of its parts (`expectOneHeaderLine`), and in the drawer a drawer and a bar
 *  that do not scroll sideways (`expectDrawerNotSideways`). `spot`, standing in the state the line
 *  is read in, records each check. */
async function expectInboxHeaderLine(
  name: SurfaceName,
  surface: Surface,
  where: string,
  spot: CoverageSpot
): Promise<void> {
  const drawer = name === "Inbox drawer";
  const parts = drawer ? DRAWER_HEADER_LINE : PAGE_HEADER_LINE;
  await expectOneHeaderLine(surface.root, where, parts, spot);
  if (drawer) await expectDrawerNotSideways(surface.root, where, spot);
}

/** The height each size draws a control at from `md` up and at 1280 px and over, where
 *  `web/src/styles.css` stops raising every button to 44 px (`@media (max-width: 1279px)`): the
 *  three recipes of `controlPadding` in `web/src/components/control-names.ts`, whose `min-h-11`
 *  is 44 px, whose compact `md:min-h-8` is 32 px and whose toolbar `xl:h-8.5` is 34 px, at
 *  Tailwind's 4 px a step. A column filter's funnel takes the compact two (`glyphTarget`, in the
 *  same file). */
const CONTROL_HEIGHT: Record<ControlSize, number> = { comfortable: 44, compact: 32, toolbar: 34 };

/** The padding of the selection bar's own box at each size - top, right, bottom and left - as
 *  `BAR_BOX` in `web/src/components/SelectionBar.tsx` draws it: `px-4 py-2`, and `px-2 py-1` at
 *  the compact and toolbar sizes. */
const BAR_PADDING: Record<ControlSize, string> = {
  comfortable: "8px 16px 8px 16px",
  compact: "4px 8px 4px 8px",
  toolbar: "4px 8px 4px 8px",
};

/** The checks one row completes, each a `CoverageTuple`, which the row attaches as its
 *  `CoverageRecord` when it ends, for `table-controls-coverage.ts` to compare with the inventory of
 *  the code at the base commit. Each row makes its own, so what it costs is the row's. */
class Coverage {
  readonly #tuples = new Map<string, CoverageTuple>();

  /** Where the row reads `surface` at `size`. */
  at(surface: SurfaceName, size: { height: number; width: number }): CoverageSpot {
    return this.#spot(surface, `${size.width}x${size.height}`, []);
  }

  #spot(surface: string, width: string, states: readonly string[]): CoverageSpot {
    return {
      ran: (check, state) => {
        const named = state === undefined ? states : [...states, state];
        if (named.length === 0) throw new Error(`${surface} at ${width}: "${check}" in no state`);
        const tuple = { check, state: named.join(", "), surface, width };
        this.#tuples.set(JSON.stringify(tuple), tuple);
      },
      under: (state) => this.#spot(surface, width, [...states, state]),
    };
  }

  /** Attaches each check the row ran, once, as the record of `row`. */
  async attach(testInfo: TestInfo, row: CoverageRow): Promise<void> {
    const name: CoverageAttachment = "table-controls coverage";
    const record: CoverageRecord = {
      project: testInfo.project.name,
      row,
      title: testInfo.title,
      tuples: [...this.#tuples.values()],
    };
    await testInfo.attach(name, { body: JSON.stringify(record), contentType: "application/json" });
  }
}

/** The census of R1 read against itself on a drawn page: two shared panel triggers at the same
 *  place between `top` and the top of the list's first row, one inside the open question's card
 *  the Inbox's reading column draws (`[data-ask-card]`) and one outside it. Each is moved by as
 *  much as its own box misses that place, whatever box it is laid out in, and both are read to
 *  stand between the two lines before the census is. Answers what `straysBetween` then names of
 *  the two. `spot` records each check. */
async function probedStrays(surface: Surface, top: number, spot: CoverageSpot): Promise<string[]> {
  const bottom = await topOf(surface.firstRow);
  const card = surface.root.locator("[data-ask-card]").first();
  await expect(card, "the Inbox draws no open question's card to probe").toBeVisible();
  spot.ran("an open question's card is drawn");
  const at: [number, number] = [
    Math.floor((top + bottom) / 2),
    Math.round(await surface.firstRow.evaluate((node) => node.getBoundingClientRect().left)) + 8,
  ];
  const place = (host: Locator, name: string) =>
    host.evaluate(
      (node, [label, y, x]) => {
        const probe = document.createElement("button");
        probe.dataset.control = "panel-trigger";
        probe.dataset.strayProbe = "";
        probe.setAttribute("aria-label", label);
        probe.style.cssText = `position:fixed;top:${y}px;left:${x}px;width:24px;height:8px`;
        node.append(probe);
        const box = probe.getBoundingClientRect();
        probe.style.top = `${y + (y - box.top)}px`;
        probe.style.left = `${x + (x - box.left)}px`;
      },
      [name, ...at] as [string, number, number]
    );
  try {
    await place(card, "probe inside the card");
    await place(surface.root, "probe outside the card");
    const placed = await surface.root.evaluate((node) =>
      [...node.querySelectorAll("[data-stray-probe]")].map((probe) => {
        const box = probe.getBoundingClientRect();
        return { name: probe.getAttribute("aria-label") ?? "", top: box.top };
      })
    );
    expect(
      placed.filter((probe) => probe.top < top || probe.top >= bottom),
      `the probes stand between ${top}px and ${bottom}px`
    ).toEqual([]);
    spot.ran("the census's probes stand between the header line and the first row");
    expect(placed, "both probes are drawn").toHaveLength(2);
    spot.ran("the census's two probes are drawn");
    const named = await straysBetween(surface.root, top, bottom);
    return named.filter((stray) => stray.includes("probe "));
  } finally {
    await surface.root.evaluate((node) => {
      for (const probe of node.querySelectorAll("[data-stray-probe]")) probe.remove();
    });
  }
}

/** `k-one-row`'s reading of the control row of `surface`, open at `size` with nothing put on it:
 *  exactly one control row, its height above 0, which goes into `measured` for the `control row
 *  heights` attachment; on the Inbox and its drawer exactly one header line, holding a search box;
 *  nothing between the title, or that line, and the first row outside the control row; on the
 *  Inbox off a phone, the census checked against two probes (`probedStrays`); and on a phone, a
 *  page no wider than its viewport. `spot` records each check. */
async function expectSingleControlRow(
  page: Page,
  surface: Surface,
  size: { height: number; width: number },
  phone: boolean,
  measured: string[],
  spot: CoverageSpot
): Promise<void> {
  const { name } = surface;
  const plain = spot.under("no narrowing on");
  // The phone Inbox has its own k-one-row case for its bar, which holds no search box
  // until the search icon is pressed.
  const where = `${name} at ${size.width}x${size.height}`;
  await expect(surface.row, `${where}: not exactly one control row`).toHaveCount(1);
  plain.ran("one control row");
  const height = Math.round(await heightOf(surface.row));
  measured.push(`${where}: control row ${height}px`);
  expect(height, `${where}: the control row has no height`).toBeGreaterThan(0);
  plain.ran("the control row has a height");
  // The Inbox and its drawer draw their search box in the header line, beside the title (R8),
  // and the header line and the control row are the two places between the title and the
  // first row that may draw a search box, a panel trigger or a chip. So there the line's box
  // is the page's search box, and the strays are read from under the line.
  const headed = INBOXES.includes(name) && !(phone && name === "Inbox");
  const line = surface.root.locator(HEADER_LINE);
  if (headed) {
    await expect(line, `${where}: not exactly one header line`).toHaveCount(1);
    plain.ran("one header line");
    await expect(
      control(line, CONTROL.searchBox),
      `${where}: the header line holds no search box`
    ).toHaveCount(1);
    plain.ran("the header line holds a search box");
  }
  const top = headed
    ? await line.evaluate((node) => node.getBoundingClientRect().bottom)
    : await topOf(surface.head);
  const strays = await straysBetween(surface.root, top, await topOf(surface.firstRow));
  expect(
    strays,
    `${where} (control row ${height}px): ${strays.join("; ")} is drawn between the title and the first row and is outside the control row${headed ? " and the header line" : ""}`
  ).toEqual([]);
  plain.ran("no stray control outside the control row");
  // The census's own control: a panel trigger inside the open question's card the reading
  // column draws is no stray, and the same trigger at the same place outside the card is one.
  if (name === "Inbox" && !phone) {
    const probed = await probedStrays(surface, top, plain);
    expect(
      probed.map((stray) => stray.replace(/ at -?\d+px$/, "")),
      `${where}: the census named ${probed.join("; ") || "no probe"}`
    ).toEqual(['panel-trigger "probe outside the card"']);
    plain.ran("the census names the probe outside the card alone");
  }
  // At the phone's own width the bar must not widen the page.
  if (phone) {
    await assertPageFits(page);
    plain.ran("the page fits the phone");
  }
}

/** `k-one-row`'s pass over the pages: each opened once at each of the project's widths and read,
 *  with nothing put on it, for its one control row (`expectSingleControlRow`), then - but for the
 *  phone's Inbox, whose bar its own k-one-row case reads - for its one bar with no narrowing on
 *  and under its narrowings (`expectOneBarOn`), on the page as it opened. On the Inbox and its
 *  drawer the same visit reads the header line (`expectInboxHeaderLine`): with no narrowing on
 *  before the bar is read, and under the bar's six narrowings after. The control row heights it
 *  read are attached as `control row heights`, so far as it read them. */
async function expectOneRowAndBarOnEachPage(
  page: Page,
  scene: SurfaceScene,
  testInfo: TestInfo,
  coverage: Coverage
): Promise<void> {
  const phone = isPhoneProject(testInfo);
  const measured: string[] = [];
  try {
    for (const size of widthsOf(page, testInfo)) {
      if (!phone) await page.setViewportSize(size);
      for (const name of STUBBABLE_SURFACES) {
        const spot = coverage.at(name, size);
        const surface = await openSurface(page, name, scene, {
          phone,
          searchTerm: SURFACE_SEARCH_TERM,
        });
        await expectSingleControlRow(page, surface, size, phone, measured, spot);
        if (phone && name === "Inbox") continue; // Its bar and strip are read below.
        const headed = INBOXES.includes(name);
        const where = `the ${name} at ${size.width}x${size.height}`;
        const line = spot.under("header line");
        if (headed) {
          const plain = line.under("no narrowing on");
          await expectInboxHeaderLine(name, surface, `${where}, no narrowing on`, plain);
        }
        await expectOneBarOn(page, name, scene, size, phone, { spot, surface });
        if (!headed) continue;
        // `expectOneBarOn` ends with the bar's six narrowings on (`narrowBar`): the six of the
        // Inbox's address, or the drawer's six picks of `INBOX_PICKS`. Filter counts the six again
        // before the line is measured under them, so a narrowing left off fails here rather than
        // passing as a line measured under fewer.
        const six = line.under("6 narrowings on");
        await expect(surface.firstRow).toBeVisible();
        six.ran("the first row is drawn");
        await settledBar(page, name, surface.row, 6, `${where}, six narrowings on`, six);
        await expectInboxHeaderLine(name, surface, `${where}, six narrowings on`, six);
      }
    }
  } finally {
    await testInfo.attach("control row heights", {
      body: measured.join("\n"),
      contentType: "text/plain",
    });
  }
}

// SLOW(>=2s): eight pages, each opened, narrowed and - where it allows one - selected.
test("each page draws every shared control its design gives it, and no other @pr", async ({
  page,
  scene,
}) => {
  for (const name of STUBBABLE_SURFACES) {
    const surface = await openSurface(page, name, scene, {
      searchTerm: SURFACE_SEARCH_TERM,
    });
    // An issue's Artifacts tab draws its two actions as `bar-action`s where its bar is 640 px wide
    // or wider and as items of **More** below (R8), so the one of the two its bar's width does not
    // give it is not looked for. The Inbox's bar below 640 px, the drawer's at every window this
    // row drives, holds its display menu among **More**'s items, which **More** opens over the
    // page rather than in the surface, so there **View** is read as an item of **More** instead.
    // Below 640 px of a bar with a trigger its chips stand at the top of the Filter panel, which
    // also opens over the page, so there the chip is read in the panel.
    const readLayout = async () => {
      // Let the bar's ResizeObserver apply the layout for its new width after each UI change.
      await nextFrames(page);
      const width = await surface.row.evaluate((node) => node.getBoundingClientRect().width);
      const narrow = width < NARROW_BELOW;
      const viewInMore = INBOXES.includes(name) && narrow;
      const chipsInPanel = narrow && SURFACE_CONTROLS[name].includes(CONTROL.panelTrigger);
      const notHere = narrow ? CONTROL.barAction : CONTROL.moreMenu;
      const expected = [...SURFACE_CONTROLS[name]]
        .filter(
          (wanted) => (name !== "Artifacts tab" && name !== "priorities page") || wanted !== notHere
        )
        .filter((wanted) => !viewInMore || wanted !== CONTROL.displayMenu)
        .filter((wanted) => !chipsInPanel || wanted !== CONTROL.chip)
        .sort();
      return { chipsInPanel, expected, viewInMore, width };
    };
    const opened = await readLayout();
    if (opened.viewInMore) {
      await control(surface.row, CONTROL.moreMenu).click();
      await expect(
        page
          .getByRole("menu", { name: "More" })
          .getByRole("menuitem", { exact: true, name: "View" }),
        `${name}: More holds no View`
      ).toBeVisible();
      await page.keyboard.press("Escape");
    }
    // Every control the page draws as it opens, read before anything is pressed, so a page
    // pointed at a copy of a control is named here rather than found missing by the act that
    // would have driven it. The chip and the selection bar are not among them: a chip is drawn
    // only under a narrowing and a selection bar only under a selection.
    const resting = opened.viewInMore ? await readLayout() : opened;
    for (const wanted of resting.expected) {
      if (wanted === CONTROL.chip || wanted === CONTROL.selectionBar) continue;
      await expect(
        control(surface.root, wanted),
        `${name} (${resting.width}px bar) draws no ${wanted}`
      ).not.toHaveCount(0);
    }
    await surface.narrow();
    if ((await readLayout()).chipsInPanel) {
      const panel = await openFilterPanel(page, surface.root);
      await expect(
        control(panel, CONTROL.chip),
        `${name}: its Filter panel lists no chip`
      ).not.toHaveCount(0);
      await closeControlPanel(surface.root);
    }
    if (surface.select !== undefined) await surface.select();
    const final = await readLayout();
    for (const wanted of final.expected) {
      await expect(
        control(surface.root, wanted),
        `${name} (${final.width}px bar) draws no ${wanted}`
      ).not.toHaveCount(0);
    }
    const drawn = await drawnControlNames(surface.root);
    const unexpected = drawn
      .filter((value) => !final.expected.includes(value as ControlName))
      .sort();
    expect(
      unexpected,
      `${name} draws ${unexpected.join(", ")}, which the design does not give it`
    ).toEqual([]);
  }
});

// R8 draws Filter in the bar's own look. Compare the whole trigger between the Inbox and the
// Board, and compare the Board and List on the properties their two sizes share.
test("one search box and chip across the Inbox and the Board, one bar trigger across the Board and the List, and the List's compact row behaving alike @pr", async ({
  page,
  scene,
}) => {
  const drawnStyle = async (scope: Locator, which: ControlName) =>
    control(scope, which)
      .first()
      .evaluate(async (node) => {
        // A narrowing put on tints the trigger through a CSS transition, so the style is read
        // once every transition of the control has ended, and never a colour between two.
        const running = () =>
          node.getAnimations().filter((animation) => animation.playState === "running");
        for (let now = running(); now.length > 0; now = running()) {
          await Promise.allSettled(now.map((animation) => animation.finished));
        }
        const style = getComputedStyle(node);
        return {
          background: style.backgroundColor,
          border: `${style.borderTopWidth} ${style.borderColor}`,
          font: `${style.fontFamily} ${style.fontSize} ${style.fontWeight}`,
          height: Math.round(node.getBoundingClientRect().height),
          // The leading corner: a trigger with Clear filters beside it in its group squares its
          // trailing ones, and the Board, which has no Clear filters, keeps all four round.
          radius: style.borderTopLeftRadius,
        };
      });
  const look = async (name: "Inbox" | "project Board" | "project List") => {
    const surface = await openSurface(page, name, scene);
    await surface.narrow();
    const row = controlRow(surface.root);
    return {
      chip: await drawnStyle(row, CONTROL.chip),
      // The Inbox's search box stands in its header line, the Board's in its control row (R8).
      search: await drawnStyle(
        name === "Inbox" ? surface.root.locator(HEADER_LINE) : row,
        CONTROL.searchBox
      ),
      trigger: await drawnStyle(row, CONTROL.panelTrigger),
    };
  };
  await page.setViewportSize({ height: 900, width: 1440 });
  const inbox = await look("Inbox");
  const board = await look("project Board");
  expect(board.search, "the Board's search box is not the Inbox's").toEqual(inbox.search);
  expect(board.trigger, "the Board's panel trigger is not the Inbox's").toEqual(inbox.trigger);
  expect(board.chip, "the Board's chip is not the Inbox's").toEqual(inbox.chip);

  // The List's bar draws the toolbar size, so it is read for behaviour and for the shape of each
  // accessible name rather than for size, and its trigger for all but its height.
  const listed = await look("project List");
  const { height: _boardHeight, ...boardTrigger } = board.trigger;
  const { height: _listHeight, ...listTrigger } = listed.trigger;
  expect(listTrigger, "the List's bar trigger is not the Board's").toEqual(boardTrigger);
  const row = controlRow(page.getByTestId("main-content"));
  await expect(
    control(row, CONTROL.searchBox),
    "the List's search box is no searchbox with a name of its own"
  ).toHaveAttribute("aria-label", /^Search /);
  const trigger = control(row, CONTROL.panelTrigger).first();
  await expect(trigger, "the List's panel trigger opens no panel").toHaveAttribute(
    "aria-haspopup",
    "dialog"
  );
  await expect(trigger).toHaveAttribute("aria-expanded", "false");
  const chip = control(row, CONTROL.chip).first();
  await expect(chip, "the List's chip is not named as the Board's is").toHaveAttribute(
    "aria-label",
    REMOVE_CHIP
  );
  // And it behaves as the Board's does: the press takes that narrowing off and the chip goes.
  const chips = await control(row, CONTROL.chip).count();
  await chip.click();
  await expect(control(row, CONTROL.chip)).toHaveCount(chips - 1);
});

test("each page's pager, selection bar and column filters take the size the page passes: compact on the List, comfortable on the Inbox @pr", async ({
  page,
  scene,
}) => {
  // At 1440 px the two sizes draw apart (`CONTROL_HEIGHT`); below 1280 px every button is 44 px.
  await page.setViewportSize({ height: 900, width: 1440 });
  /** Reads that every element `elements` finds, and it finds one at least, is `size` tall. */
  const expectSized = async (what: string, elements: Locator, size: ControlSize) => {
    await expect(elements.first(), `${what}: none is drawn`).toBeVisible();
    const drawn = await elements.evaluateAll((nodes) =>
      nodes.map((node) => ({
        height: Math.round(node.getBoundingClientRect().height),
        name: (node.getAttribute("aria-label") ?? node.textContent ?? "").trim(),
      }))
    );
    const off = drawn
      .filter(({ height }) => height !== CONTROL_HEIGHT[size])
      .map(({ height, name }) => `"${name}" is ${height}px`);
    expect(
      off,
      `${what}: ${off.join(", ")}, where the ${size} size is ${CONTROL_HEIGHT[size]}px`
    ).toEqual([]);
  };
  /** Marks the surface's first row and hands back the selection bar that draws. */
  const markOne = async (surface: Surface) => {
    if (surface.select === undefined) throw new Error(`${surface.name} offers no selection`);
    await surface.select();
    return control(surface.root, CONTROL.selectionBar);
  };
  /** The padding of a box, top, right, bottom and left. */
  const paddingOf = (box: Locator) =>
    box.evaluate((node) => {
      const style = getComputedStyle(node);
      return `${style.paddingTop} ${style.paddingRight} ${style.paddingBottom} ${style.paddingLeft}`;
    });

  // The List passes `compact` to its table, which hands it on to the Pager and to each column's
  // filter (`IssuesTable.tsx`, `DataTable.tsx`), and to its selection bar and every action in
  // it (`IssueTableSelection`, `issues-table-page.tsx`).
  const list = await openSurface(page, "project List", scene);
  await expectSized(
    "the List's pager",
    control(list.root, CONTROL.pager).getByRole("button"),
    "compact"
  );
  await expectSized(
    "the List's column filters",
    control(list.root, CONTROL.columnFilter),
    "compact"
  );
  const listBar = await markOne(list);
  await expectSized("the List's selection bar actions", listBar.getByRole("button"), "compact");
  expect(await paddingOf(listBar), "the List's selection bar box is not the compact size's").toBe(
    BAR_PADDING.compact
  );

  // The Inbox passes no size, so its selection bar is the comfortable one, and so is each action
  // the page puts in it (`BAR_CONTROL_CLASS`, `Inbox.tsx`). The bar's Snooze pick keeps the look
  // of every row's Snooze badge and is no such action; Dismiss is drawn for a marked thread
  // alone, and every seeded row is an ask.
  const inbox = await openSurface(page, "Inbox", scene);
  for (const absent of [CONTROL.pager, CONTROL.columnFilter]) {
    await expect(control(inbox.root, absent), `the Inbox draws a ${absent}`).toHaveCount(0);
  }
  const inboxBar = await markOne(inbox);
  const actions = inboxBar
    .getByRole("button", { exact: true, name: "Select all" })
    .or(inboxBar.getByRole("button", { exact: true, name: "Clear selection" }));
  await expect(
    actions,
    "the Inbox's selection bar lacks Select all or Clear selection"
  ).toHaveCount(2);
  await expectSized("the Inbox's selection bar actions", actions, "comfortable");
  expect(
    await paddingOf(inboxBar),
    "the Inbox's selection bar box is not the comfortable size's"
  ).toBe(BAR_PADDING.comfortable);
});

test("the Inbox is rows with their marks and no table, and opening one opens the reading pane at its own width @pr", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const surface = await openSurface(page, "Inbox", scene);
  const rows = page.locator("[data-inbox-row]");
  await expect(rows, "the Inbox lists no rows").not.toHaveCount(0);
  expect(
    await page.locator("table").count(),
    "the Inbox draws a table, so its items are a grid of columns rather than rows"
  ).toBe(0);
  // Each item is one row element, carrying its own marks rather than a cell per field.
  const marked = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.querySelectorAll("td").length)
  );
  expect(marked, "an Inbox row holds table cells").toEqual(marked.map(() => 0));

  // One click on the row's age selects it, which is the gesture `e2e/inbox-pane.ts` uses: it
  // is the one part of a short row that is neither the owner link nor a control.
  await rows.first().locator("time").first().click();
  const pane = page.getByTestId("inbox-pane");
  await expect(pane, "opening an item opened no reading pane").toBeVisible();
  // The list is the grid's first column, the divider its second and the pane its third. The
  // list's own box reaches 20 px left of its column into the page's inset, so that its rows'
  // checkboxes are not clipped (`Inbox.tsx`): the list's width is the column's, the grid's own
  // first track.
  const share = await pane.evaluate((node) => {
    const columns = node.closest<HTMLElement>("div.grid");
    const tracks = columns === null ? [] : getComputedStyle(columns).gridTemplateColumns.split(" ");
    const paneWidth = node.getBoundingClientRect().width;
    const listWidth = Number.parseFloat(tracks[0] ?? "0");
    return { listWidth, paneWidth, share: paneWidth / (paneWidth + listWidth) };
  });
  expect(
    share.share,
    `the reading pane takes ${share.paneWidth}px beside a ${share.listWidth}px list, a share of ${share.share.toFixed(3)} rather than the ${PANE_SHARE} it has at the commit before this change`
  ).toBeCloseTo(PANE_SHARE, 2);
  await expect(surface.row, "the control row went with the reading pane").toHaveCount(1);
});

// SLOW(>=2s): eight pages at each width with and without narrowings, including the Inbox header
// checks and six Filter panel picks in the drawer at each width.
test("k-one-row: each page on the bar's slots draws one bar of one line above its list or table, its search box first or in the Inbox's header line, its placeholder whole @phone @pr", async ({
  page,
  scene,
}, testInfo) => {
  test.setTimeout(440_000);
  const coverage = new Coverage();
  try {
    await test.step("each page draws one row of controls and one bar of one line, with no stray controls above the first row, and the Inbox's header line is one line", () =>
      expectOneRowAndBarOnEachPage(page, scene, testInfo, coverage));
  } finally {
    await coverage.attach(testInfo, "k-one-row");
  }
});

// SLOW(>=2s): eight pages, each read at rest and under one, two, three or six narrowings, and the
// priorities page's three issue-list bars read at rest and with their chips.
test("k-bar: each page on the bar's slots draws its design's controls and no other, quiet at rest, with its trigger's count, its chips and its panel's list @phone @pr", async ({
  page,
  scene,
}, testInfo) => {
  test.setTimeout(420_000);
  const phone = isPhoneProject(testInfo);
  const coverage = new Coverage();
  try {
    for (const size of widthsOf(page, testInfo)) {
      if (!phone) await page.setViewportSize(size);
      for (const name of STUBBABLE_SURFACES) {
        if (phone && name === "Inbox") continue; // New message and Options are read below.
        await expectBarDesign(page, name, scene, size, phone, coverage.at(name, size));
      }
    }
  } finally {
    await coverage.attach(testInfo, "k-bar");
  }
});

// SLOW(>=2s): eight pages at each of this project's widths, each driven through four acts.
test("k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone @pr", async ({
  page,
  scene,
}, testInfo) => {
  test.setTimeout(420_000);
  const phone = isPhoneProject(testInfo);
  const coverage = new Coverage();
  try {
    await test.step("no narrowing, panel, display menu or selection moves the first row of a list", async () => {
      for (const size of widthsOf(page, testInfo)) {
        if (!phone) await page.setViewportSize(size);
        for (const name of STUBBABLE_SURFACES) {
          await expectNoGrowth(page, name, scene, size, phone, {
            spot: coverage.at(name, size),
            unmoved: true,
          });
        }
      }
    });
  } finally {
    await coverage.attach(testInfo, "k-no-growth");
  }
});

const phoneListTest = stubbed(() => seedPhoneBar(26));
const phoneOptionsTest = stubbed(() => seedPhoneBar(4));

// SLOW(>=2s): the list is read through search, an open question, selection, focus and scroll.
phoneListTest(
  "k-one-row: the phone Inbox keeps its list bar, reading strip and selection to one line @phone @phone-only @pr",
  async ({ page, scene }) => {
    await expectPhoneInboxOneRow(page, scene);
  }
);

phoneOptionsTest(
  "k-bar: the phone Inbox lists its controls in Options and badges three narrowings @phone @phone-only @pr",
  async ({ page, scene }) => {
    await expectPhoneInboxBar(page, scene);
  }
);
