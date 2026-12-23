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

const test = stubbed(seedSurfaces);

const PANE_SHARE = 0.6;

interface HeaderLinePart {
  readonly what: string;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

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

async function expectOneHeaderLine(
  root: Locator,
  where: string,
  expected: readonly string[],
  spot: CoverageSpot
): Promise<void> {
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

const PAGE_HEADER_LINE = ['h1 "Inbox"', "search box", 'button "☑Done"'] as const;

const DRAWER_HEADER_LINE = ['h2 "Inbox"', "search box", 'span "☑DoneClose"'] as const;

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

const CONTROL_HEIGHT: Record<ControlSize, number> = { comfortable: 44, compact: 32, toolbar: 34 };

const BAR_PADDING: Record<ControlSize, string> = {
  comfortable: "8px 16px 8px 16px",
  compact: "4px 8px 4px 8px",
  toolbar: "4px 8px 4px 8px",
};

class Coverage {
  readonly #tuples = new Map<string, CoverageTuple>();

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
  const where = `${name} at ${size.width}x${size.height}`;
  await expect(surface.row, `${where}: not exactly one control row`).toHaveCount(1);
  plain.ran("one control row");
  const height = Math.round(await heightOf(surface.row));
  measured.push(`${where}: control row ${height}px`);
  expect(height, `${where}: the control row has no height`).toBeGreaterThan(0);
  plain.ran("the control row has a height");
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
  const [top, bottom] = await Promise.all([
    headed ? line.evaluate((node) => node.getBoundingClientRect().bottom) : topOf(surface.head),
    topOf(surface.firstRow),
  ]);
  const strays = await straysBetween(surface.root, top, bottom);
  expect(
    strays,
    `${where} (control row ${height}px): ${strays.join("; ")} is drawn between the title and the first row and is outside the control row${headed ? " and the header line" : ""}`
  ).toEqual([]);
  plain.ran("no stray control outside the control row");
  if (name === "Inbox" && !phone) {
    const probed = await probedStrays(surface, top, plain);
    expect(
      probed.map((stray) => stray.replace(/ at -?\d+px$/, "")),
      `${where}: the census named ${probed.join("; ") || "no probe"}`
    ).toEqual(['panel-trigger "probe outside the card"']);
    plain.ran("the census names the probe outside the card alone");
  }
  if (phone) {
    await assertPageFits(page);
    plain.ran("the page fits the phone");
  }
}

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
        if (phone && name === "Inbox") continue;
        const headed = INBOXES.includes(name);
        const where = `the ${name} at ${size.width}x${size.height}`;
        const line = spot.under("header line");
        if (headed) {
          const plain = line.under("no narrowing on");
          await expectInboxHeaderLine(name, surface, `${where}, no narrowing on`, plain);
        }
        await expectOneBarOn(page, name, scene, size, phone, { spot, surface });
        if (!headed) continue;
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
test("each page draws every shared control its design gives it, and no other", async ({
  page,
  scene,
}) => {
  for (const name of STUBBABLE_SURFACES) {
    const surface = await openSurface(page, name, scene, {
      searchTerm: SURFACE_SEARCH_TERM,
    });
    const readLayout = async () => {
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

test("one search box and chip across the Inbox and the Board, one bar trigger across the Board and the List, and the List's compact row behaving alike", async ({
  page,
  scene,
}) => {
  const drawnStyle = async (scope: Locator, which: ControlName) =>
    control(scope, which)
      .first()
      .evaluate(async (node) => {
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
          radius: style.borderTopLeftRadius,
        };
      });
  const look = async (name: "Inbox" | "project Board" | "project List") => {
    const surface = await openSurface(page, name, scene);
    await surface.narrow();
    const row = controlRow(surface.root);
    return {
      chip: await drawnStyle(row, CONTROL.chip),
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
  const chips = await control(row, CONTROL.chip).count();
  await chip.click();
  await expect(control(row, CONTROL.chip)).toHaveCount(chips - 1);
});

test("each page's pager, selection bar and column filters take the size the page passes: compact on the List, comfortable on the Inbox", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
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
  const markOne = async (surface: Surface) => {
    if (surface.select === undefined) throw new Error(`${surface.name} offers no selection`);
    await surface.select();
    return control(surface.root, CONTROL.selectionBar);
  };
  const paddingOf = (box: Locator) =>
    box.evaluate((node) => {
      const style = getComputedStyle(node);
      return `${style.paddingTop} ${style.paddingRight} ${style.paddingBottom} ${style.paddingLeft}`;
    });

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

test("the Inbox is rows with their marks and no table, and opening one opens the reading pane at its own width", async ({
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
  const marked = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.querySelectorAll("td").length)
  );
  expect(marked, "an Inbox row holds table cells").toEqual(marked.map(() => 0));

  await rows.first().locator("time").first().click();
  const pane = page.getByTestId("inbox-pane");
  await expect(pane, "opening an item opened no reading pane").toBeVisible();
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
test("k-one-row: each page on the bar's slots draws one bar of one line above its list or table, its search box first or in the Inbox's header line, its placeholder whole @phone", async ({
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
test("k-bar: each page on the bar's slots draws its design's controls and no other, quiet at rest, with its trigger's count, its chips and its panel's list @phone", async ({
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
        if (phone && name === "Inbox") continue;
        await expectBarDesign(page, name, scene, size, phone, coverage.at(name, size));
      }
    }
  } finally {
    await coverage.attach(testInfo, "k-bar");
  }
});

// SLOW(>=2s): eight pages at each of this project's widths, each driven through four acts.
test("k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone", async ({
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
  "k-one-row: the phone Inbox keeps its list bar, reading strip and selection to one line @phone @phone-only",
  async ({ page, scene }) => {
    await expectPhoneInboxOneRow(page, scene);
  }
);

phoneOptionsTest(
  "k-bar: the phone Inbox lists its controls in Options and badges three narrowings @phone @phone-only",
  async ({ page, scene }) => {
    await expectPhoneInboxBar(page, scene);
  }
);
