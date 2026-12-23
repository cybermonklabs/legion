/** The shared table controls under a reader's pointer or keyboard: where chips and pickers draw,
 *  how their panels scroll, and where focus goes when a control or selected row disappears.
 *
 *  @stack real seeds enough live rows to fill and scroll the lists and their pickers, then checks
 *  focus and layout as writes, held reads, and live updates change the rows and controls the
 *  reader can reach */
import { IDEMPOTENCY_KEY_COMMITTED, ISSUE_STATUSES } from "@legion/contracts";
import type { JSHandle, Locator, Request, Route } from "@playwright/test";
import { CONTROL, NARROW_BELOW } from "../web/src/components/control-names";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { agentRow, plannerSession, seedAgents, setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createNamedVersion,
  createPriority,
  createProject,
  editArtifact,
  getArtifact,
  getMyState,
  patchIssue,
  putIssueState,
  putProjectDefaultRepository,
  resolveAsk,
  resolveComment,
} from "./api";
import { openAskRecipients, pressMenuItem } from "./ask-card";
import { seedDeliveryFixture, seedSessionGroupsFixture } from "./delivery-seed";
import { connectedDot, documentEditor } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  control,
  controlRow,
  displayTrigger,
  filterPicker,
  listOf,
  listTrigger,
  openFilterPanel,
  pickFromList,
  rowControls,
} from "./filters";
import { focusHolder } from "./focus";
import { nextFrames, resizeTo, settledScrollTop } from "./frames";
import { functionInPage } from "./function-in-page";
import { drawer, peekTrigger, seedAsk } from "./inbox-drawer";
import { hidePhoneOptions, showPhoneOptions } from "./inbox-filter";
import {
  askCard,
  askControls,
  backToList,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { asSession, isThreadRow, seedCommentThread } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, presetChooser, presetMenu } from "./issue-page";
import { focusThePage } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { rowSnooze } from "./keyboard-inbox";
import { modKey } from "./keyboard-palette";
import {
  BESIDE_THE_PAGE,
  COLUMN_WIDTHS,
  type ColumnAsk,
  columnProblems,
  NAVIGATION_DRAWER,
  PHONE_SIZE,
} from "./page-column";
import { sql } from "./psql";
import { hasReadingPane, isPhone } from "./reading-pane";
import { navigateInApp } from "./sends";
import { expandedState, settledState, settledValue } from "./settled";
import {
  closeControlPanel,
  MORE_CHIPS,
  openIssuesTab,
  openSurface,
  REMOVE_CHIP,
  resetScroll,
  SURFACE_SESSION,
  seedPhoneBar,
  seedSurfaces,
  setBoardLanes,
  topOf,
} from "./table-controls";
import {
  chipNames,
  chipsInLineAndPanel,
  cutInChipsLine,
  DELIVERY_WINDOW,
  focusedRowOf,
  focusOutcome,
  focusPlace,
  seedRealStackSurfaces,
  settledChipsLine,
  shownOf,
  sidewaysScrollers,
  WHEEL_STILL_FRAMES,
} from "./table-controls-real";
import { expect, type Page, test } from "./test";

async function seedLongInbox(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const priorities = [0, 1, 2, 3] as const;
  const urgencies = ["blocking", "high", "med", "low"] as const;
  for (let index = 0; index < 22; index++) {
    const issue = await createIssue({ project: "CORE", title: `Long inbox item ${index}` });
    await patchIssue(issue.key, { priority: priorities[index % 4] });
    await createAsk(
      issue.key,
      { question: `Item ${index}: what is the rule?`, urgency: urgencies[index % 4] },
      SURFACE_SESSION
    );
  }
}

const NINE_NARROWINGS =
  "/?priority=P0,P1,P2&urgency=blocking,high,med&type=question,approval&project=CORE";

// SLOW(>=2s): twenty-two seeded questions, read at three widths with and without nine narrowings.
test("however many narrowings are on, the Inbox's bar stays one line at every width, its chips behind +N more or, below 640 px, in its Filter panel", async ({
  page,
}) => {
  await seedLongInbox();
  const firstRow = page.locator("[data-inbox-row]").first();
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(rowControls(main), CONTROL.panelTrigger);
  const readings: string[] = [];
  const over: string[] = [];
  const sideways: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;
    await page.goto("/");
    await expect(firstRow).toBeVisible();
    await resetScroll(page, firstRow);
    // The first item was waited for and the scroll reset above, so its top is the layout's.
    const plain = await topOf(firstRow);

    await page.goto(NINE_NARROWINGS);
    await expect(firstRow).toBeVisible();
    await showPhoneOptions(page);
    await expect(trigger, `${at}: Filter does not count nine`).toHaveAccessibleName("Filter · 9");
    // Filter's count was waited for above, so the bar is drawn, and its width follows the
    // viewport this turn set at its top.
    const width = await row.evaluate((node) => node.getBoundingClientRect().width);
    let split: string;
    if (width >= NARROW_BELOW) {
      const chips = await chipsInLineAndPanel(row, 9, at);
      split = `${chips.line.length} chips in the line and ${chips.panel.length} behind +N more`;
    } else {
      if (isPhone(page)) {
        await expect(row.getByRole("button", { name: "Inbox options" })).toHaveAttribute(
          "aria-description",
          "9 active filters"
        );
      } else {
        await expect(trigger, `${at}: Filter's badge`).toHaveText("9");
      }
      await expect(
        control(row, CONTROL.chip),
        `${at}: chips stand in the narrow bar's line`
      ).toHaveCount(0);
      const panel = await openFilterPanel(page, main);
      await expect(
        panel.getByRole("button", { name: REMOVE_CHIP }),
        `${at}: the Filter panel does not list the nine narrowings`
      ).toHaveCount(9);
      await closeControlPanel(main);
      split = "no chip in the line, nine in the Filter panel";
    }
    const scrolling = await row.evaluate(sidewaysScrollers);
    sideways.push(...scrolling.map((box) => `${at}: ${box}`));
    await resetScroll(page, firstRow);
    // The nine narrowings were read and the scroll reset above, so this is the narrowed layout.
    const narrowed = await topOf(firstRow);
    const where = `${at}, a ${Math.round(width)}px bar: nine narrowings moved the first item from ${Math.round(plain)}px to ${Math.round(narrowed)}px`;
    readings.push(`${where}, with ${split}`);
    if (Math.abs(narrowed - plain) > 1) over.push(where);
  }
  await test.info().attach("first item with and without nine narrowings", {
    body: readings.join("\n"),
    contentType: "text/plain",
  });
  expect(over, over.join("; ")).toEqual([]);
  expect(sideways, `${sideways.join("; ")} scroll sideways in the Inbox's bar`).toEqual([]);
});

const BOARD_LABELS = ["alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf"];

// SLOW(>=2s): four seeded issues, read at three widths with and without nine narrowings.
test("however many narrowings are on, the Board's bar stays one line at every width, its chips behind +N more or, below 640 px, in its Filter panel", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  let first = "";
  for (const title of ["Rollout one", "Rollout two", "Rollout three", "Rollout four"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { labels: BOARD_LABELS, status: "todo" });
    await createAsk(issue.key, { question: `${title}: what is the rule?` }, SURFACE_SESSION);
    if (first === "") first = issue.key;
  }
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(row, CONTROL.panelTrigger);
  const firstCard = page.locator("[data-board-card]").first();
  const nine = `/projects/CORE/issues?${BOARD_LABELS.map((label) => `label=${label}`).join("&")}&q=Rollout&needs-you=1`;
  const readings: string[] = [];
  const over: string[] = [];
  const sideways: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;
    await openSurface(page, "project Board", { issue: first, project: "CORE" });
    await resetScroll(page, firstCard);
    // `openSurface` waited for the first card, and the scroll is reset, so this is the layout.
    const plain = await topOf(firstCard);

    await page.goto(nine);
    await expect(firstCard).toBeVisible();
    await closeControlPanel(main);
    await expect(
      page.getByRole("dialog", { name: "Filter" }),
      `${at}: the Board's Filter panel stayed open over the row`
    ).toHaveCount(0);
    await expect(trigger, `${at}: Filter does not count nine`).toHaveAccessibleName("Filter · 9");
    // Filter's count was waited for above, so the bar is drawn, and its width follows the
    // viewport this turn set at its top.
    const width = await row.evaluate((node) => node.getBoundingClientRect().width);
    let split: string;
    if (width >= NARROW_BELOW) {
      const chips = await chipsInLineAndPanel(row, 9, at);
      split = `${chips.line.length} chips in the line and ${chips.panel.length} behind +N more`;
    } else {
      await expect(trigger, `${at}: Filter's badge`).toHaveText("9");
      await expect(
        control(row, CONTROL.chip),
        `${at}: chips stand in the narrow bar's line`
      ).toHaveCount(0);
      const panel = await openFilterPanel(page, main);
      await expect(
        panel.getByRole("button", { name: REMOVE_CHIP }),
        `${at}: the Filter panel does not list the nine narrowings`
      ).toHaveCount(9);
      await closeControlPanel(main);
      split = "no chip in the line, nine in the Filter panel";
    }
    const scrolling = await row.evaluate(sidewaysScrollers);
    sideways.push(...scrolling.map((box) => `${at}: ${box}`));
    await resetScroll(page, firstCard);
    // The nine narrowings were read and the scroll reset above, so this is the narrowed layout.
    const narrowed = await topOf(firstCard);
    const where = `${at}, a ${Math.round(width)}px bar: nine narrowings moved the Board's first card from ${Math.round(plain)}px to ${Math.round(narrowed)}px`;
    readings.push(`${where}, with ${split}`);
    if (Math.abs(narrowed - plain) > 1) over.push(where);
  }
  await test.info().attach("first card with and without nine narrowings", {
    body: readings.join("\n"),
    contentType: "text/plain",
  });
  expect(over, over.join("; ")).toEqual([]);
  expect(sideways, `${sideways.join("; ")} scroll sideways in the Board's row`).toEqual([]);
});

const READING_WIDTHS = [
  { height: 900, width: 1440 },
  { height: 800, width: 1280 },
  { height: 1024, width: 768 },
  { height: 800, width: 640 },
  { height: 664, width: 390 },
];

async function chipsLeaveLine(row: Locator, where: string): Promise<boolean> {
  const page = row.page();
  await showPhoneOptions(page);
  await expect(
    control(rowControls(page.getByTestId("main-content")), CONTROL.panelTrigger)
  ).toHaveAccessibleName(/^Filter · \d+$/);
  // The trigger's count was waited for above, so the bar is drawn, and it takes its layout from
  // its own width before it first paints: the width read here is the one it chose by.
  const width = await row.evaluate((node) => node.getBoundingClientRect().width);
  if (width >= NARROW_BELOW) return false;
  await expect(
    control(row, CONTROL.chip),
    `${where}: chips stand in the narrow bar's line`
  ).toHaveCount(0);
  return true;
}

// SLOW(>=2s): twenty-two seeded questions, the bar's keyboard order walked at five widths.
test("a chip of the Inbox's bar that has the keyboard focus is shown whole, with its whole name, at every width, and where no whole chip fits +N more stands alone and lists every chip @webkit", async ({
  page,
}) => {
  await seedLongInbox();
  const row = controlRow(page.getByTestId("main-content"));
  const more = row.getByRole("button", { name: MORE_CHIPS });
  const focusedChip = (within: string, shown: JSHandle<typeof shownOf>) =>
    page.evaluate(
      ({ selector, shown }) => {
        const focused = document.activeElement;
        if (!(focused instanceof HTMLElement)) return null;
        if (focused.closest(selector) === null) return null;
        if (focused.getAttribute("data-control") !== "chip") return { chip: false } as const;
        const name = focused.querySelector(".truncate");
        return {
          chip: true,
          label: focused.getAttribute("aria-label") ?? "",
          nameCut: name !== null && name.scrollWidth > name.clientWidth + 1,
          ...shown(focused),
        } as const;
      },
      { selector: within, shown }
    );
  const cut: string[] = [];
  const walks: string[] = [];
  const look = (
    where: string,
    reading: { label: string; nameCut: boolean; shown: number; width: number }
  ) => {
    const holder = `${where}: "${reading.label}" has the focus`;
    if (reading.shown < reading.width - 1) {
      cut.push(
        `${holder} and ${Math.round(reading.shown)} of its ${Math.round(reading.width)}px are shown`
      );
    } else if (reading.nameCut) {
      cut.push(`${holder} and its name is cut short`);
    }
  };
  for (const size of READING_WIDTHS) {
    const where = `${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto(NINE_NARROWINGS);
    const shown = await functionInPage(page, shownOf);
    if (await chipsLeaveLine(row, where)) continue;
    const chips = await chipsInLineAndPanel(row, 9, where);
    const moreName = `${chips.panel.length} more ${chips.panel.length === 1 ? "filter" : "filters"}`;
    // Every chip the line draws shows its whole words, focused or not.
    const cutInLine = await row.evaluate((node) =>
      [...node.querySelectorAll('[data-chip-strip] [data-control="chip"]')]
        .filter((chip) => {
          const words = chip.querySelector(".truncate");
          return words !== null && words.scrollWidth > words.clientWidth + 1;
        })
        .map((chip) => chip.getAttribute("aria-label") ?? "")
    );
    for (const label of cutInLine) cut.push(`${where}: the line draws "${label}" cut short`);
    await control(row, CONTROL.panelTrigger).first().focus();
    const walked: string[] = [];
    for (let press = 0; press < 20; press++) {
      await page.keyboard.press("Tab");
      // The Tab moves the focus while the browser handles the press, and nothing in the row
      // scrolls or moves when a control takes it, so the instant after it is what the reader sees.
      const reading = await focusedChip('[data-control="control-row"]', shown);
      if (reading === null) break;
      if (!reading.chip) continue;
      walked.push(reading.label);
      look(where, reading);
    }
    expect(walked, `${where}: the Tab key walks ${walked.join(", ")} in the chips line`).toEqual(
      chips.panel.length === 0 ? chips.line : [...chips.line, moreName]
    );
    const listed: string[] = [];
    if (chips.panel.length > 0) {
      await more.focus();
      await page.keyboard.press("Enter");
      const panel = page.getByRole("dialog", { exact: true, name: moreName });
      await expect(
        panel.getByRole("button").first(),
        `${where}: Enter on ${moreName} put the focus on no chip of its panel`
      ).toBeFocused();
      for (let press = 0; press < 12; press++) {
        // The panel took the focus above, and each Tab moves it at once, to the panel's next chip
        // or past the last onto `+N more`, so the instant after it is what the reader sees.
        const reading = await focusedChip('[role="dialog"]', shown);
        if (reading === null) break;
        if (reading.chip) {
          listed.push(reading.label);
          look(where, reading);
        }
        await page.keyboard.press("Tab");
      }
      await expect(
        panel,
        `${where}: Tab past the last chip of ${moreName} left its panel open`
      ).toHaveCount(0);
    }
    expect(
      listed,
      `${where}: the Tab key walks ${listed.join(", ")} in the panel of ${moreName}`
    ).toEqual(chips.panel);
    walks.push(`${where}: ${walked.join(", ")}; in its panel ${listed.join(", ")}`);
  }
  await test.info().attach("the Inbox's chips walked by the Tab key", {
    body: walks.join("\n"),
    contentType: "text/plain",
  });
  expect(cut, cut.join("; ")).toEqual([]);
});

// SLOW(>=2s): twenty-two seeded questions, read at five widths.
test("Clear filters stays in view in the Inbox's bar however many narrowings are on, wherever the bar is 640 px wide or wider, and is not drawn below", async ({
  page,
}) => {
  await seedLongInbox();
  const row = controlRow(page.getByTestId("main-content"));
  const hidden: string[] = [];
  for (const size of READING_WIDTHS) {
    const where = `${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto(NINE_NARROWINGS);
    const clear = row.getByRole("button", { exact: true, name: "Clear filters" });
    if (await chipsLeaveLine(row, where)) {
      await expect(clear, `${where}: Clear filters stands in the narrow bar`).toHaveCount(0);
      continue;
    }
    await settledChipsLine(row, 9, where);
    await expect(clear).toHaveCount(1);
    const shown = await functionInPage(page, shownOf);
    // The nine chips and Clear filters were waited for above; how much of it shows is the reading.
    const reading = await clear.evaluate((button, shown) => shown(button), shown);
    if (reading.shown < reading.width - 1) {
      hidden.push(
        `${size.width}x${size.height}: ${Math.round(reading.shown)} of Clear filters' ${Math.round(reading.width)}px are in view`
      );
    }
  }
  expect(hidden, hidden.join("; ")).toEqual([]);
});

const SEVENTEEN_NARROWINGS = `/?${[
  "priority=P0,P1,P2,P3",
  "urgency=blocking,high,med,low",
  "type=question,decision,approval,comment,message",
  "project=CORE,EDGE,MESH,PIER",
].join("&")}`;

// SLOW(>=2s): twenty-two seeded questions, the bar's chips read at five widths with the panel of
test("the Inbox's chips that the line has no room for are listed behind one +N more, each drawn once, and a pointer takes one off from its panel, at every width its line draws chips @webkit", async ({
  page,
}) => {
  await seedLongInbox();
  const row = controlRow(page.getByTestId("main-content"));
  const more = row.getByRole("button", { name: MORE_CHIPS });
  const readings: string[] = [];
  for (const size of READING_WIDTHS) {
    const where = `${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto("/?priority=P0");
    if (await chipsLeaveLine(row, where)) continue;
    await expect(
      row.getByRole("button", { exact: true, name: "Remove Priority: P0 filter" })
    ).toBeVisible();
    await expect(more, `${where}: one chip, which the line holds, draws +N more`).toHaveCount(0);

    await page.goto(SEVENTEEN_NARROWINGS);
    await expect(more, `${where}: seventeen chips draw no +N more`).toBeVisible();
    const name = (await more.getAttribute("aria-label")) ?? "";
    const line = await chipNames(row);
    const cut = await row.evaluate(cutInChipsLine, await functionInPage(page, shownOf));
    expect(cut, `${where}: the chips line cuts ${cut.join(", ")}`).toEqual([]);
    await more.click();
    const panel = page.getByRole("dialog", { exact: true, name });
    await expect(panel, `${where}: ${name} opened no panel named for it`).toBeVisible();
    await expect(
      panel.getByRole("button").first(),
      `${where}: the panel of ${name} opened with the focus elsewhere`
    ).toBeFocused();
    const listed = await chipNames(panel);
    expect(
      `${line.length + listed.length} chips, ${new Set([...line, ...listed]).size} of them named once, ${listed.length} in the panel`,
      `${where}: the line draws ${line.join(", ")} and the panel of ${name} lists ${listed.join(", ")}`
    ).toBe(`17 chips, 17 of them named once, ${name.split(" ")[0]} in the panel`);
    await page.keyboard.press("Escape");
    await expect(panel, `${where}: Escape left the panel of ${name} open`).toHaveCount(0);
    await expect(more, `${where}: Escape did not hand the focus back to ${name}`).toBeFocused();
    readings.push(`${where}: ${line.length} chips in the line, and ${name} listing the rest`);
  }

  await page.setViewportSize({ height: 800, width: 1280 });
  await page.goto(SEVENTEEN_NARROWINGS);
  await expect(more, "1280x800: seventeen chips draw no +N more").toBeVisible();
  await more.click();
  const panel = page.getByRole("dialog", { name: MORE_CHIPS });
  const last = panel.getByRole("button", { exact: true, name: "Remove Project: PIER filter" });
  await expect(
    last,
    "1280x800: the panel does not list the last chip, Project: PIER"
  ).toBeVisible();
  await last.click();
  await expect(last, "1280x800: pressing Project: PIER in the panel left it drawn").toHaveCount(0);
  await expect
    .poll(() => new URL(page.url()).searchParams.get("project"), {
      message: "1280x800: the address kept PIER in ?project=",
    })
    .toBe("CORE,EDGE,MESH");
  expect(
    new URL(page.url()).searchParams.get("priority"),
    "1280x800: the press took the priorities"
  ).toBe("P0,P1,P2,P3");
  await expect(
    panel.getByRole("button").last(),
    "1280x800: the focus left the panel when Project: PIER was taken off"
  ).toBeFocused();
  readings.push("1280x800: Project: PIER taken off from the panel of +N more");
  await test.info().attach("the row's chips and the panel of its +N more", {
    body: readings.join("\n"),
    contentType: "text/plain",
  });
});

async function focusInRow(
  row: Locator
): Promise<{ where: "chip" | "trigger" | "clear" | "elsewhere"; label: string; whole: boolean }> {
  const shown = await functionInPage(row.page(), shownOf);
  return row.evaluate(
    (root, { more, shown }) => {
      const focused = document.activeElement;
      const panel = focused?.closest('[role="dialog"]')?.getAttribute("aria-label") ?? "";
      const inPanel = new RegExp(more).test(panel) || panel === "Inbox options";
      if (!(focused instanceof HTMLElement) || !(root.contains(focused) || inPanel)) {
        return { where: "elsewhere", label: focused?.tagName ?? "nothing", whole: false } as const;
      }
      const reading = shown(focused);
      const whole = reading.shown >= reading.width - 1;
      const label = focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? "";
      const control = focused.getAttribute("data-control");
      if (control === "chip") return { where: "chip", label, whole } as const;
      const atTrigger =
        control === "panel-trigger" || focused.getAttribute("aria-label") === "Inbox options";
      if (atTrigger) return { where: "trigger", label, whole } as const;
      if (label === "Clear filters") return { where: "clear", label, whole } as const;
      return { where: "elsewhere", label, whole } as const;
    },
    { more: MORE_CHIPS.source, shown }
  );
}

const CHIP_FOCUS_SURFACES = [
  { chips: 9, name: "Inbox", path: NINE_NARROWINGS },
  {
    chips: 4,
    name: "project List",
    path: "/projects/CORE/issues?label=frontend&q=Rollout&needs-you=1&unread=1&unclaimed=1",
  },
] as const;

// SLOW(>=2s): two pages at two widths, every chip of each taken off from the keyboard.
test("a chip taken off from the keyboard hands the focus to the next chip, then the previous, then the filter trigger, and Clear filters hands it to the trigger", async ({
  page,
}) => {
  await seedLongInbox();
  const scene = await seedSurfaces();
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const chips = control(row, CONTROL.chip);
  const more = row.getByRole("button", { name: MORE_CHIPS });
  const panel = page.getByRole("dialog", { name: MORE_CHIPS });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const surface of CHIP_FOCUS_SURFACES) {
      const where = `${surface.name} at ${size.width}x${size.height}`;
      if (surface.name === "project List") await openSurface(page, "project List", scene);
      await page.goto(surface.path);
      // A narrow bar puts removal controls in the Filter panel. Check both directions of
      // the focus transfer and remove the last chip to check the transfer to the first field.
      const barWidth = await row.evaluate((node) => node.getBoundingClientRect().width);
      if (barWidth < NARROW_BELOW) {
        if (surface.name === "Inbox") await showPhoneOptions(page);
        const trigger = control(rowControls(main), CONTROL.panelTrigger);
        await expect(
          trigger,
          `${where}: the trigger does not count the narrowings`
        ).toHaveAccessibleName(`Filter · ${surface.chips}`);
        await expect(chips, `${where}: chips stand in the narrow bar's line`).toHaveCount(0);
        await expect(
          row.getByRole("button", { exact: true, name: "Clear filters" }),
          `${where}: Clear filters stands in the narrow bar`
        ).toHaveCount(0);
        await trigger.focus();
        await page.keyboard.press("Enter");
        const filters = page.getByRole("dialog", { name: /^Filter$/ });
        const listed = filters.getByRole("button", { name: REMOVE_CHIP });
        await expect(
          listed,
          `${where}: the Filter panel does not list every narrowing`
        ).toHaveCount(surface.chips);
        // The panel's count of listed chips was waited for above, so the names read here are
        // those of the panel the press opened.
        let order = await chipNames(filters);
        for (let turn = 0; order.length > 0; turn++) {
          const key = turn === 1 ? "Space" : "Enter";
          const index = turn === 0 ? order.length - 1 : 0;
          const taken = order[index] ?? "";
          const chip = filters.getByRole("button", { exact: true, name: taken });
          await chip.focus();
          await page.keyboard.press(key);
          await expect(
            chip,
            `${where}: ${key} on "${taken}" in the Filter panel took it not off`
          ).toHaveCount(0);
          order = order.filter((name) => name !== taken);
          const next = order[index] ?? order[index - 1];
          const landed = () =>
            page.evaluate(() => {
              const focused = document.activeElement;
              return {
                label: (focused?.getAttribute("aria-label") ?? focused?.textContent ?? "").trim(),
                panel: focused?.closest('[role="dialog"]')?.getAttribute("aria-label") ?? "",
              };
            });
          const right = (focus: { label: string; panel: string }) =>
            focus.panel === "Filter" &&
            (next === undefined ? !REMOVE_CHIP.test(focus.label) : focus.label === next);
          const settled = await expect
            .poll(async () => right(await landed()), { timeout: 2_000 })
            .toBe(true)
            .then(() => true)
            .catch(() => false);
          if (!settled) {
            // The poll above gave up after two seconds, so this reads where the focus stood when
            // it did, for the line the failure records.
            const focus = await landed();
            wrong.push(
              `${where}: after ${key} took "${taken}" off in the Filter panel the focus is on "${focus.label}"${focus.panel === "Filter" ? "" : ", outside the panel"}, not on ${next === undefined ? "the panel's first field" : `"${next}"`}`
            );
          }
        }
        await expect(filters, `${where}: the Filter panel shut as its chips went`).toHaveCount(1);
        await page.keyboard.press("Escape");
        await expect(filters).toHaveCount(0);
        continue;
      }
      const drawn = await chipsInLineAndPanel(row, surface.chips, where);
      let order = [...drawn.line, ...drawn.panel];
      for (let removal = 0; removal < 20 && order.length > 0; removal++) {
        const key = ["Enter", "Space", "Delete"][removal] ?? "Enter";
        const line = await chipNames(row);
        const fromPanel = removal >= 2 && order.length > line.length;
        const index = fromPanel ? line.length : removal === 0 ? line.length - 1 : 0;
        const taken = (fromPanel ? order[index] : line[index]) ?? "";
        const target = (fromPanel ? panel : row).getByRole("button", { exact: true, name: taken });
        const place = fromPanel ? " in the panel of +N more" : "";
        if (fromPanel && (await expandedState(`${where}: +N more`, more)) === "shut") {
          await more.focus();
          await page.keyboard.press("Enter");
        }
        await target.focus();
        await page.keyboard.press(key);
        const gone = page.getByRole("button", { exact: true, name: taken });
        const took = await expect(gone)
          .toHaveCount(0, { timeout: 5_000 })
          .then(() => true)
          .catch(() => false);
        let used = key;
        if (!took) {
          wrong.push(`${where}: ${key} on "${taken}"${place} took no chip off`);
          await target.focus();
          await page.keyboard.press("Enter");
          await expect(gone).toHaveCount(0);
          used = "Enter";
        }
        order = order.filter((name) => name !== taken);
        const lineAfter = await chipNames(row);
        const listedAfter = await chipNames(panel);
        const shown = [...lineAfter, ...listedAfter];
        if (shown.join("\n") !== order.slice(0, shown.length).join("\n")) {
          wrong.push(
            `${where}: after ${used} took "${taken}" off${place} the row draws ${shown.join(", ")}, not the first of ${order.join(", ")}`
          );
        }
        const standing = fromPanel && listedAfter.length > 0;
        const among = standing ? listedAfter : lineAfter;
        const at = standing ? 0 : index;
        const next = among[at] ?? among[at - 1];
        const expected =
          next === undefined
            ? { where: "trigger", label: "the filter trigger" }
            : { where: "chip", label: next };
        // The chip's going was waited for above, and `ControlRow` hands the focus on in that
        // commit's layout effect, so the focus read is where the removal left it.
        const focus = await focusInRow(row);
        const right =
          focus.where === expected.where &&
          (expected.where === "trigger" || focus.label === expected.label);
        if (!right) {
          wrong.push(
            `${where}: after ${used} took "${taken}" off${place} the focus is on ${focus.where === "elsewhere" ? `${focus.label}, outside the row's controls` : `"${focus.label}"`}, not on ${expected.where === "chip" ? `"${expected.label}"` : expected.label}`
          );
        } else if (!focus.whole) {
          wrong.push(`${where}: after ${used} the focused "${focus.label}" is not shown whole`);
        }
      }
      if (order.length > 0) wrong.push(`${where}: 20 removals left ${order.join(", ")} on`);
      await page.goto(surface.path);
      const clear = row.getByRole("button", { exact: true, name: "Clear filters" });
      await clear.focus();
      await page.keyboard.press("Enter");
      await expect(chips, `${where}: Clear filters left chips on`).toHaveCount(0);
      // The count above saw Clear filters' commit, and `ControlRow` hands the focus on in that
      // commit's layout effect, so the focus read is where the press left it.
      const focus = await focusInRow(row);
      if (focus.where !== "trigger") {
        wrong.push(
          `${where}: after Clear filters the focus is on ${focus.where === "elsewhere" ? `${focus.label}, outside the row's controls` : `"${focus.label}"`}, not on the filter trigger`
        );
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two pages at two widths, each page's selection bar taken away from the keyboard.
test("the selection bar gone from the keyboard hands the focus to the row marked last, or after a snooze to the row after the snoozed rows, never the body, on the Inbox and the project List @webkit", async ({
  page,
}) => {
  await seedLongInbox();
  const scene = await seedSurfaces();
  for (let index = 0; index < 40; index++) {
    await createIssue({ project: "CORE", title: `Far row ${index}` });
  }
  const main = page.getByTestId("main-content");
  const wrong: string[] = [];
  const focusNow = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { label: focused?.tagName ?? "nothing", whole: false };
      }
      const own = focused.getBoundingClientRect();
      let top = 0;
      let bottom = window.innerHeight;
      let left = 0;
      let right = window.innerWidth;
      for (let box = focused.parentElement; box !== null; box = box.parentElement) {
        const style = getComputedStyle(box);
        const clip = box.getBoundingClientRect();
        if (style.overflowY !== "visible") {
          top = Math.max(top, clip.top);
          bottom = Math.min(bottom, clip.bottom);
        }
        if (style.overflowX !== "visible") {
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
        }
      }
      const whole =
        own.top >= top - 1 &&
        own.bottom <= bottom + 1 &&
        own.left >= left - 1 &&
        own.right <= right + 1;
      const label = focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? "";
      return { label: label === "" ? focused.tagName : label, whole };
    });
  const focusOn = async (where: string, after: string, wanted: string) => {
    const landed = await expect
      .poll(async () => (await focusNow()).label)
      .toBe(wanted)
      .then(() => true)
      .catch(() => false);
    // The poll above waited until the focus landed or its timeout ran out, so this is where the
    // focus settled.
    const focus = await focusNow();
    if (!landed) {
      wrong.push(`${where}: after ${after} the focus is on ${focus.label}, not on "${wanted}"`);
    } else if (!focus.whole) {
      wrong.push(`${where}: after ${after} the focused "${wanted}" is not in view`);
    }
  };
  const scrollAbove = (row: Locator) =>
    row.evaluate((node) => {
      const by = node.getBoundingClientRect().bottom + 16;
      for (let box = node.parentElement; box !== null; box = box.parentElement) {
        const { overflowY } = getComputedStyle(box);
        if (
          (overflowY === "auto" || overflowY === "scroll") &&
          box.scrollHeight > box.clientHeight
        ) {
          box.scrollTop += by;
          return;
        }
      }
      window.scrollBy(0, by);
    });
  const mark = async (box: Locator) => {
    await box.focus();
    await page.keyboard.press("Space");
    await expect(box).toBeChecked();
  };
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);

    let where = `Inbox at ${size.width}x${size.height}`;
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows.nth(3), `${where}: fewer than four rows`).toBeVisible();
    const inboxBar = page.getByRole("toolbar", { name: "Selected rows" });
    const inboxBox = (index: number) => rows.nth(index).getByRole("checkbox").first();
    const inboxClear = inboxBar.getByRole("button", { exact: true, name: "Clear selection" });
    await mark(inboxBox(2));
    await mark(inboxBox(1));
    await expect(inboxBar).toContainText("2 selected");
    await scrollAbove(rows.nth(1));
    await inboxClear.focus();
    await page.keyboard.press("Enter");
    await expect(inboxBar, `${where}: Clear selection left the bar up`).toHaveCount(0);
    await focusOn(
      where,
      "Enter on Clear selection",
      (await inboxBox(1).getAttribute("aria-label")) ?? ""
    );
    await mark(inboxBox(0));
    await mark(inboxBox(3));
    await scrollAbove(rows.nth(3));
    await inboxClear.focus();
    await page.keyboard.press("Escape");
    await expect(inboxBar, `${where}: Escape from the bar left the bar up`).toHaveCount(0);
    await focusOn(
      where,
      "Escape from the bar's Clear selection",
      (await inboxBox(3).getAttribute("aria-label")) ?? ""
    );
    await mark(inboxBox(2));
    await mark(inboxBox(1));
    const afterMarked = (await rows.nth(3).getAttribute("data-inbox-row")) ?? "";
    const picker = listTrigger(inboxBar, "Snooze selected asks");
    await picker.focus();
    await pickFromList(picker, "Later today");
    await expect(inboxBar, `${where}: the snooze left the bar up`).toHaveCount(0);
    const handedTo = () =>
      page.evaluate(() => {
        const focused = document.activeElement;
        const top = focused?.getBoundingClientRect().top ?? -1;
        return {
          row: focused?.getAttribute("data-inbox-row") ?? focused?.tagName ?? "nothing",
          seen: top >= 0 && top < window.innerHeight,
        };
      });
    const landed = await expect
      .poll(async () => (await handedTo()).row, { timeout: 2_000 })
      .toBe(afterMarked)
      .then(() => true)
      .catch(() => false);
    // The poll above waited for the hand-off to land, so this reads where it settled.
    const handed = await handedTo();
    if (!landed) {
      wrong.push(
        `${where}: after a snooze took the marked rows away the focus is on ${handed.row}, not on the row after them`
      );
    } else if (!handed.seen) {
      wrong.push(
        `${where}: after a snooze took the marked rows away their next row is not in view`
      );
    }
    const trigger = isPhone(page)
      ? page
          .getByTestId("inbox-list")
          .getByRole("heading", { level: 2 })
          .getByRole("button")
          .first()
      : control(controlRow(main), CONTROL.panelTrigger).first();
    await mark(inboxBox(1));
    await trigger.focus();
    await page.keyboard.press("Escape");
    await expect(inboxBar, `${where}: Escape on a control outside the bar left it up`).toHaveCount(
      0
    );
    // The bar was waited gone above, and for a key press its hand-off lands with that commit, so
    // this reads where the Escape left the focus.
    if (!(await trigger.evaluate((node) => node === document.activeElement))) {
      // The check above found the focus off the trigger, and this names where it went instead.
      const focus = await focusNow();
      wrong.push(`${where}: Escape on a control outside the bar moved the focus to ${focus.label}`);
    }
    const handRow = inboxRow(page, afterMarked);
    await handRow.focus();
    await page.keyboard.press("x");
    await expect(
      handRow.getByRole("checkbox").first(),
      `${where}: x marked another row than the focused one`
    ).toBeChecked();
    await expect(inboxBar).toContainText("1 selected");
    await page.keyboard.press("x");
    await expect(inboxBar, `${where}: x on the only marked row left the bar up`).toHaveCount(0);
    // The bar was waited gone above, and for a key press its hand-off lands with that commit, so
    // this reads where the `x` left the focus.
    if (!(await handRow.evaluate((node) => node === document.activeElement))) {
      // The check above found the focus off the row, and this names where it went instead.
      const focus = await focusNow();
      wrong.push(`${where}: x on the focused row moved the focus to ${focus.label}, off the row`);
    }

    where = `project List at ${size.width}x${size.height}`;
    await openSurface(page, "project List", scene);
    const issueRows = page.locator("[data-issue-row]");
    await expect(issueRows.nth(2), `${where}: fewer than three rows`).toBeVisible();
    const listBar = page.getByRole("toolbar", { name: "Selected issues" });
    const second = await issueRows.nth(1).getAttribute("data-issue-row");
    const third = await issueRows.nth(2).getAttribute("data-issue-row");
    await mark(page.getByRole("checkbox", { exact: true, name: `Select ${third}` }));
    await mark(page.getByRole("checkbox", { exact: true, name: `Select ${second}` }));
    await expect(listBar).toContainText("2 selected");
    await scrollAbove(issueRows.nth(1));
    await listBar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    await page.keyboard.press("Enter");
    await expect(listBar, `${where}: Clear selection left the bar up`).toHaveCount(0);
    await focusOn(where, "Enter on Clear selection", `Select ${second}`);
    const listBox = page.getByTestId("issues-table-scroll");
    await mark(page.getByRole("checkbox", { exact: true, name: `Select ${second}` }));
    await listBox.evaluate((node) => {
      node.scrollTop = node.scrollHeight;
    });
    await expect(
      page.locator(`[data-issue-row="${second}"]`),
      `${where}: the row marked is still drawn with the list scrolled to its end`
    ).toHaveCount(0);
    await listBar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    await page.keyboard.press("Enter");
    await expect(listBar, `${where}: Clear selection left the bar up`).toHaveCount(0);
    await focusOn(
      where,
      "Enter on Clear selection with the row marked scrolled out of the drawn rows",
      `Select ${second}`
    );
    await page.goto("/projects/CORE/issues?q=Rollout");
    await expect(issueRows, `${where}: the search does not list two rows`).toHaveCount(2);
    const taken = await issueRows.nth(0).getAttribute("data-issue-row");
    const own = await issueRows.nth(1).getAttribute("data-issue-row");
    await mark(page.getByRole("checkbox", { exact: true, name: `Select ${own}` }));
    await mark(page.getByRole("checkbox", { exact: true, name: "Select every row on this page" }));
    await expect(
      page.getByRole("checkbox", { exact: true, name: `Select ${taken}` })
    ).toBeChecked();
    await expect(listBar).toContainText("2 selected");
    await listBar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    await page.keyboard.press("Enter");
    await expect(listBar, `${where}: Clear selection left the bar up`).toHaveCount(0);
    await focusOn(where, "Enter on Clear selection after a select-all", `Select ${own}`);
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two widths, a thread dismissed from the bar and moved back to the Inbox from it.
test("a thread dismissed from the selection bar, or moved back to the Inbox from it, hands the focus to the item after it or to the view's empty message, never the body", async ({
  page,
}) => {
  await seedLongInbox();
  for (const title of ["Nightly mirror", "Weekly digest"]) {
    const issue = await createIssue({ project: "CORE", title });
    await seedCommentThread(issue.key, `${title}: when does it run?`, "It moved to 03:00.");
  }
  const main = page.getByTestId("main-content");
  const rows = main.locator("[data-inbox-row]");
  const bar = main.locator(`[data-control="${CONTROL.selectionBar}"]`);
  const threads = main.locator('[data-inbox-row^="reply:"]');
  const wrong: string[] = [];
  const focused = () =>
    page.evaluate(() => {
      const element = document.activeElement;
      if (!(element instanceof HTMLElement) || element === document.body) {
        return element?.tagName ?? "nothing";
      }
      return (
        element.getAttribute("data-inbox-row") ??
        element.getAttribute("aria-label") ??
        element.textContent?.trim() ??
        element.tagName
      );
    });
  const settled = async (wanted: string) =>
    expect
      .poll(focused, { timeout: 2_000 })
      .toBe(wanted)
      .then(() => wanted)
      .catch(() => focused());
  const handOffFrom = async (id: string) => {
    const drawn = await drawnIds(main);
    const at = drawn.indexOf(id);
    return drawn[at + 1] ?? drawn[at - 1] ?? "Inbox empty state";
  };
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Inbox at ${size.width}x${size.height}`;

    await page.goto("/");
    await expect(threads, `${where}: no thread row is listed`).toHaveCount(2);
    const thread = (await threads.first().getAttribute("data-inbox-row")) ?? "";
    const next = await handOffFrom(thread);
    await threads.first().getByRole("checkbox").first().check();
    const dismiss = bar.getByRole("button", { exact: true, name: "Dismiss selected threads" });
    await dismiss.focus();
    await page.keyboard.press("Enter");
    await expect(main.locator(`[data-inbox-row="${thread}"]`)).toHaveCount(0);
    await expect(bar, `${where}: Dismiss left the bar up`).toHaveCount(0);
    const afterDismiss = await settled(next);
    if (afterDismiss !== next) {
      wrong.push(
        `${where}: after Enter on Dismiss the focus is on ${afterDismiss}, not on "${next}"`
      );
    }

    await page.goto("/?show=done");
    const back = main.locator(`[data-inbox-row="${thread}"]`);
    await expect(back, `${where}: the dismissed thread is not listed`).toHaveCount(1);
    const target = await handOffFrom(thread);
    await back.getByRole("checkbox").first().check();
    const restore = bar.getByRole("button", {
      exact: true,
      name: "Move to Inbox selected threads",
    });
    await restore.focus();
    await page.keyboard.press("Enter");
    await expect(back).toHaveCount(0);
    await expect(bar, `${where}: Move to Inbox left the bar up`).toHaveCount(0);
    await expect(rows, `${where}: Done still lists a thread`).toHaveCount(0);
    const afterRestore = await settled(target);
    if (afterRestore !== target) {
      wrong.push(
        `${where}: after Enter on Move to Inbox the focus is on ${afterRestore}, not on "${target}"`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): four pages, each opened and its one trigger read.
test("every narrowing that is no column opens from its page's one filter trigger", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await seedAgents();
  const scene = await seedSurfaces();
  await seedSessionGroupsFixture();

  const pages: { controls: string[]; name: Parameters<typeof openSurface>[1] }[] = [
    {
      controls: [
        "Filter by priority",
        "Filter by urgency",
        "Filter by type",
        "Filter by project",
        "Filter by assignee",
      ],
      name: "Inbox",
    },
    {
      controls: ["Labels", "Needs you", "Unread", "Unclaimed", "Roots only"],
      name: "project Board",
    },
    { controls: ["Filter by group", "Filter by machine", "Filter by role"], name: "Agents page" },
    { controls: ["Repository", "Session", "Priority", "Component"], name: "Delivery page" },
  ];
  for (const { controls, name } of pages) {
    const surface = await openSurface(page, name, { ...scene, deliveryQuery: "" });
    const triggers = control(controlRow(surface.root), CONTROL.panelTrigger);
    await expect(triggers, `${name} draws more than one filter trigger in its row`).toHaveCount(1);
    const panel = await openFilterPanel(page, surface.root);
    for (const label of controls) {
      await expect(
        panel
          .getByRole("button", { name: new RegExp(`^${label}`) })
          .or(panel.getByText(label, { exact: true })),
        `${name}: its panel holds no ${label}`
      ).not.toHaveCount(0);
    }
    await closeControlPanel(surface.root);
  }
});

test("selecting a row moves no row, and the bar that appears is fixed over the list", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const scene = await seedSurfaces();
  for (const name of ["Inbox", "project List"] as const) {
    const surface = await openSurface(page, name, scene);
    await resetScroll(page, surface.firstRow);
    const before = await topOf(surface.firstRow);
    await surface.select?.();
    await resetScroll(page, surface.firstRow);
    const after = await topOf(surface.firstRow);
    expect(
      after,
      `${name}: selecting a row moved the first row from ${Math.round(before)}px to ${Math.round(after)}px`
    ).toBeCloseTo(before, 0);
    const bar = control(surface.root, CONTROL.selectionBar);
    await expect(bar, `${name}: no selection bar`).toBeVisible();
    await expect(bar, `${name}: the bar does not carry the count`).toContainText("1 selected");
    expect(
      await bar.evaluate((node) => getComputedStyle(node).position),
      `${name}: the selection bar is not fixed over the list`
    ).toBe("fixed");
  }
});

// SLOW(>=2s): six issues with asks seeded, and three surfaces read at five widths and a phone's,
test("the selection bar stands centred on the column of the list it marks, clear of the Navigation, its rail and its drawer, on the project List, the Inbox and the Inbox drawer", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const scene = await seedSurfaces();
  const bar = `[data-control="${CONTROL.selectionBar}"]`;
  const desktop = (width: number) => ({ height: 900, width });
  const problems: string[] = [];
  const onPage: ColumnAsk = {
    beside: BESIDE_THE_PAGE,
    centred: true,
    column: "#main-content",
    float: bar,
  };
  for (const name of ["project List", "Inbox"] as const) {
    await resizeTo(page, desktop(1440));
    const surface = await openSurface(page, name, scene);
    await surface.select?.();
    for (const sidebar of ["shown", "collapsed"] as const) {
      if (sidebar === "collapsed") {
        await resizeTo(page, desktop(1440));
        await page.getByRole("button", { name: "Hide sidebar" }).click();
        await expect(page.getByTestId("sidebar-rail")).toBeVisible();
      }
      for (const width of COLUMN_WIDTHS) {
        await resizeTo(page, desktop(width));
        const beside = sidebar === "shown" ? "Navigation" : "the Navigation's rail";
        problems.push(
          ...(await columnProblems(
            page,
            `${name} ${width}x900, sidebar ${sidebar}`,
            onPage,
            width >= 1280 ? [beside] : []
          ))
        );
      }
    }
    await resizeTo(page, PHONE_SIZE);
    problems.push(...(await columnProblems(page, `${name} 390x844`, onPage)));
    await resizeTo(page, desktop(1440));
    await page.getByRole("button", { name: "Show sidebar" }).click();
    await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
  }
  const list = await openSurface(page, "project List", scene);
  await list.select?.();
  for (const size of [desktop(1024), PHONE_SIZE]) {
    await resizeTo(page, size);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.locator(NAVIGATION_DRAWER)).toBeVisible();
    problems.push(
      ...(await columnProblems(
        page,
        `project List ${size.width}x${size.height}, navigation drawer open`,
        {
          column: "#main-content",
          float: bar,
          under: { "the navigation drawer": NAVIGATION_DRAWER },
        },
        ["the navigation drawer"]
      ))
    );
    await page.keyboard.press("Escape");
    await expect(page.locator(NAVIGATION_DRAWER)).toHaveCount(0);
  }
  await resizeTo(page, desktop(1440));
  const inDrawer = await openSurface(page, "Inbox drawer", scene);
  await inDrawer.select?.();
  const drawerBar: ColumnAsk = {
    centred: true,
    column: '[data-testid="inbox-drawer"]',
    float: `[data-testid="inbox-drawer"] ${bar}`,
  };
  for (const size of [...COLUMN_WIDTHS.map(desktop), PHONE_SIZE]) {
    await resizeTo(page, size);
    problems.push(
      ...(await columnProblems(page, `Inbox drawer ${size.width}x${size.height}`, drawerBar))
    );
  }
  expect(problems).toEqual([]);
});

test("the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer", async ({
  page,
}) => {
  const { askId, issueKey } = await seedAsk("Ship the drawer behind a flag?");
  const markAndReadBottom = async (root: Locator, where: string) => {
    await inboxList(root).locator(`[data-inbox-row="${askId}"]`).getByRole("checkbox").check();
    const bar = root.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toBeVisible();
    await expect
      .poll(
        () => bar.evaluate((node) => window.innerHeight - node.getBoundingClientRect().bottom),
        `${where}: pixels between the selection bar and the viewport bottom`
      )
      .toBeCloseTo(16, 0);
  };

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto("/");
  await expect(readingView(page)).toHaveCount(0);
  await markAndReadBottom(page.getByTestId("main-content"), "Inbox page at 1024x768");

  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${issueKey}`);
  await peekTrigger(page).click();
  await markAndReadBottom(drawer(page), "Inbox drawer at 1440x900");
});

// SLOW(>=2s): three pages at two widths, a press in each shared control that takes away, hides or
test("no press in the shared controls drops the keyboard focus onto the page, at every width @webkit", async ({
  page,
}) => {
  test.setTimeout(150_000);
  await createProject({ key: "CORE", name: "Core" });
  const [scene] = await Promise.all([
    seedSurfaces(),
    ...Array.from({ length: 24 }, (_, index) =>
      createIssue({ project: "CORE", title: `Paged row ${index}` })
    ),
  ]);
  for (const title of ["Queued first", "Queued second"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { labels: ["legion"], status: "todo" });
  }
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const wrong: string[] = [];
  const missed = new Set<string>();
  const holdIssueWrites = async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const pattern = "**/api/v1/issues/*";
    await page.route(pattern, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      await promise;
      return route.fallback();
    });
    return { release: resolve, stop: () => page.unroute(pattern) };
  };
  const focusNow = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return focused?.tagName ?? "nothing";
      }
      const label =
        focused.getAttribute("aria-label") ??
        (focused instanceof HTMLInputElement ? focused.labels?.[0]?.textContent?.trim() : null) ??
        focused.textContent?.trim() ??
        "";
      return `"${label === "" ? focused.tagName : label}"`;
    });
  const focusOn = async (
    where: string,
    press: string,
    wanted: Locator | (() => Promise<boolean>),
    name: string
  ) => {
    if (missed.has(`${where} ${name}`)) return;
    const landed = await (typeof wanted === "function"
      ? expect.poll(wanted).toBe(true)
      : expect(wanted).toBeFocused()
    ).then(
      () => true,
      () => false
    );
    if (!landed) {
      missed.add(`${where} ${name}`);
      wrong.push(`${where}: after ${press} the focus is on ${await focusNow()}, not on ${name}`);
    }
  };

  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;

    let where = `Inbox at ${at}`;
    const thread = await createIssue({ project: "CORE", title: `Nightly mirror at ${at}` });
    await seedCommentThread(thread.key, "Is the nightly job still at 02:00?", "It moved to 03:00.");
    await page.goto("/");
    const moreOfBar = row.getByRole("button", { exact: true, name: "More" });
    const options = row.getByRole("button", { exact: true, name: "Inbox options" });
    const phone = isPhone(page);
    const opener = phone ? options : moreOfBar;
    await expect(opener, `${where}: no control opens Mark all read`).toBeVisible();
    const barWidth = phone ? 0 : await row.evaluate((node) => node.getBoundingClientRect().width);
    const narrowAt = phone || barWidth < NARROW_BELOW;
    const markAll = phone
      ? page
          .getByRole("dialog", { name: "Inbox options" })
          .getByRole("button", { name: "Mark all read" })
      : page.getByRole("menu", { name: "More" }).getByRole("menuitem", { name: "Mark all read" });
    await opener.focus();
    await page.keyboard.press("Enter");
    await expect(markAll, `${where}: no Mark all read`).toBeVisible();
    await markAll.focus();
    await page.keyboard.press("Enter");
    await expect(markAll, `${where}: Enter on Mark all read left it drawn`).toHaveCount(0);
    if (phone) {
      await focusOn(
        where,
        "Enter on Mark all read",
        page.getByRole("dialog", { name: "Inbox options" }).getByRole("button", { name: "View" }),
        "View in Inbox options"
      );
    } else if (narrowAt) {
      await focusOn(where, "Enter on Mark all read", moreOfBar, "More");
    } else {
      await expect(moreOfBar, `${where}: More stayed with nothing in it`).toHaveCount(0);
      await focusOn(
        where,
        "Enter on Mark all read",
        row.getByRole("button", { exact: true, name: "New message" }),
        "New message"
      );
    }

    if (!narrowAt) {
      await page.goto(SEVENTEEN_NARROWINGS);
      const more = row.getByRole("button", { name: MORE_CHIPS });
      await expect(more, `${where}: seventeen narrowings draw no +N more`).toBeVisible();
      const morePanel = page.getByRole("dialog", { name: MORE_CHIPS });
      const firstInPanel = morePanel.getByRole("button").first();
      await more.focus();
      await page.keyboard.press("Enter");
      await focusOn(where, "Enter on +N more", firstInPanel, "the panel's first chip");
      await page.keyboard.press("Escape");
      await expect(morePanel, `${where}: Escape left the panel of +N more open`).toHaveCount(0);
      await focusOn(where, "Escape in the panel of +N more", more, "+N more");
      await page.keyboard.press("Enter");
      await focusOn(where, "Enter on +N more again", firstInPanel, "the panel's first chip again");
      const taken = (await firstInPanel.getAttribute("aria-label")) ?? "";
      await page.keyboard.press("Enter");
      await expect(
        morePanel.getByRole("button", { exact: true, name: taken }),
        `${where}: Enter on "${taken}" in the panel of +N more left it drawn`
      ).toHaveCount(0);
      await focusOn(
        where,
        `Enter on "${taken}" in the panel of +N more`,
        firstInPanel,
        "the panel's chip now at its place"
      );
    }

    where = `project List at ${at}`;
    await page.goto("/projects/CORE/issues?size=25");
    await expect(
      page.getByRole("button", { exact: true, name: "List" }),
      `${where}: the Issues tab opened on another view than the List`
    ).toHaveAttribute("aria-pressed", "true");
    const pager = control(main, CONTROL.pager);
    await expect(pager, `${where}: the List draws no first page`).toContainText(/Page 1 of \d/);
    // The pager was waited for above until it read `Page 1 of N`, so the count of pages is drawn.
    const pages = Number(/Page 1 of (\d+)/.exec((await pager.textContent()) ?? "")?.[1] ?? "1");
    expect(pages, `${where}: the seed fills fewer than two pages`).toBeGreaterThan(1);
    for (const [step, name, last] of [
      ["Next", "Next ›", pages],
      ["Previous", "‹ Previous", 1],
    ] as const) {
      const button = pager.getByRole("button", { exact: true, name });
      await button.focus();
      for (let press = 1; press < pages; press++) {
        const to = step === "Next" ? press + 1 : pages - press;
        await page.keyboard.press("Enter");
        await expect(pager, `${where}: Enter on ${step} did not reach page ${to}`).toContainText(
          `Page ${to} of ${pages}`
        );
        await focusOn(where, `Enter on ${step} to page ${to}`, button, `"${name}"`);
      }
      await expect(button, `${where}: ${step} on page ${last} is still pressable`).toBeDisabled();
    }

    const first = await page.locator("[data-issue-row]").first().getAttribute("data-issue-row");
    const box = page.getByRole("checkbox", { exact: true, name: `Select ${first}` });
    await box.focus();
    await page.keyboard.press("Space");
    await expect(box, `${where}: Space did not mark ${first}`).toBeChecked();
    const bar = page.getByRole("toolbar", { name: "Selected issues" });
    const takeOut = bar.getByRole("button", { exact: true, name: "Take out of epic" });
    const writes = await holdIssueWrites();
    await takeOut.focus();
    await page.keyboard.press("Enter");
    await expect(
      takeOut,
      `${where}: Take out of epic is pressable while its write is out`
    ).toBeDisabled();
    await focusOn(
      where,
      "Enter on Take out of epic, while its write is out",
      takeOut,
      `"Take out of epic"`
    );
    writes.release();
    await expect(bar, `${where}: the write landed and left the bar up`).toHaveCount(0);
    await focusOn(where, "Take out of epic's write landed", box, `"Select ${first}"`);
    await writes.stop();

    const offering = page
      .locator("[data-issue-row]")
      .filter({ has: page.getByRole("button", { exact: true, name: "Start next" }) });
    await expect(
      offering.first(),
      `${where}: no row offers a Start next of its own`
    ).toBeAttached();
    const queued = await offering.first().getAttribute("data-issue-row");
    const queuedRow = page.locator(`[data-issue-row="${queued}"]`);
    const startNext = queuedRow.getByRole("button", { exact: true, name: "Start next" });
    const rank = await holdIssueWrites();
    await startNext.focus();
    await page.keyboard.press("Enter");
    await expect(
      startNext,
      `${where}: ${queued}'s Start next is pressable while its write is out`
    ).toBeDisabled();
    await focusOn(
      where,
      `Enter on ${queued}'s Start next, while its write is out`,
      startNext,
      `${queued}'s "Start next"`
    );
    rank.release();
    await expect(startNext, `${where}: Start next did not start ${queued} next`).toHaveCount(0);
    await focusOn(
      where,
      `Start next started ${queued} next`,
      () => queuedRow.evaluate((node) => node.contains(document.activeElement)),
      "that row or a control in it"
    );
    await rank.stop();

    where = `search bar at ${at}`;
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, `${where}: Control+K opened no search bar`).toBeVisible();
    await control(controlRow(palette), CONTROL.panelTrigger).focus();
    await page.keyboard.press("Enter");
    const filters = page.getByRole("dialog", { name: "Filter" });
    await expect(filters, `${where}: Enter on Filter opened no panel`).toBeVisible();
    const author = filters.getByRole("searchbox", { name: "Author" });
    const lastChip = filters.getByRole("button", { name: REMOVE_CHIP }).last();
    const panelSteps = [
      {
        menu: "Project",
        option: scene.project,
        next: filters.getByRole("button", { exact: true, name: "Status" }),
        nextName: "the Status menu",
      },
      { menu: "Status", option: "Todo", next: lastChip, nextName: "the panel's last chip" },
    ] as const;
    for (const { menu, option, next, nextName } of panelSteps) {
      const opener = filters.getByRole("button", { exact: true, name: menu });
      await opener.focus();
      await page.keyboard.press("Enter");
      const pick = page
        .getByRole("listbox", { name: `${menu} options` })
        .getByRole("option", { exact: true, name: option });
      await pick.focus();
      await page.keyboard.press("Enter");
      await expect(
        opener,
        `${where}: Enter on the ${menu} menu's ${option} left the ${menu} menu drawn`
      ).toHaveCount(0);
      await focusOn(where, `Enter on the ${menu} menu's ${option}`, next, nextName);
    }
    await author.fill("alice");
    await page.keyboard.press("Enter");
    await expect(author, `${where}: Enter on the Author box left it drawn`).toHaveCount(0);
    await focusOn(where, "Enter on the Author box", lastChip, "the panel's last chip");
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): four pages, one press of each page's own controls that disables, takes away or
test("no page-own press on the project List, the Delivery page, the Artifacts tab or the Inbox's reading column drops the keyboard focus onto the page, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(150_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = (await createIssue({ project: "CORE", title: "Rollout plan" })).key;
  await seedDeliveryFixture();
  await createIssueArtifact(issue, {
    content: "# plan.md\n\nThe rollout plan.\n",
    name: "plan.md",
  });
  const listFirst = await createIssue({ project: "CORE", title: "Epic member one" });
  const listSecond = await createIssue({ project: "CORE", title: "Epic member two" });
  const main = page.getByTestId("main-content");
  const lost: string[] = [];
  const after = async (where: string, press: string) => {
    await expect
      .poll(async () => (await focusOutcome(page)).lost)
      .toBe(false)
      .catch(() => undefined);
    // The poll above waited up to the expect timeout for the focus to land, so this reads where
    // it settled.
    const outcome = await focusOutcome(page);
    if (outcome.lost) lost.push(`${where}: after ${press} the focus is on ${outcome.label}`);
    else if (!outcome.inView) {
      lost.push(`${where}: after ${press} the focused "${outcome.label}" is out of view`);
    }
  };
  const question = async (title: string) => {
    const owner = await createIssue({ project: "CORE", title });
    const ask = await createAsk(
      owner.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: `${title}?` },
      SURFACE_SESSION
    );
    return ask.id;
  };

  for (const [step, size] of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ].entries()) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;

    if (hasReadingPane(page)) {
      const inbox = `Inbox at ${at}`;
      await question(`Renew the lease at ${at}`);
      const snoozed = await question(`Rotate the keys at ${at}`);
      await page.goto("/");
      const snooze = await rowSnooze(page, snoozed);
      await snooze.focus();
      await pickFromList(snooze, "Later today");
      await expect(inboxRow(page, snoozed), `${inbox}: the snooze kept its row`).toHaveCount(0);
      await after(inbox, "a Snooze pick in the reading column's head");
    }

    let where = `project List at ${at}`;
    const keyCommitted = async (route: Route) => {
      if (route.request().method() !== "POST") return route.fallback();
      return route.fulfill({
        json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "the key's write was made" },
        status: 409,
      });
    };
    await page.route("**/api/v1/issues", keyCommitted);
    await openIssuesTab(page, "CORE", "List");
    await main.getByRole("checkbox", { exact: true, name: `Select ${listFirst.key}` }).check();
    await main.getByRole("checkbox", { exact: true, name: `Select ${listSecond.key}` }).check();
    await page.getByRole("button", { exact: true, name: "New epic from these" }).click();
    await page
      .getByRole("dialog", { name: "Name the new epic" })
      .getByRole("textbox", { name: "Name" })
      .fill(`The unanswered epic at ${at}`);
    await page.getByRole("button", { exact: true, name: "Create epic" }).click();
    const epicNotice = main.getByText(/The selected issues have not been moved/);
    await expect(epicNotice, `${where}: no unanswered-epic notice`).toBeVisible();
    await epicNotice.getByRole("button", { exact: true, name: "Dismiss" }).focus();
    await page.keyboard.press("Enter");
    await expect(epicNotice).toHaveCount(0);
    await after(where, "Enter on the unanswered epic's Dismiss");
    await page.unroute("**/api/v1/issues", keyCommitted);

    where = `Delivery page at ${at}`;
    await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
    await main.getByLabel("To", { exact: true }).fill(`2024-06-0${step + 3}`);
    await main.getByRole("button", { exact: true, name: "Apply" }).focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`to=2024-06-0${step + 4}`));
    await after(where, "Enter on Apply over a custom range");

    where = `Artifacts tab at ${at}`;
    await page.goto(`/issues/${issue}/artifacts`);
    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.from(`# Notes at ${at}\n`),
      mimeType: "text/markdown",
      name: `notes-${size.width}.md`,
    });
    const summary = main.getByRole("textbox", { exact: true, name: "Summary (optional)" });
    await expect(summary, `${where}: the file was not staged`).toBeVisible();
    await main.getByRole("button", { exact: true, name: "Upload" }).focus();
    await page.keyboard.press("Enter");
    await expect(summary, `${where}: the upload left the file staged`).toHaveCount(0);
    await after(where, "Enter on a staged file's Upload");
  }
  expect(lost, lost.join("; ")).toEqual([]);
});

test("Tab and Escape never leave a panel for the page behind it, in a dialog or on a page @firefox @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const { issueKey } = await seedAsk("Which lease holds?");
  const main = page.getByTestId("main-content");

  const tabOutOf = async (last: Locator) => {
    await last.focus();
    // `focus` above waited for the control to attach and focused it, so the handle names it.
    const handle = await last.elementHandle();
    for (let press = 0; press < 5; press++) {
      await page.keyboard.press("Tab");
      // A Tab moves the focus while the browser handles the press, so the instant after it shows
      // whether the focus has left the control.
      if (!(await handle?.evaluate((node) => node === document.activeElement))) break;
    }
    await handle?.dispose();
  };

  await page.goto("/");
  const inboxTrigger = control(controlRow(main), CONTROL.panelTrigger);
  const inboxPanel = await openFilterPanel(page, main);
  const assignee = inboxPanel.getByRole("button", { name: "Filter by assignee" });
  await tabOutOf(assignee);
  await expect(
    inboxPanel,
    "Inbox: Tab from the last control left the Filter panel open"
  ).toHaveCount(0);
  await expect(inboxTrigger, "Inbox: Tab from the panel's last control").toBeFocused();

  await openIssuesTab(page, "CORE", "List");
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  await peekTrigger(page).click();
  const viewTrigger = await displayTrigger(page, "View", drawer(page));
  await viewTrigger.click();
  const viewMenu = page.getByRole("dialog", { name: "View" });
  await expect(viewMenu).toHaveCount(1);
  const lastChoice = viewMenu.getByRole("group").last().locator('input[type="radio"]:checked');
  await tabOutOf(lastChoice);
  await expect(
    viewMenu,
    "Inbox drawer: Tab from the last choice left the View menu open"
  ).toHaveCount(0);
  await expect(viewTrigger, "Inbox drawer: Tab from the View menu's last choice").toBeFocused();
  await expect(drawer(page)).toBeVisible();

  await page.goto("/");
  await expect(page.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const palette = page.getByRole("dialog", { name: "Search" });
  await expect(palette).toBeVisible();
  const barTrigger = control(controlRow(palette), CONTROL.panelTrigger);
  const barPanel = await openFilterPanel(page, palette);
  const since = barPanel.getByLabel("Updated since");
  await tabOutOf(since);
  await expect(
    barPanel,
    "search bar: Tab from Updated since left the Filter panel open"
  ).toHaveCount(0);
  await expect(barTrigger, "search bar: Tab from the Filter panel's last control").toBeFocused();
  await expect(palette).toBeVisible();

  await barTrigger.click();
  const barProject = listTrigger(page.getByRole("dialog", { name: "Filter" }), "Project");
  await barProject.click();
  await page.getByRole("combobox", { exact: true, name: "Search projects" }).focus();
  await page.keyboard.press("Shift+Tab");
  await expect(
    barProject,
    "search bar: Shift+Tab out of the Project list's text box"
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(
    palette,
    "the search bar is still open after Shift+Tab and three Escapes"
  ).toHaveCount(0);

  await page.goto(`/issues/${issueKey}`);
  const assigneeTrigger = listTrigger(page, `Assignee of ${issueKey}`);
  await assigneeTrigger.click();
  const assigneeBox = page.getByRole("combobox", { exact: true, name: "Search people" });
  await expect(assigneeBox).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(assigneeBox, "issue header: Tab left the Assignee list open").toHaveCount(0);
  await expect(
    assigneeTrigger,
    "issue header: Tab out of the Assignee list's text box"
  ).toBeFocused();
});

// SLOW(>=2s): an ask seeded, the Inbox and the new issue page loaded, and the search bar opened
test("the search bar's key over an open shared panel closes the panel first, and Escape then closes the bar alone: the Inbox's View menu and the new issue page's view chooser", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const { issueKey } = await seedAsk("Which lease holds?");
  const main = page.getByTestId("main-content");
  const search = page.getByRole("dialog", { name: "Search" });

  await page.goto("/");
  const mod = await modKey(page);
  const viewTrigger = control(controlRow(main), CONTROL.displayMenu);
  await viewTrigger.focus();
  await page.keyboard.press("Enter");
  const viewMenu = page.getByRole("dialog", { name: "View" });
  await expect(viewMenu).toHaveCount(1);
  await page.keyboard.press(`${mod}+k`);
  await expect(search, "Inbox: the search bar's key did not open the bar").toBeVisible();
  await expect
    .soft(viewMenu, "Inbox: the search bar opened and left the View menu open")
    .toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(search, "Inbox: Escape did not close the search bar").toHaveCount(0);
  await expect.soft(viewMenu, "Inbox: Escape in the bar left the View menu open").toHaveCount(0);

  // Each panel's check is soft, so a panel left open on the Inbox still lets the row read the
  // chooser; the row fails on every check that fails.
  if ((await viewMenu.count()) > 0) await page.keyboard.press("Escape");
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ height: 900, width: 1024 });
  await gotoIssue(page, presetPath(issueKey, "spec"));
  await presetChooser(page).focus();
  await page.keyboard.press("Enter");
  await expect(presetMenu(page)).toHaveCount(1);
  await page.keyboard.press(`${mod}+k`);
  await expect(search, "new issue page: the search bar's key did not open the bar").toBeVisible();
  await expect
    .soft(
      presetMenu(page),
      "new issue page: the search bar opened and left the view chooser's menu open"
    )
    .toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(search, "new issue page: Escape did not close the search bar").toHaveCount(0);
  await expect
    .soft(presetMenu(page), "new issue page: Escape in the bar left the view chooser's menu open")
    .toHaveCount(0);
});

// SLOW(>=2s): an ask seeded, eight wheel steps over the panel, each scroll read once it has held
test("a filter panel cut to a short window scrolls to its last control @firefox @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 340, width: 1440 });
  await seedAsk("Which lease holds?");
  await page.goto("/");
  const main = page.getByTestId("main-content");
  const trigger = control(controlRow(main), CONTROL.panelTrigger);
  const panel = await openFilterPanel(page, main);
  const measured = await panel.evaluate((node) => ({
    client: node.clientHeight,
    cut: (node as HTMLElement).style.maxHeight,
    holds: node.scrollHeight,
  }));
  const under = await trigger.boundingBox();
  console.log(
    `Filter panel at 1440x340, under a trigger at ${under?.y}-${(under?.y ?? 0) + (under?.height ?? 0)} px: cut to ${measured.cut || "nothing"}, ${measured.client} px shown of ${measured.holds}`
  );
  expect(measured.cut, "the window is not short enough to cut the Filter panel").not.toBe("");
  const wrong: string[] = [];

  await panel.scrollIntoViewIfNeeded();
  // `scrollIntoViewIfNeeded` waited above for the panel to be visible and stable, so it has a box.
  const area = await panel.boundingBox();
  if (area === null) throw new Error("the Filter panel is not on screen");
  await page.mouse.move(area.x + area.width / 2, area.y + area.height / 2);
  for (let step = 0; step < 8; step++) await page.mouse.wheel(0, 100);
  // `settledScrollTop` waits until the panel held still for three frames: that is the reading.
  const top = await settledScrollTop(panel, WHEEL_STILL_FRAMES);
  // Read after the panel held still above, so its layout and the room it scrolls are settled.
  const end = await panel.evaluate((node) => node.scrollHeight - node.clientHeight);
  if (top < end - 1) wrong.push(`the wheel left the panel at ${top} px of the ${end} it scrolls`);

  const last = await panel.getByRole("button", { name: "Filter by assignee" }).elementHandle();
  let reached = false;
  for (let press = 0; press < 30 && !reached; press++) {
    await page.keyboard.press("Tab");
    // A Tab moves the focus while the browser handles the press, so the instant after it shows
    // where the focus went.
    reached = await last.evaluate((node) => node === document.activeElement);
  }
  if (!reached) wrong.push("Tab never reached the Assignee filter");
  await settledScrollTop(panel, WHEEL_STILL_FRAMES);
  // Read after the panel's scroll held still for three frames above, so this is where it settled.
  const shown = await last.evaluate((node) => {
    const own = node.getBoundingClientRect();
    const box = node.closest('[role="dialog"]')?.getBoundingClientRect();
    return {
      inside: box !== undefined && own.top >= box.top - 1 && own.bottom <= box.bottom + 1,
      place: `${Math.round(own.top)}-${Math.round(own.bottom)} px in a panel at ${Math.round(box?.top ?? 0)}-${Math.round(box?.bottom ?? 0)} px`,
    };
  });
  if (reached && !shown.inside)
    wrong.push(`the focused Assignee filter is out of sight: ${shown.place}`);
  await last.dispose();
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two surfaces, each with three questions seeded and one withdrawn by its asker.
test("an ask withdrawn while the reader types its answer in the Inbox's list takes none of their next keys as text @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const typed = "Only the last lease, on a cold start.";
  await createProject({ key: "CORE", name: "Core" });
  const wrong: string[] = [];
  for (const surface of ["page at 390x664", "drawer at 1440x900"] as const) {
    const ids: string[] = [];
    for (const title of ["Keep going?", "Ship it?", "Describe the lease format."]) {
      const issue = await createIssue({ project: "CORE", title: `${surface}: ${title}` });
      await patchIssue(issue.key, { assignee: "alice" });
      ids.push((await createAsk(issue.key, { question: title }, SURFACE_SESSION)).id);
    }
    const withdrawn = ids[2] as string;
    let root: Page | Locator = page;
    if (surface === "page at 390x664") {
      await page.setViewportSize({ height: 664, width: 390 });
      await page.goto("/");
      await selectRow(page, withdrawn);
      root = readingView(page);
    } else {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/settings");
      await expect(page.getByRole("heading", { exact: true, name: "Agent tokens" })).toBeVisible();
      await page.keyboard.press("i");
      root = drawer(page);
      await expect(root).toBeVisible();
    }
    const card = root.getByTestId(`ask-${withdrawn}`);
    const answer = card.locator("[data-ask-answer]");
    await answer.click();
    await answer.fill(typed);
    await expect(answer).toBeFocused();
    await resolveAsk(
      withdrawn,
      { kind: "retracted", reason: "Answered on another issue." },
      SURFACE_SESSION
    );
    await expect
      .poll(() =>
        page.evaluate((id) => {
          const shown = document.querySelector(`[data-testid="ask-${id}"]`);
          return (
            shown === null || shown.querySelector('[data-testid="ask-resolution-badge"]') !== null
          );
        }, withdrawn)
      )
      .toBe(true);
    await expect(answer).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: every hand-off of the loss has run, and nothing else moves the focus.
    const holder = await focusHolder(page);
    if (holder.takesText)
      wrong.push(`${surface}: the focus is in ${holder.name}, which takes text`);
    await page.keyboard.press("j");
    await nextFrames(page);
    // One read after the key's frames is the answer: a key typed into a box is there at once.
    const typedInto = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("textarea, input")]
        .filter((field) => field.value.includes("j"))
        .map(
          (field) =>
            field.getAttribute("aria-label") ||
            field.labels?.[0]?.textContent?.trim() ||
            field.getAttribute("placeholder") ||
            field.tagName.toLowerCase()
        )
    );
    if (typedInto.length > 0) {
      wrong.push(`${surface}: j was typed into ${typedInto.join(", ")}`);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two widths, each with an issue and four comments seeded and one resolved by its
test("a Conversation turn resolved elsewhere while its Reply holds the focus hands the focus into no other turn @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    const issue = await createIssue({ project: "CORE", title: `Conversation at ${size.width} px` });
    const ids: string[] = [];
    for (const turn of [1, 2, 3, 4]) {
      const made = await createComment(
        issue.key,
        { body: `Turn ${turn}: a thought.` },
        SURFACE_SESSION
      );
      ids.push(made.id);
    }
    await page.setViewportSize(size);
    await page.goto(`/issues/${issue.key}/conversation`);
    const resolved = page.locator(`[data-turn="comment:${ids[1]}"]`);
    await expect(resolved).toBeVisible();
    const open = page.getByRole("button", { exact: true, name: "Open" });
    await open.click();
    await expect(open).toHaveAttribute("aria-pressed", "true");
    const reply = resolved.getByRole("button", { exact: true, name: "Reply" });
    await reply.focus();
    await expect(reply).toBeFocused();
    await resolveComment(ids[1] as string, SURFACE_SESSION);
    await expect(resolved).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: every hand-off of the loss has run, and nothing else moves the focus.
    const holder = await page.evaluate(() => {
      const active = document.activeElement;
      const named =
        active?.getAttribute("aria-label") ||
        active?.textContent?.replace(/\s+/g, " ").trim().slice(0, 40);
      return {
        name: `${active?.tagName.toLowerCase()} "${named}"`,
        turn: active?.closest("[data-turn]")?.getAttribute("data-turn") ?? null,
      };
    });
    if (holder.turn !== null) {
      wrong.push(`at ${size.width} px: the focus is on ${holder.name} in the turn ${holder.turn}`);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two widths, each with an issue and three comments pinned, and one card unpinned.
test("a pinned card unpinned on another device while its Unpin holds the focus hands the focus into no other card @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
  ]) {
    const issue = await createIssue({ project: "CORE", title: `Pinned at ${size.width} px` });
    const markers: string[] = [];
    for (const turn of [1, 2, 3]) {
      const made = await createComment(
        issue.key,
        { body: `Pinned turn ${turn}.` },
        SURFACE_SESSION
      );
      markers.push(`pinned_items:comment:${made.id}`);
    }
    const state = async () => {
      const mine = (await getMyState("alice"))[issue.key];
      return { dismissed: mine?.dismissed ?? [], seq: mine?.seq ?? 0 };
    };
    const before = await state();
    await putIssueState(
      issue.key,
      { dismissed: [...before.dismissed, ...markers], seq: before.seq + 1 },
      { login: "alice" }
    );
    await page.setViewportSize(size);
    await page.goto(`/issues/${issue.key}`);
    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const cards = margin.getByRole("article");
    await expect(cards).toHaveCount(3);
    const second = cards.filter({ hasText: "Pinned turn 2." });
    const unpin = second.getByRole("button", { name: "Unpin" });
    await unpin.focus();
    await expect(unpin).toBeFocused();
    const now = await state();
    await putIssueState(
      issue.key,
      { dismissed: now.dismissed.filter((marker) => marker !== markers[1]), seq: now.seq + 1 },
      { login: "alice" }
    );
    await expect(second).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: every hand-off of the loss has run, and nothing else moves the focus.
    const holder = await page.evaluate(() => {
      const active = document.activeElement;
      const named =
        active?.getAttribute("aria-label") ||
        active?.textContent?.replace(/\s+/g, " ").trim().slice(0, 40);
      return {
        card:
          active
            ?.closest('[data-testid="margin-sheet"] article')
            ?.textContent?.replace(/\s+/g, " ")
            .trim()
            .slice(0, 30) ?? null,
        name: `${active?.tagName.toLowerCase()} "${named}"`,
      };
    });
    if (holder.card !== null) {
      wrong.push(
        `at ${size.width} px: the focus is on ${holder.name} in the card "${holder.card}"`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two free-text questions seeded and one snoozed from the reading column's head.
test("a Snooze pick in the reading column's head takes none of the reader's next keys as text @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const ids: string[] = [];
  for (const question of ["Describe the lease format.", "Describe the handover."]) {
    const issue = await createIssue({ project: "CORE", title: `Reading column: ${question}` });
    await patchIssue(issue.key, { assignee: "alice" });
    ids.push((await createAsk(issue.key, { question }, SURFACE_SESSION)).id);
  }
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  const snoozed = ids[1] as string;
  const snooze = listTrigger(await askControls(page, snoozed), /^Snooze /);
  await snooze.focus();
  await pickFromList(snooze, "Later today");
  await expect(inboxRow(page, snoozed)).toHaveCount(0);
  await nextFrames(page);
  await nextFrames(page);
  const wrong: string[] = [];
  // One read is the answer: every hand-off of the loss has run, and nothing else moves the focus.
  const holder = await focusHolder(page);
  if (holder.takesText) wrong.push(`the focus is in ${holder.name}, which takes text`);
  await page.keyboard.press("j");
  await nextFrames(page);
  // One read after the key's frames is the answer: a key typed into a box is there at once.
  const typedInto = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("textarea, input")]
      .filter((field) => field.value.includes("j"))
      .map(
        (field) =>
          field.getAttribute("aria-label") ||
          field.labels?.[0]?.textContent?.trim() ||
          field.getAttribute("placeholder") ||
          field.tagName.toLowerCase()
      )
  );
  if (typedInto.length > 0) wrong.push(`j was typed into ${typedInto.join(", ")}`);
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): three priorities and two asks seeded, and two pages opened.
test("a page's single-key shortcuts do not act from inside an open panel", async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  for (const title of ["Ship the daemon", "Cut the review queue", "Retire the old ledger"]) {
    await createPriority({ owner: "alice", title });
  }
  const menu = page.getByRole("dialog", { name: "View" });
  const openFromKeyboard = async (trigger: Locator) => {
    await trigger.focus();
    await page.keyboard.press("Enter");
    await expect(menu).toHaveCount(1);
    await expect(menu.getByRole("radio").first()).toBeFocused();
  };
  const pressJ = async (rows: string) => {
    await page.keyboard.press("j");
    await nextFrames(page);
    return page.evaluate(
      (selector) => ({
        inPanel: document.activeElement?.closest('[role="dialog"][aria-label="View"]') != null,
        inRow: document.activeElement?.closest(selector) != null,
      }),
      rows
    );
  };

  await page.goto("/priorities");
  const priorities = page.locator('section[aria-label="Priorities"]');
  await expect(priorities.locator("[data-priority-row]")).toHaveCount(3);
  await openFromKeyboard(control(controlRow(priorities), CONTROL.displayMenu));
  expect(await pressJ("[data-priority-row]"), "Priorities: j on the View menu's radio").toEqual({
    inPanel: true,
    inRow: false,
  });
  await expect(menu, "Priorities: j closed the View menu").toHaveCount(1);

  const { issueKey } = await seedAsk("Which lease holds?");
  await createAsk(issueKey, { question: "Which mirror replays first?" }, asSession());
  await page.goto("/");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(2);
  // The two rows were counted above, and a row carries its id from its first render.
  const top = await rows.first().getAttribute("data-inbox-row");
  if (top === null) throw new Error("the Inbox's first row carries no id");
  await selectRow(page, top);
  const main = page.getByTestId("main-content");
  await openFromKeyboard(control(controlRow(main), CONTROL.displayMenu));
  expect(await pressJ("[data-inbox-row]"), "Inbox: j on the View menu's radio").toEqual({
    inPanel: true,
    inRow: false,
  });
  await expect(selectedRow(page), "Inbox: j moved the reading column's selection").toHaveAttribute(
    "data-inbox-row",
    top
  );
  await expect(menu, "Inbox: j closed the View menu").toHaveCount(1);
});

const TEXT_BOXES = [
  "input:not([type])",
  'input[type="text"]',
  'input[type="search"]',
  "textarea",
  '[role="combobox"]',
  '[role="searchbox"]',
  '[role="textbox"]',
].join(", ");

const PICK_LIST_GROUPS = [
  ["Search", 2, false],
  ["Issues and Inbox", 8, false],
  ["Agents", 2, false],
  ["Documents", 4, false],
  ["Issue properties and Settings", 6, true],
  ["Delivery", 2, false],
] as const;

interface PickList {
  readonly group: (typeof PICK_LIST_GROUPS)[number][0];
  readonly name: string;
  readonly reach?: () => Promise<void>;
  readonly trigger: Locator;
  readonly value: () => Promise<string>;
  readonly word: string;
  readonly left: readonly (string | RegExp)[];
  readonly picked: RegExp;
  readonly focusAfterPick?: Locator | null;
  readonly focusAfterEscape?: Locator;
}

interface PickListSeed {
  readonly member: string;
  readonly documented: string;
  readonly header: string;
  readonly snoozes: readonly {
    readonly after: string;
    readonly bulk: string;
    readonly row: string;
  }[];
  readonly priorities: readonly { readonly ask: string; readonly issue: string }[];
}

async function seedPickLists(group: (typeof PICK_LIST_GROUPS)[number][0]): Promise<PickListSeed> {
  const seed: PickListSeed = {
    documented: "",
    header: "",
    member: "",
    priorities: [],
    snoozes: [],
  };
  switch (group) {
    case "Search":
      await seedAgents();
      await createProject({ key: "OPS", name: "Ops" }, { login: "carol" });
      return seed;
    case "Agents":
      await seedAgents();
      return seed;
    case "Delivery":
      await seedDeliveryFixture();
      return seed;
    case "Documents": {
      await createProject({ key: "CORE", name: "Core" });
      const documented = await createIssue({
        project: "CORE",
        spec: "The lease passes at noon.\n",
        title: "Lease handover",
      });
      const notes = await createIssueArtifact(documented.key, {
        content: "The ledger keeps three leases.\n",
        name: "notes.md",
      });
      for (const [id, find, replacement] of [
        [documented.primary_artifact_id, "noon", "midnight"],
        [notes.artifact.id, "three", "seven"],
      ] as const) {
        await editArtifact(
          id,
          { ops: [{ find, op: "replace", with: replacement }] },
          { as: "agent" }
        );
        await expect
          .poll(async () => ((await getArtifact(id)).versions ?? []).length)
          .toBeGreaterThanOrEqual(2);
      }
      return { ...seed, documented: documented.key };
    }
    case "Issue properties and Settings": {
      await createProject({ key: "CORE", name: "Core" });
      await createProject({ key: "OPS", name: "Ops" }, { login: "carol" });
      await putProjectDefaultRepository("CORE", "acme/widgets");
      for (const title of ["Ship the daemon", "Cut the review queue", "Retire the old ledger"]) {
        await createPriority({ owner: "alice", title });
      }
      const header = await createIssue({ project: "CORE", title: "Harbour crane" });
      await patchIssue(header.key, { assignee: "alice" });
      return { ...seed, header: header.key };
    }
    case "Issues and Inbox": {
      await createProject({ key: "CORE", name: "Core" });
      const epics: string[] = [];
      for (const title of ["Lease epic", "Mirror epic", "Ledger epic"]) {
        const epic = await createIssue({ project: "CORE", title });
        await patchIssue(epic.key, { labels: ["epic"] });
        epics.push(epic.key);
      }
      const member = await createIssue({
        project: "CORE",
        parent: epics[0],
        title: "Handover step",
      });
      const priorities: { ask: string; issue: string }[] = [];
      for (const width of [1440, 390]) {
        const owner = await createIssue({
          priority: 3,
          project: "CORE",
          title: `Priority picked at ${width}`,
        });
        const ask = await createAsk(
          owner.key,
          { question: `How urgent is it at ${width}?` },
          SURFACE_SESSION
        );
        priorities.push({ ask: ask.id, issue: owner.key });
      }
      const snoozes: { after: string; bulk: string; row: string }[] = [];
      for (const width of [1440, 390]) {
        const ids: string[] = [];
        for (const part of ["moves up", "bar", "row"]) {
          const owner = await createIssue({ project: "CORE", title: `Snooze ${part} at ${width}` });
          const question = `Defer the ${part} at ${width}?`;
          ids.push((await createAsk(owner.key, { question }, SURFACE_SESSION)).id);
        }
        const [after = "", bulk = "", row = ""] = ids;
        snoozes.push({ after, bulk, row });
      }
      return { ...seed, member: member.key, priorities, snoozes };
    }
  }
}

function pickLists(page: Page, seed: PickListSeed, step: number): PickList[] {
  const main = page.getByTestId("main-content");
  const palette = page.getByRole("dialog", { name: "Search" });
  const filters = page.getByRole("dialog", { name: "Filter" });
  const shown = (trigger: Locator) => async () =>
    (await trigger.innerText()).replace(/\s+/g, " ").trim();
  const chip = (narrowing: string) => async () =>
    (
      await control(filters, CONTROL.chip).evaluateAll((chips) =>
        chips.map((node) => node.getAttribute("aria-label") ?? "")
      )
    )
      .filter((label) => label.startsWith(`Remove ${narrowing} `))
      .join("; ");
  const project = listTrigger(filters, "Project");
  const status = listTrigger(filters, "Status");
  const moveTo = listTrigger(page, "Move to epic");
  const mergeInto = listTrigger(page, "Merge into another epic");
  const agent = agentRow(page, plannerSession.session_id);
  const issue = listTrigger(agent, "Choose issue");
  const version = listTrigger(page, "Version");
  const compare = page.getByRole("region", { name: "Compare versions for notes.md" });
  const from = listTrigger(compare, "Compare notes.md from");
  const to = listTrigger(compare, "Compare notes.md to");
  const notesPage = `/issues/${seed.documented}/artifacts/notes-md`;
  const versionOne = /^Version 1(?: — .+)?$/;
  const versionTwo = /^Version 2(?: — .+)?$/;
  const [issueWord, issueOption, issueKey] =
    step === 0
      ? ["rollout", "CORE-2 · Rollout plan", "CORE-2"]
      : ["keyboard", "CORE-1 · Keyboard issue", "CORE-1"];
  const assignee = listTrigger(page, `Assignee of ${seed.header}`);
  const repository = listTrigger(page, `Repository of ${seed.header}`);
  const createIssueDialog = page.getByRole("dialog", { name: "Create issue" });
  const dialogProject = listTrigger(createIssueDialog, "Project");
  const opsDefault = listTrigger(page, "Default assignee of OPS");
  const newProjectDefault = listTrigger(page, /^Default assignee(?! of )/);
  const sourceProject = listTrigger(page, "Source project");
  const [personWord, person] = step === 0 ? ["bo", "bob"] : ["car", "carol"];
  const [repositoryWord, repositoryLeft, repositoryPicked] =
    step === 0 ? ["acme/gadgets", [], /^acme\/gadgets$/] : ["inh", ["Inherit"], /^acme\/widgets$/];
  const paneHead = inboxPane(page).or(readingView(page).locator("[data-inbox-more-menu]"));
  const snoozed = seed.snoozes[step] ?? { after: "", bulk: "", row: "" };
  const rowSnooze = listTrigger(paneHead, /^Snooze /);
  const bulkSnooze = listTrigger(
    page.getByRole("toolbar", { name: "Selected rows" }),
    "Snooze selected asks"
  );
  const later = async () => {
    const band = page.getByRole("button", { name: /^Snoozed \(\d+\)/ });
    const shown = await settledState("the Inbox's Snoozed band", [
      ["band", band],
      ["no band", inboxList(page).filter({ hasNot: band })],
      ["reading view", readingView(page)],
    ]);
    if (shown === "no band") return "Snoozed (0)";
    if (shown === "band") {
      return /Snoozed \(\d+\)/.exec((await band.innerText()).replace(/\s+/g, " "))?.[0] ?? "";
    }
    return settledValue("the Inbox's Snoozed band in the hidden list", async () => {
      const words = await inboxList(page)
        .getByRole("button", { includeHidden: true, name: /^Snoozed \(\d+\)/ })
        .allTextContents();
      return /Snoozed \(\d+\)/.exec(words.join(" ").replace(/\s+/g, " "))?.[0] ?? "Snoozed (0)";
    });
  };
  const laterAfter = (picks: number) => new RegExp(`^Snoozed \\(${2 * step + picks}\\)$`);
  const mode = listTrigger(page.getByRole("region", { name: "Broadcast" }), "Delivery mode");
  const [modeWord, modeOption] = step === 0 ? ["asi", "Aside"] : ["sen", "Send"];
  const rowsPerPage = listTrigger(control(main, CONTROL.pager), "Rows per page");
  const [sizeWord, sizeOption] = step === 0 ? ["250", "250 per page"] : ["100", "100 per page"];
  const prioritized = seed.priorities[step] ?? { ask: "", issue: "" };
  const priorityOf = (scope: Locator) => listTrigger(scope, `Priority of ${prioritized.issue}`);
  const listPriority = priorityOf(main.locator(`[data-issue-row="${prioritized.issue}"]`));
  const cardPriority = priorityOf(main.locator(`[data-board-card="${prioritized.issue}"]`));
  const inboxPriority = priorityOf(paneHead);
  const deliveryPage = `/delivery?${DELIVERY_WINDOW}&mode=list`;
  const deliveryWindow = listTrigger(main, "Window");
  const [windowWord, windowOption] = step === 0 ? ["84", "Last 84 days"] : ["14", "Last 14 days"];
  const colorBy = listTrigger(main, "Color merges by");
  const [colorWord, colorOption] = step === 0 ? ["prio", "Priority"] : ["comp", "Component"];
  return [
    {
      group: "Search",
      name: "the search bar's Project",
      reach: async () => {
        await navigateInApp(page, "/");
        await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press(`${await modKey(page)}+k`);
        await expect(palette).toBeVisible();
        await openFilterPanel(page, palette);
      },
      trigger: project,
      value: chip("Project"),
      word: "op",
      left: ["OPS"],
      picked: /^Remove Project OPS filter$/,
      focusAfterPick: status,
    },
    {
      group: "Search",
      name: "the search bar's Status",
      trigger: status,
      value: chip("Status"),
      word: "prog",
      left: ["In progress"],
      picked: /^Remove Status In progress filter$/,
      focusAfterPick: filters.getByRole("button", {
        exact: true,
        name: "Remove Status In progress filter",
      }),
    },
    {
      group: "Issues and Inbox",
      name: "the List's Move to epic",
      reach: async () => {
        await openIssuesTab(page, "CORE", "List");
        await main.getByRole("checkbox", { exact: true, name: `Select ${seed.member}` }).check();
      },
      trigger: moveTo,
      value: shown(moveTo),
      word: "mirr",
      left: ["Mirror epic"],
      picked: /^Mirror epic$/,
    },
    {
      group: "Issues and Inbox",
      name: "an epic's Merge into another epic",
      reach: async () => {
        await navigateInApp(page, "/projects/CORE/issues?group=epic");
        await page
          .getByRole("row")
          .filter({ has: page.getByRole("button", { name: /Lease epic/ }) })
          .getByRole("button", { name: "Epic actions ▾" })
          .click();
      },
      trigger: mergeInto,
      value: shown(mergeInto),
      word: "ledg",
      left: ["Ledger epic"],
      picked: /^Ledger epic$/,
    },
    {
      group: "Issues and Inbox",
      name: "the List's Rows per page",
      reach: async () => {
        await openIssuesTab(page, "CORE", "List");
      },
      trigger: rowsPerPage,
      value: shown(rowsPerPage),
      word: sizeWord,
      left: [sizeOption],
      picked: new RegExp(`^${sizeOption}$`),
    },
    {
      group: "Issues and Inbox",
      name: "the List's Priority of a row",
      trigger: listPriority,
      value: shown(listPriority),
      word: "p1",
      left: ["P1"],
      picked: /^P1$/,
    },
    {
      group: "Issues and Inbox",
      name: "the Board's Priority of a card",
      reach: async () => {
        await openIssuesTab(page, "CORE", "Board");
        await setBoardLanes(page, "hidden");
      },
      trigger: cardPriority,
      value: shown(cardPriority),
      word: "p2",
      left: ["P2"],
      picked: /^P2$/,
    },
    {
      group: "Issues and Inbox",
      name: "the Inbox's Snooze of a row",
      reach: async () => {
        await navigateInApp(page, "/");
        await expect(inboxRow(page, snoozed.row)).toBeVisible();
        await selectRow(page, snoozed.row);
        await headControls(page);
      },
      trigger: rowSnooze,
      value: later,
      word: "tom",
      left: ["Tomorrow"],
      picked: laterAfter(1),
      focusAfterPick: hasReadingPane(page) ? paneScroller(page) : null,
    },
    {
      group: "Issues and Inbox",
      name: "the Inbox's Snooze selected asks",
      reach: async () => {
        await backToList(page);
        await inboxRow(page, snoozed.bulk).getByRole("checkbox").first().check();
      },
      trigger: bulkSnooze,
      value: later,
      word: "week",
      left: ["Next week"],
      picked: laterAfter(2),
      focusAfterPick: inboxRow(page, snoozed.after),
    },
    {
      group: "Issues and Inbox",
      name: "the Inbox's Priority of a question",
      reach: async () => {
        await navigateInApp(page, "/");
        await expect(inboxRow(page, prioritized.ask)).toBeVisible();
        await selectRow(page, prioritized.ask);
        await headControls(page);
      },
      trigger: inboxPriority,
      value: shown(inboxPriority),
      word: "p0",
      left: ["P0"],
      picked: /^P0$/,
    },
    {
      group: "Agents",
      name: "the Agents composer's Issue",
      reach: async () => {
        await navigateInApp(page, "/agents");
        const toggle = agent.locator("[data-agent-toggle]");
        await expect(toggle).toBeVisible();
        if ((await expandedState("the agent row", toggle)) === "shut") await toggle.click();
      },
      trigger: issue,
      value: shown(issue),
      word: issueWord,
      left: [issueOption],
      picked: new RegExp(`^Issue: ${issueKey}$`),
      focusAfterPick: agent.getByRole("textbox", { name: "Comment" }),
      focusAfterEscape: agent,
    },
    {
      group: "Agents",
      name: "the Agents page's Delivery mode",
      reach: async () => {
        await navigateInApp(page, "/agents");
        await main
          .getByRole("checkbox", { name: /^Select .* for broadcast$/ })
          .first()
          .check();
      },
      trigger: mode,
      value: shown(mode),
      word: modeWord,
      left: [modeOption],
      picked: new RegExp(`^${modeOption}$`),
    },
    {
      group: "Documents",
      name: "the Spec tab's Version",
      reach: async () => {
        await navigateInApp(page, `/issues/${seed.documented}/spec`);
      },
      trigger: version,
      value: shown(version),
      word: "version 1",
      left: [versionOne],
      picked: versionOne,
    },
    {
      group: "Documents",
      name: "a document page's compare From",
      reach: async () => {
        await navigateInApp(page, notesPage);
        await expect(documentEditor(page)).toContainText("seven leases");
        await expect(connectedDot(page)).toHaveText("connected");
        await compare.getByRole("button", { name: "Show comparison" }).click();
        await expect(compare.getByRole("button", { name: "Hide comparison" })).toBeVisible();
      },
      trigger: from,
      value: shown(from),
      word: "version 2",
      left: [versionTwo],
      picked: versionTwo,
    },
    {
      group: "Documents",
      name: "a document page's compare To",
      trigger: to,
      value: shown(to),
      word: "version 1",
      left: [versionOne],
      picked: versionOne,
    },
    {
      group: "Documents",
      name: "a document page's Version",
      trigger: version,
      value: shown(version),
      word: "version 1",
      left: [versionOne],
      picked: versionOne,
    },
    {
      group: "Issue properties and Settings",
      name: "the issue header's Assignee",
      reach: async () => {
        await navigateInApp(page, `/issues/${seed.header}`);
      },
      trigger: assignee,
      value: shown(assignee),
      word: personWord,
      left: [person],
      picked: new RegExp(`^${person}$`),
    },
    {
      group: "Issue properties and Settings",
      name: "the issue header's Repository",
      reach: async () => {
        await openIssueDetails(page);
      },
      trigger: repository,
      value: async () => (await repository.innerText()).trim(),
      word: repositoryWord,
      left: repositoryLeft,
      picked: repositoryPicked,
    },
    {
      group: "Issue properties and Settings",
      name: "the Create issue dialog's Project",
      reach: async () => {
        await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
        await page.keyboard.press("c");
        await expect(createIssueDialog.getByRole("textbox", { name: "Title" })).toBeFocused();
      },
      trigger: dialogProject,
      value: shown(dialogProject),
      word: "op",
      left: ["OPS · Ops"],
      picked: /^OPS · Ops$/,
    },
    {
      group: "Issue properties and Settings",
      name: "the Settings page's Default assignee of OPS",
      reach: async () => {
        await page.keyboard.press("Escape");
        await expect(createIssueDialog).toHaveCount(0);
        await navigateInApp(page, "/settings");
        await expect(opsDefault).toBeEnabled();
      },
      trigger: opsDefault,
      value: shown(opsDefault),
      word: personWord,
      left: [person],
      picked: new RegExp(`^${person}$`),
    },
    {
      group: "Issue properties and Settings",
      name: "the Settings page's New project Default assignee",
      trigger: newProjectDefault,
      value: shown(newProjectDefault),
      word: personWord,
      left: [person],
      picked: new RegExp(`^${person}$`),
    },
    {
      group: "Issue properties and Settings",
      name: "the Settings page's Source project",
      trigger: sourceProject,
      value: shown(sourceProject),
      word: "op",
      left: ["OPS · Ops"],
      picked: /^OPS · Ops$/,
    },
    {
      group: "Delivery",
      name: "the Delivery page's Window",
      reach: async () => {
        await navigateInApp(page, deliveryPage);
      },
      trigger: deliveryWindow,
      value: shown(deliveryWindow),
      word: windowWord,
      left: [windowOption],
      picked: new RegExp(`^${windowOption}$`),
    },
    {
      group: "Delivery",
      name: "the Delivery page's Color merges by",
      reach: async () => {
        await navigateInApp(page, deliveryPage);
      },
      trigger: colorBy,
      value: shown(colorBy),
      word: colorWord,
      left: [colorOption],
      picked: new RegExp(`^${colorOption}$`),
    },
  ];
}

for (const [group, singlePickCount, multiPick] of PICK_LIST_GROUPS) {
  // SLOW(>=2s): a seeded group of lists, each opened repeatedly at 1440x900 and 390x664.
  test(`every list of options a reader picks from holds a text box that narrows it, at 1440 and 390: ${group} @webkit`, async ({
    page,
  }) => {
    test.setTimeout(360_000);
    const seed = await seedPickLists(group);
    const missing: string[] = [];
    const keyed: string[] = [];
    const shortcuts = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    const open = async (
      list: Pick<PickList, "trigger">,
      at: string
    ): Promise<Locator | undefined> => {
      await list.trigger.click();
      const named = await expect(list.trigger)
        .toHaveAttribute("aria-controls", /\S/)
        .then(
          () => true,
          () => false
        );
      if (named) {
        const panel = listOf(list.trigger);
        await expect(panel, `${at}: the list its trigger names is not drawn`).toBeVisible();
        const box = panel.locator(TEXT_BOXES);
        // The panel was waited for above, and the shared list draws its text box in the panel's
        // own render, so how many it draws is the count this row records.
        const boxes = await box.count();
        if (boxes === 1) {
          await expect(
            box,
            `${at}: the open list left the focus outside its text box`
          ).toBeFocused();
          if ((page.viewportSize()?.width ?? Number.POSITIVE_INFINITY) < 1280) {
            expect(
              await box.evaluate((node) => `${node.tagName} ${getComputedStyle(node).fontSize}`),
              `${at}: the list's text box is not an input of 16 px`
            ).toBe("INPUT 16px");
          }
          return panel.getByRole("option").filter({ hasNotText: /^\+/ });
        }
        missing.push(`${at}: the list its trigger opens holds ${boxes} text boxes, not one`);
      } else {
        missing.push(`${at}: its trigger names no list of its own once pressed`);
      }
      await page.keyboard.press("Escape");
      return undefined;
    };

    for (const [step, size] of [
      { height: 900, width: 1440 },
      { height: 664, width: 390 },
    ].entries()) {
      await page.setViewportSize(size);
      await page.goto("/");
      const lists = pickLists(page, seed, step).filter((candidate) => candidate.group === group);
      expect(
        lists,
        `${group} at ${size.width}x${size.height}: unexpected single-pick descriptor count`
      ).toHaveLength(singlePickCount);
      for (const list of lists) {
        const at = `${list.name} at ${size.width}x${size.height}`;
        await list.reach?.();
        const drawn = await expect(list.trigger)
          .toBeVisible()
          .then(
            () => true,
            () => false
          );
        if (!drawn) {
          missing.push(`${at}: no control opens the list`);
          continue;
        }
        await expect
          .poll(() => list.value(), { message: `${at}: the list's options never loaded` })
          .not.toMatch(/^Loading/);
        const before = await list.value();
        expect(
          before,
          `${at}: the list starts on the option "${list.word}" leaves, so no pick could change it`
        ).not.toMatch(list.picked);

        const escaped = await open(list, at);
        if (escaped === undefined) continue;
        await expect
          .poll(() => escaped.count(), {
            message: `${at}: the list holds no option "${list.word}" does not match`,
          })
          .toBeGreaterThan(list.left.length);
        await page.keyboard.type(list.word);
        await expect(escaped, `${at}: "${list.word}" left other options than its own`).toHaveText(
          list.left
        );
        await page.keyboard.press("Escape");
        await expect(list.trigger, `${at}: Escape left the list open`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
        await expect(
          list.focusAfterEscape ?? list.trigger,
          `${at}: Escape left the focus elsewhere`
        ).toBeFocused();
        expect(await list.value(), `${at}: Escape changed the list's value`).toBe(before);

        const tab = step === 0 ? "Tab" : "Shift+Tab";
        const tabbed = await open(list, at);
        if (tabbed === undefined) continue;
        await page.keyboard.press(tab);
        await expect(list.trigger, `${at}: ${tab} left the list open`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
        await expect(list.trigger, `${at}: ${tab} left the focus elsewhere`).toBeFocused();
        expect(await list.value(), `${at}: ${tab} changed the list's value`).toBe(before);

        await page.keyboard.press("?");
        await nextFrames(page);
        // One read after the press's frames is the answer: the shell draws Keyboard shortcuts in
        // the render the key's binding starts, which nextFrames has let run.
        if ((await shortcuts.count()) > 0) {
          keyed.push(`${at}: ? on the closed trigger opened the Keyboard shortcuts`);
          await page.keyboard.press("Escape");
          await expect(shortcuts, `${at}: Escape left the Keyboard shortcuts open`).toHaveCount(0);
          await list.trigger.focus();
        } else {
          const typed = listOf(list.trigger).locator(TEXT_BOXES);
          await expect(
            typed,
            `${at}: ? on the closed trigger is not in its list's text box`
          ).toHaveValue("?");
          await expect(
            typed,
            `${at}: ? on the closed trigger left the focus off its list`
          ).toBeFocused();
          await page.keyboard.press("Escape");
          await expect(list.trigger, `${at}: Escape left the list ? opened open`).toHaveAttribute(
            "aria-expanded",
            "false"
          );
          expect(await list.value(), `${at}: ? and Escape changed the list's value`).toBe(before);
        }

        const entered = await open(list, at);
        if (entered === undefined) continue;
        await page.keyboard.type(list.word);
        await expect(entered, `${at}: "${list.word}" left other options than its own`).toHaveText(
          list.left
        );
        await page.keyboard.press("Enter");
        await expect
          .poll(list.value, { message: `${at}: Enter did not pick the option "${list.word}" left` })
          .toMatch(list.picked);
        if (list.focusAfterPick !== null) {
          await expect(
            list.focusAfterPick ?? list.trigger,
            `${at}: the pick left the focus elsewhere`
          ).toBeFocused();
        }
      }
      if (!multiPick) continue;
      const at = `the issue header's Edit priorities at ${size.width}x${size.height}`;
      const [priorityWord, priorityOption] =
        step === 0
          ? ["queue", /^#\d+ Cut the review queue$/]
          : ["ledger", /^#\d+ Retire the old ledger$/];
      await navigateInApp(page, `/issues/${seed.header}`);
      await openIssueDetails(page);
      const header = page.getByTestId("issue-header");
      const editPriorities = header.getByRole("button", { exact: true, name: "Edit priorities" });
      const chipLink = header.getByRole("link", { name: priorityOption });
      const drawn = await expect(editPriorities)
        .toBeVisible()
        .then(
          () => true,
          () => false
        );
      if (!drawn) {
        missing.push(`${at}: no control opens the list`);
      } else {
        await expect(chipLink, `${at}: the priority is already on the issue`).toHaveCount(0);
        const escaped = await open({ trigger: editPriorities }, at);
        if (escaped !== undefined) {
          await expect
            .poll(() => escaped.count(), {
              message: `${at}: the list holds no option "${priorityWord}" does not match`,
            })
            .toBeGreaterThan(1);
          await page.keyboard.type(priorityWord);
          await expect(
            escaped,
            `${at}: "${priorityWord}" left other options than its own`
          ).toHaveText([priorityOption]);
          await page.keyboard.press("Escape");
          await expect(editPriorities, `${at}: Escape left the list open`).toHaveAttribute(
            "aria-expanded",
            "false"
          );
          await expect(editPriorities, `${at}: Escape left the focus elsewhere`).toBeFocused();
          await expect(chipLink, `${at}: Escape added a priority`).toHaveCount(0);

          const tab = step === 0 ? "Tab" : "Shift+Tab";
          const tabbed = await open({ trigger: editPriorities }, at);
          if (tabbed !== undefined) {
            await page.keyboard.press(tab);
            await expect(editPriorities, `${at}: ${tab} left the list open`).toHaveAttribute(
              "aria-expanded",
              "false"
            );
            await expect(editPriorities, `${at}: ${tab} left the focus elsewhere`).toBeFocused();
            await expect(chipLink, `${at}: ${tab} added a priority`).toHaveCount(0);
          }

          await page.keyboard.press("?");
          const typed = listOf(editPriorities).locator(TEXT_BOXES);
          const opened = await settledState(`${at} after ?`, [
            ["shortcuts", shortcuts],
            ["list", typed],
          ]);
          if (opened === "shortcuts") {
            keyed.push(`${at}: ? on the closed trigger opened the Keyboard shortcuts`);
            await page.keyboard.press("Escape");
            await expect(shortcuts, `${at}: Escape left the Keyboard shortcuts open`).toHaveCount(
              0
            );
            await editPriorities.focus();
          } else {
            await expect(
              typed,
              `${at}: ? on the closed trigger is not in its list's text box`
            ).toHaveValue("?");
            await expect(
              typed,
              `${at}: ? on the closed trigger left the focus off its list`
            ).toBeFocused();
            await page.keyboard.press("Escape");
            await expect(
              editPriorities,
              `${at}: Escape left the list ? opened open`
            ).toHaveAttribute("aria-expanded", "false");
            await expect(chipLink, `${at}: ? and Escape added a priority`).toHaveCount(0);
          }

          const entered = await open({ trigger: editPriorities }, at);
          if (entered !== undefined) {
            await page.keyboard.type(priorityWord);
            await expect(
              entered,
              `${at}: "${priorityWord}" left other options than its own`
            ).toHaveText([priorityOption]);
            await page.keyboard.press("Enter");
            await expect(
              entered.first(),
              `${at}: Enter did not tick the option "${priorityWord}" left`
            ).toHaveAttribute("aria-selected", "true");
            await page.keyboard.press("Escape");
            await expect(
              editPriorities,
              `${at}: Escape left the list open after pick`
            ).toHaveAttribute("aria-expanded", "false");
            await expect(editPriorities, `${at}: closing left the focus elsewhere`).toBeFocused();
            await expect(chipLink, `${at}: closing did not save the ticked priority`).toBeVisible();
          }
        }
      }
    }
    expect(missing, missing.join("; ")).toEqual([]);
    expect(keyed, keyed.join("; ")).toEqual([]);
  });
}

const LONG_TITLE =
  "Retire the ledger mirror and hand every lease it still holds to the regional daemons";

function longValueDrawing(trigger: Locator): Promise<string[]> {
  return trigger.evaluate(async (node) => {
    await Promise.all(node.getAnimations({ subtree: true }).map((animation) => animation.finished));
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    let text = walker.nextNode();
    while (text !== null && (text.textContent ?? "").trim() === "") text = walker.nextNode();
    const holder = text?.parentElement;
    if (text === null || holder === null || holder === undefined) return ["it holds no text"];
    const style = getComputedStyle(node);
    const box = node.getBoundingClientRect();
    const contentRight =
      box.right - Number.parseFloat(style.borderRightWidth) - Number.parseFloat(style.paddingRight);
    const room =
      node.clientWidth -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight);
    const range = document.createRange();
    range.selectNodeContents(text);
    const width = range.getBoundingClientRect().width;
    if (width <= room) {
      return [`its value is ${Math.round(width)} px wide, which fits its ${Math.round(room)} px`];
    }
    const wrong: string[] = [];
    const element = `the value's own element, a ${holder.tagName.toLowerCase()}`;
    if (!(holder.scrollWidth > holder.clientWidth)) {
      wrong.push(
        `${element}, is as wide as the value, so a box around it cuts it with no ellipsis`
      );
    }
    const ending = getComputedStyle(holder).textOverflow;
    if (ending !== "ellipsis") wrong.push(`${element}, ends it in "${ending}", not an ellipsis`);
    const chevron = node.querySelector("svg");
    if (chevron === null) {
      wrong.push("it draws no chevron");
    } else {
      const own = chevron.getBoundingClientRect();
      if (Math.abs(own.width - 16) > 0.5 || Math.abs(own.right - contentRight) > 1) {
        wrong.push(
          `its chevron is ${own.width} px wide at ${Math.round(own.left)}-${Math.round(own.right)} px, not whole at the trigger's end, ${Math.round(contentRight)} px`
        );
      }
    }
    return wrong;
  });
}

// SLOW(>=2s): three pages and a document version, four lists each picked from at 1024x768.
test("a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768", async ({
  page,
}) => {
  await page.setViewportSize({ height: 768, width: 1024 });
  await createProject({ key: "CORE", name: "Core" });
  const longEpic = await createIssue({ project: "CORE", title: LONG_TITLE });
  const shortEpic = await createIssue({ project: "CORE", title: "Short epic" });
  for (const epic of [longEpic, shortEpic]) await patchIssue(epic.key, { labels: ["epic"] });
  const member = await createIssue({
    project: "CORE",
    parent: shortEpic.key,
    title: "Handover step",
  });
  const documented = await createIssue({
    project: "CORE",
    spec: "The lease passes at noon.\n",
    title: "Lease handover",
  });
  await createNamedVersion(documented.primary_artifact_id, LONG_TITLE);
  const wrong: string[] = [];
  const pick = async (trigger: Locator, word: string) => {
    await trigger.click();
    await expect(listOf(trigger).getByRole("combobox")).toBeFocused();
    await page.keyboard.type(word);
    await expect(listOf(trigger).getByRole("option")).toHaveCount(1);
    await page.keyboard.press("Enter");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
  };
  const read = async (name: string, trigger: Locator) => {
    await expect(trigger, `${name} does not show the value picked`).toContainText(LONG_TITLE);
    // The value was waited for above, and `longValueDrawing` waits out the trigger's animations
    // before it measures, so the drawing read is the settled one.
    for (const what of await longValueDrawing(trigger)) wrong.push(`${name}: ${what}`);
  };

  await openIssuesTab(page, "CORE", "List");
  await page
    .getByTestId("main-content")
    .getByRole("checkbox", { exact: true, name: `Select ${member.key}` })
    .check();
  const moveTo = listTrigger(page, "Move to epic");
  await pick(moveTo, "regional");
  await read("the List's Move to epic", moveTo);

  await page.goto("/projects/CORE/issues?group=epic");
  await page
    .getByRole("row")
    .filter({ has: page.getByRole("button", { name: /Short epic/ }) })
    .getByRole("button", { name: "Epic actions ▾" })
    .click();
  const mergeInto = listTrigger(page, "Merge into another epic");
  await pick(mergeInto, "regional");
  await read("an epic's Merge into another epic", mergeInto);

  await page.goto(`/issues/${documented.key}/spec`);
  const version = listTrigger(page, "Version");
  await pick(version, "regional");
  await read("the Spec tab's Version", version);
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): one issue page at two widths, Edit priorities opened and dismissed four times.
test("Edit priorities opens its list in view with the focus in its text box, and Escape gives the focus back, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Harbour crane" });
  await createPriority({ owner: "alice", title: "Ship the daemon" });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const press of ["Enter", "click"] as const) {
      const at = `${size.width}x${size.height}, by ${press}`;
      await page.goto(`/issues/${issue.key}`);
      await openIssueDetails(page);
      const trigger = page
        .getByTestId("issue-header")
        .getByRole("button", { exact: true, name: "Edit priorities" });
      await expect(trigger).toBeVisible();
      if (press === "Enter") {
        await trigger.focus();
        await page.keyboard.press("Enter");
      } else {
        await trigger.click();
      }
      const panel = listOf(trigger);
      await expect(panel, `${at}: Edit priorities opened no list`).toBeVisible();
      const search = panel.getByRole("combobox", { name: "Priority to advance" });
      const focused = await expect(search)
        .toBeFocused()
        .then(
          () => true,
          () => false
        );
      if (!focused) {
        const holder = await page.evaluate(
          () =>
            `${document.activeElement?.tagName.toLowerCase()} "${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent?.trim().slice(0, 40)}"`
        );
        wrong.push(`${at}: the focus is on ${holder}, not on Priority to advance`);
      }
      const placed = await expect
        .poll(() =>
          panel.evaluate((node) => {
            const box = node.getBoundingClientRect();
            const inWindow =
              box.left >= 0 &&
              box.right <= window.innerWidth &&
              box.top >= 0 &&
              box.bottom <= window.innerHeight;
            return inWindow
              ? "whole"
              : `at ${Math.round(box.left)}-${Math.round(box.right)} x ${Math.round(box.top)}-${Math.round(box.bottom)} px in ${window.innerWidth}x${window.innerHeight}`;
          })
        )
        .toBe("whole")
        .then(
          () => "whole",
          async () =>
            panel.evaluate((node) => {
              const box = node.getBoundingClientRect();
              return `at ${Math.round(box.left)}-${Math.round(box.right)} x ${Math.round(box.top)}-${Math.round(box.bottom)} px in ${window.innerWidth}x${window.innerHeight}`;
            })
        );
      if (placed !== "whole") {
        wrong.push(`${at}: the Priorities list stands ${placed}, out of the window`);
      }
      await page.keyboard.press("Escape");
      await expect(trigger, `${at}: Escape left the list open`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      const back = await expect(trigger)
        .toBeFocused()
        .then(
          () => true,
          () => false
        );
      if (!back) {
        const holder = await page.evaluate(
          () =>
            `${document.activeElement?.tagName.toLowerCase()} "${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent?.trim().slice(0, 40)}"`
        );
        wrong.push(`${at}: Escape left the focus on ${holder}, not on Edit priorities`);
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): 39 Inbox rows seeded, and at two widths one thread and then two dismissed deep in
test("a bulk Dismiss deep in the Inbox's list hands the focus to the row now at the marked row's place, and scrolls by no more than the line that closes above the list and what shows that row whole @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const seedQuestion = async (title: string) => {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question: `${title}: what is the rule?` }, SURFACE_SESSION);
  };
  for (let index = 0; index < 12; index++) await seedQuestion(`Early ask ${index}`);
  for (let index = 0; index < 7; index++) {
    const issue = await createIssue({ project: "CORE", title: `Thread issue ${index}` });
    await seedCommentThread(issue.key, `Thread ${index}: when does it run?`, "At 03:00.");
  }
  for (let index = 0; index < 20; index++) await seedQuestion(`Late ask ${index}`);
  const list = page.getByTestId("inbox-list");
  const rows = page.locator("[data-inbox-row]");
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const inboxRowOf = (id: string) => page.locator(`[data-inbox-row="${id}"]`);
  const landing = () =>
    page.evaluate(() => {
      const frame = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
      const scrollTop = Math.round(frame?.scrollTop ?? 0);
      const scrollY = Math.round(window.scrollY);
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return {
          inSight: false,
          isRow: false,
          name: "the body",
          row: null,
          scrollTop,
          scrollY,
          top: null,
        };
      }
      const own = focused.getBoundingClientRect();
      const clip = frame?.getBoundingClientRect();
      const top = Math.max(0, clip?.top ?? 0);
      const bottom = Math.min(window.innerHeight, clip?.bottom ?? window.innerHeight);
      const label =
        focused instanceof HTMLInputElement || focused instanceof HTMLSelectElement
          ? focused.labels?.[0]?.textContent?.trim()
          : undefined;
      return {
        inSight:
          own.top >= top - 1 &&
          own.bottom <= bottom + 1 &&
          own.left >= -1 &&
          own.right <= window.innerWidth + 1,
        isRow: focused.matches("[data-inbox-row]"),
        name:
          focused.getAttribute("aria-label") ||
          label ||
          focused.textContent?.trim().slice(0, 40) ||
          focused.tagName.toLowerCase(),
        row: focused.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null,
        scrollTop,
        scrollY,
        top: Math.round(own.top),
      };
    });
  const rowAndList = (id: string | null) =>
    page.evaluate((rowId) => {
      const frame = document.querySelector('[data-testid="inbox-list"]');
      const row =
        rowId === null
          ? document.activeElement?.closest("[data-inbox-row]")
          : document.querySelector(`[data-inbox-row="${CSS.escape(rowId)}"]`);
      const box = frame?.getBoundingClientRect();
      const { overflowY } = frame === null ? { overflowY: "visible" } : getComputedStyle(frame);
      const listScrolls =
        frame !== null &&
        (overflowY === "auto" || overflowY === "scroll") &&
        frame.scrollHeight > frame.clientHeight;
      const rect = row?.getBoundingClientRect();
      return {
        listScrolls,
        listTop: (box?.top ?? 0) + window.scrollY,
        rowHeight: rect?.height ?? 0,
        rowTop: rect?.top ?? null,
        viewBottom: Math.min(box?.bottom ?? window.innerHeight, window.innerHeight),
        viewTop: Math.max(box?.top ?? 0, 0),
      };
    }, id);
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const count of [1, 2]) {
      const where = `Inbox at ${size.width}x${size.height}, ${count} thread${count === 1 ? "" : "s"} dismissed`;
      await page.goto("/?group=none");
      await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(30);
      await expect(page.locator('[data-inbox-row^="reply:"]').first()).toBeAttached();
      // One read of the order: both reads are drawn, and nothing moves the list before the marks.
      const order = await rows.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
      );
      let first = -1;
      for (let index = 12; first === -1 && index + count < order.length; index++) {
        if (order.slice(index, index + count).every((id) => id.startsWith("reply:"))) first = index;
      }
      expect(first, `${where}: no ${count} threads twelve rows down`).toBeGreaterThanOrEqual(12);
      const marked = order.slice(first, first + count);
      const after = order[first + count] as string;
      const afterName = await inboxRowOf(after)
        .getByRole("checkbox")
        .first()
        .getAttribute("aria-label");
      await inboxRowOf(marked[0] as string).evaluate((node) => {
        const by = node.getBoundingClientRect().top;
        for (let box = node.parentElement; box !== null; box = box.parentElement) {
          const { overflowY } = getComputedStyle(box);
          if (
            (overflowY === "auto" || overflowY === "scroll") &&
            box.scrollHeight > box.clientHeight
          ) {
            const view = box.getBoundingClientRect();
            box.scrollTop += by - (view.top + view.height * 0.4);
            return;
          }
        }
        window.scrollBy(0, by - window.innerHeight * 0.4);
      });
      await settledScrollTop(list);
      await settledScrollTop(page);
      for (const id of [...marked].reverse()) {
        const box = inboxRowOf(id).getByRole("checkbox").first();
        await box.focus();
        await page.keyboard.press("Space");
        await expect(box).toBeChecked();
      }
      await expect(bar).toContainText(`${count} selected`);
      await bar.getByRole("button", { exact: true, name: "Dismiss selected threads" }).focus();
      await nextFrames(page);
      // One instant is the point: where the list and the window stand just before the press.
      const before = await landing();
      // One instant is the point here too: where the row marked last stands on screen and where
      // the list's box stands in the page, just before the press.
      const stood = await rowAndList(marked[0] as string);
      await page.keyboard.press("Enter");
      for (const id of marked) await expect(inboxRowOf(id)).toHaveCount(0);
      await expect(bar).toHaveCount(0);
      await nextFrames(page);
      await nextFrames(page);
      // One read is the answer: every hand-off of the press has run, and nothing else moves.
      const now = await landing();
      const numbers = `window.scrollY ${before.scrollY} -> ${now.scrollY}, list scrollTop ${before.scrollTop} -> ${now.scrollTop}`;
      if (now.row === null || marked.includes(now.row)) {
        wrong.push(`${where}: the focus is on ${now.name}, in no listed row (${numbers})`);
      } else if (!now.inSight) {
        wrong.push(
          `${where}: the focus is on ${now.name}, out of sight at ${now.top} px in a ${size.height} px window (${numbers})`
        );
      } else if (now.row !== after || !now.isRow) {
        wrong.push(
          `${where}: the focus is on ${now.name}, not on the row of "${afterName}", the row now at the marked row's place (${numbers})`
        );
      }
      // The focused row takes the last marked row's place, or the nearest edge that shows it
      // whole (`nearestEdgeTop`). Only the scroller that shows the row moves for this adjustment.
      // The window also adjusts for any height removed above the list. Below 768 px, Mark all
      // read is in the Inbox options panel, so its removal closes no line in the header.
      // Read the list and focused row after the focus hand-off and scroll finish.
      const placed = await rowAndList(null);
      const closed = stood.listTop - placed.listTop;
      const atPlace =
        stood.rowTop === null
          ? null
          : nearestEdgeTop(stood.rowTop, placed.rowHeight, placed.viewTop, placed.viewBottom);
      if (placed.rowTop === null || atPlace === null || Math.abs(placed.rowTop - atPlace) > 1) {
        wrong.push(
          `${where}: the row of ${now.name} stands at ${placed.rowTop} px, not where the row marked last stood, at ${stood.rowTop} px, nor at the nearest edge that shows it whole there, ${atPlace} px (${numbers})`
        );
      }
      const shown = stood.rowTop === null || atPlace === null ? 0 : stood.rowTop - atPlace;
      const [windowBy, listBy] = placed.listScrolls ? [-closed, shown] : [shown - closed, 0];
      if (
        Math.abs(now.scrollY - before.scrollY - windowBy) > 1 ||
        Math.abs(now.scrollTop - before.scrollTop - listBy) > (listBy === 0 ? 0 : 1)
      ) {
        wrong.push(
          `${where}: the press scrolled by more than the ${Math.round(closed)} px that closed above the list and the ${Math.round(shown)} px that show ${now.name} whole: ${numbers}`
        );
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

function nearestEdgeTop(top: number, height: number, viewTop: number, viewBottom: number): number {
  const bottom = top + height;
  const fits = height <= viewBottom - viewTop;
  if ((top >= viewTop && bottom <= viewBottom) || (top < viewTop && bottom > viewBottom)) {
    return top;
  }
  return top < viewTop === fits ? viewTop : viewBottom - height;
}

// SLOW(>=2s): at each of two widths, an epic of ninety issues and an epic of two seeded, each merged
test("an epic group's Merge hands the focus from its Epic actions to the Epic actions of the heading line now at their place once its line goes, or of the line before it where the group was drawn last, never the column head or the body, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(240_000);
  let holding = "";
  const held: Route[] = [];
  await page.route(/\/api\/v1\/issues\/[^/?]+$/, async (route) => {
    const request = route.request();
    if (
      request.method() !== "PATCH" ||
      holding === "" ||
      new URL(request.url()).pathname !== `/api/v1/issues/${holding}`
    ) {
      return route.fallback();
    }
    held.push(route);
  });
  const headings = page.getByTestId("issues-table-scroll").locator("[data-hand-off-container]");
  const lineOf = (name: string) =>
    page.locator("tr", { has: page.getByRole("link", { exact: true, name }) });
  const landing = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { inHead: false, line: null, name: "the body", whole: false };
      }
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      const frame = scroller?.getBoundingClientRect();
      const head = scroller?.querySelector("thead th")?.getBoundingClientRect();
      const own = focused.getBoundingClientRect();
      const top = Math.max(0, frame?.top ?? 0, head?.bottom ?? 0);
      const bottom = Math.min(window.innerHeight, frame?.bottom ?? window.innerHeight);
      const left = Math.max(0, frame?.left ?? 0);
      const right = Math.min(window.innerWidth, frame?.right ?? window.innerWidth);
      return {
        inHead: focused.closest("thead") !== null,
        line:
          focused
            .closest("[data-hand-off-container]")
            ?.querySelector("a[href]")
            ?.textContent?.trim() ?? null,
        name:
          focused.getAttribute("aria-label") ||
          focused.textContent?.trim().slice(0, 40) ||
          focused.tagName.toLowerCase(),
        whole:
          own.top >= top - 1 &&
          own.bottom <= bottom + 1 &&
          own.left >= left - 1 &&
          own.right <= right + 1,
      };
    });
  const wrong: string[] = [];
  for (const [step, size] of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ].entries()) {
    for (const merge of [
      { drawn: "first", issues: 90, prefix: "MF" },
      { drawn: "last", issues: 2, prefix: "ML" },
    ] as const) {
      const where = `project List at ${size.width}x${size.height}, the source drawn ${merge.drawn}`;
      const key = `${merge.prefix}${step === 0 ? "A" : "B"}`;
      await createProject({ key, name: `Merge ${merge.drawn} ${size.width}` });
      const keys: Record<string, string> = {};
      for (const title of merge.drawn === "first"
        ? ["Table epic", "Other epic"]
        : ["Other epic", "Table epic"]) {
        const epic = await createIssue({ labels: ["epic"], project: key, title });
        keys[title] = epic.key;
      }
      const source = keys["Table epic"] ?? "";
      const target = keys["Other epic"] ?? "";
      for (let batch = 0; batch < merge.issues; batch += 10) {
        await Promise.all(
          Array.from({ length: Math.min(10, merge.issues - batch) }, (_, offset) =>
            createIssue({ parent: source, project: key, title: `Merged row ${batch + offset}` })
          )
        );
      }
      const sourceName = `${source} · Table epic`;
      const targetName = `${target} · Other epic`;
      const sourceLine = lineOf(sourceName);
      const sourceActions = sourceLine.getByRole("button", { name: "Epic actions ▾" });
      await page.setViewportSize(size);
      await page.goto(`/projects/${key}/issues?group=epic`);
      await sourceActions.click();
      await pickFromList(listTrigger(page, "Merge into another epic"), "Other epic");
      await page.getByRole("button", { name: "Merge…" }).click();
      holding = source;
      await page
        .getByRole("dialog", { name: "Merge this epic?" })
        .getByRole("button", { exact: true, name: "Merge" })
        .click();
      await expect(sourceActions, `${where}: the confirm kept no focus there`).toBeFocused();
      await expect(page.locator(`[data-issue-row="${source}"]`)).toBeAttached({ timeout: 60_000 });
      await expect(headings).toHaveCount(2);
      await expect(headings.nth(merge.drawn === "first" ? 0 : 1)).toContainText(sourceName);
      await expect(headings.nth(merge.drawn === "first" ? 1 : 0)).toContainText(targetName);
      await expect(sourceActions, `${where}: the focus left before the close`).toBeFocused();
      await expect
        .poll(() => held.length, { message: `${where}: the source's close was never sent` })
        .toBeGreaterThan(0);
      holding = "";
      for (const route of held.splice(0)) await route.continue().catch(() => undefined);
      await expect(sourceLine).toHaveCount(0, { timeout: 30_000 });
      await expect(
        page.getByRole("region", { name: "Project issues" }).getByRole("status")
      ).toContainText("Merged “Table epic” into “Other epic”.");
      await expect(
        lineOf(targetName).getByRole("button", { name: "Epic actions ▾" })
      ).not.toHaveAttribute("aria-disabled", "true");
      await nextFrames(page);
      await nextFrames(page);
      // One read is the answer: the merge and the read after it are over, and nothing moves now.
      const now = await landing();
      const said = `the focus is on ${now.name}${now.line === null ? "" : ` in the heading line of ${now.line}`}`;
      if (now.inHead || now.name !== "Epic actions ▾" || now.line !== targetName) {
        wrong.push(`${where}: ${said}, not on the Epic actions of ${targetName}`);
      } else if (!now.whole) {
        wrong.push(`${where}: ${said}, not wholly in sight`);
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): eight pages opened at two widths over three seeded fixtures, with rows marked, the
test("no list of options on R2's pages lacks a text box: no page draws a native select, at 1440 and 390", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const real = await seedRealStackSurfaces();
  const scene = { ...(await seedSurfaces()), deliveryQuery: real.deliveryQuery };
  const nativeSelects = (root: Locator) =>
    root.evaluate((node) =>
      [...node.querySelectorAll("select")]
        .filter((select) => select.getClientRects().length > 0)
        .map((select) => {
          const label = select.labels?.[0];
          const words =
            label === undefined
              ? ""
              : [...label.childNodes]
                  .filter((part) => part.nodeType === Node.TEXT_NODE)
                  .map((part) => part.textContent ?? "")
                  .join("")
                  .trim();
          return select.getAttribute("aria-label") || words || select.title || "unnamed";
        })
    );
  const wrong: string[] = [];
  const refuse = (where: string, selects: readonly string[]) => {
    const counted = new Map<string, number>();
    for (const select of selects) {
      const control = select.replace(/\b[A-Z][A-Z0-9]*-\d+\b.*$/, "<row>");
      counted.set(control, (counted.get(control) ?? 0) + 1);
    }
    if (counted.size === 0) return;
    const names = [...counted].map(([control, count]) =>
      count > 1 ? `"${control}" x${count}` : `"${control}"`
    );
    wrong.push(`${where}: ${names.join(", ")} list options in a native select with no text box`);
  };
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const name of [
      "Inbox",
      "Inbox drawer",
      "project List",
      "project Board",
      "Agents page",
      "Delivery page",
      "search bar",
      "Artifacts tab",
    ] as const) {
      const surface = await openSurface(page, name, scene, { phone: size.width < 1280 });
      if (name === "Inbox" && hasReadingPane(page)) {
        await surface.firstRow.locator("time").first().click();
        await expect(surface.firstRow).toHaveAttribute("data-inbox-selected", "true");
      }
      await surface.select?.();
      if (name === "Agents page") {
        await surface.root
          .getByRole("checkbox", { exact: true, name: "Select all matching agents" })
          .check();
        await expect(surface.root.getByRole("region", { name: "Broadcast" })).toBeVisible();
      }
      const root = name === "Artifacts tab" ? page.locator("#issue-artifacts-panel") : surface.root;
      refuse(`${name} at ${size.width}x${size.height}`, await nativeSelects(root));
      if (name === "Delivery page") {
        await page.goto(`/delivery?${real.deliveryQuery}`);
        await expect(page.getByTestId("delivery-chart")).toBeVisible();
        const timeline = await nativeSelects(surface.root);
        refuse(`Delivery page timeline at ${size.width}x${size.height}`, timeline);
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two pages opened twice each at 390 px, once with no narrowing and once with more
test("at 390 px narrowings over one line scroll nothing in the bar sideways and move no first row, on the Inbox and the project List", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const labels = [
    "alpha-rollout-review",
    "beta-ledger-mirror",
    "gamma-clock-drift",
    "delta-replay-window",
    "epsilon-lease-handover",
    "zeta-budget-plan",
  ];
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["Rollout order", "Rollout budget", "Ledger mirror", "Clock drift"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { labels, status: "todo" });
    await createAsk(issue.key, { question: `${title}: what is the rule?` }, SURFACE_SESSION);
  }
  await page.setViewportSize({ height: 664, width: 390 });
  await openIssuesTab(page, "CORE", "List");
  const row = controlRow(page.getByTestId("main-content"));
  const wrong: string[] = [];
  for (const [name, address, narrowed, rows] of [
    [
      "Inbox",
      "/",
      "/?priority=P0,P1,P2,P3,none&urgency=blocking,high,med,low,none&type=question,decision,approval,comment,message,agent&project=CORE,none",
      "[data-inbox-row]",
    ],
    [
      "project List",
      "/projects/CORE/issues",
      `/projects/CORE/issues?${labels.map((label) => `label=${label}`).join("&")}&needs-you=1&status=todo&f.key=CORE`,
      "[data-issue-row]",
    ],
  ] as const) {
    const at = `${name} at 390x664 with narrowings over one line`;
    const firstRow = page.locator(rows).first();
    await page.goto(address);
    await expect(firstRow).toBeVisible();
    await resetScroll(page, firstRow);
    // One read is the measure: the list is drawn with no narrowing, scrolled to its top.
    const plain = await topOf(firstRow);
    await page.goto(narrowed);
    await expect(firstRow).toBeVisible();
    if (name === "Inbox") {
      const options = page.getByRole("button", { exact: true, name: "Inbox options" });
      await expect(options).toHaveAccessibleDescription("18 active filters");
      await showPhoneOptions(page);
    }
    await expect(
      control(rowControls(page.getByTestId("main-content")), CONTROL.panelTrigger),
      `${at}: the trigger does not count the narrowings`
    ).toHaveAccessibleName(name === "Inbox" ? "Filter · 18" : "Filter · 9");
    if (name === "Inbox") await hidePhoneOptions(page);
    await expect(
      control(row, CONTROL.chip),
      `${at}: chips stand in the narrow bar's line`
    ).toHaveCount(0);
    await resetScroll(page, firstRow);
    await nextFrames(page);
    // One read is the measure: the bar stands for the narrowings and the list is at its top.
    const top = await topOf(firstRow);
    if (Math.abs(top - plain) > 1) {
      wrong.push(
        `${at}: the first row moved from ${Math.round(plain)} px to ${Math.round(top)} px, though the bar never grows`
      );
    }
    // One read is the answer: the chips are drawn, and nothing redraws the row now.
    const read = await row.evaluate((node) => {
      const box = node.getBoundingClientRect();
      const scrolls = [node, ...node.querySelectorAll<HTMLElement>("*")]
        .filter((element) => {
          const { overflowX } = getComputedStyle(element);
          const scrollable = overflowX === "auto" || overflowX === "scroll";
          return (
            (scrollable || element.hasAttribute("data-chip-strip")) &&
            element.scrollWidth > element.clientWidth + 1
          );
        })
        .map(
          (element) =>
            `${element.hasAttribute("data-chip-strip") ? "the chip strip" : element.tagName.toLowerCase()} (overflow-x ${getComputedStyle(element).overflowX}, scrollWidth ${element.scrollWidth} against clientWidth ${element.clientWidth})`
        );
      const outside = [...node.querySelectorAll<HTMLElement>("a, button, input, select")]
        .filter((element) =>
          element.checkVisibility({ opacityProperty: true, visibilityProperty: true })
        )
        .flatMap((element) => {
          const own = element.getBoundingClientRect();
          return own.left < box.left - 1 || own.right > box.right + 1
            ? [
                `"${element.getAttribute("aria-label") ?? (element.textContent ?? "").trim()}" at ${Math.round(own.left)}..${Math.round(own.right)} px`,
              ]
            : [];
        });
      return { left: Math.round(box.left), outside, right: Math.round(box.right), scrolls };
    });
    for (const scroll of read.scrolls) wrong.push(`${at}: ${scroll} scrolls sideways`);
    if (read.outside.length > 0) {
      wrong.push(
        `${at}: ${read.outside.length} controls stand outside the row's ${read.left}..${read.right} px: ${read.outside.join(", ")}`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): three comment threads seeded at each of two widths, and the Inbox opened at each.
test("a thread's Dismiss in the Inbox's list scrolls nothing, at 1440 and 390 @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const list = page.getByTestId("inbox-list");
  const standing = () =>
    page.evaluate(() => {
      const frame = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      const scroller = document.scrollingElement ?? document.documentElement;
      const scroll = {
        farthestTop: frame === null ? 0 : Math.round(frame.scrollHeight - frame.clientHeight),
        farthestY: Math.round(scroller.scrollHeight - scroller.clientHeight),
        pane:
          column === null
            ? null
            : {
                farthest: Math.round(column.scrollHeight - column.clientHeight),
                top: Math.round(column.scrollTop),
              },
        scrollTop: Math.round(frame?.scrollTop ?? 0),
        scrollY: Math.round(window.scrollY),
      };
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { ...scroll, name: "the body", top: null };
      }
      const words = (focused.getAttribute("aria-label") || focused.textContent || "")
        .trim()
        .slice(0, 60);
      return {
        ...scroll,
        name: `${focused.tagName.toLowerCase()} "${words}"`,
        top: Math.round(focused.getBoundingClientRect().top),
      };
    });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Inbox at ${size.width}x${size.height}`;
    const issue = await createIssue({ project: "CORE", title: `Mirror lag at ${size.width}` });
    for (const word of ["first", "second", "third"]) {
      await seedCommentThread(
        issue.key,
        `Is the ${word} mirror caught up at ${size.width}?`,
        "It is."
      );
    }
    await page.goto("/");
    const dismissable = page
      .locator("[data-inbox-row]")
      .filter({ has: page.locator("[data-inbox-dismiss]") });
    await expect(dismissable.nth(2)).toBeVisible();
    const target = (await dismissable.first().getAttribute("data-inbox-row")) ?? "";
    const row = page.locator(`[data-inbox-row="${target}"]`);
    await row.locator("[data-inbox-dismiss]").focus();
    await nextFrames(page);
    // One instant is the point: where the window, the list and the reading column stand just
    // before the press.
    const before = await standing();
    await page.keyboard.press("Enter");
    await expect(row).toHaveCount(0);
    await settledScrollTop(list);
    await settledScrollTop(page);
    if (before.pane !== null) await settledScrollTop(page.getByTestId("inbox-pane-scroller"));
    // One read is the answer: every box holds still, and nothing else moves them.
    const now = await standing();
    const columnNumbers =
      before.pane === null || now.pane === null
        ? ""
        : `, reading column scrollTop ${before.pane.top} -> ${now.pane.top} (farthest ${now.pane.farthest})`;
    const numbers = `window.scrollY ${before.scrollY} -> ${now.scrollY} (farthest ${now.farthestY}), list scrollTop ${before.scrollTop} -> ${now.scrollTop} (farthest ${now.farthestTop})${columnNumbers}`;
    const windowClamped = now.scrollY >= now.farthestY - 1 && before.scrollY > now.farthestY;
    const listClamped = now.scrollTop >= now.farthestTop - 1 && before.scrollTop > now.farthestTop;
    if (Math.abs(now.scrollY - before.scrollY) > 1 && !windowClamped) {
      wrong.push(
        `${where}: after Enter on the first thread's Dismiss the window scrolled ${now.scrollY - before.scrollY} px, with the focus on ${now.name} at ${now.top} px (${numbers})`
      );
    }
    if (Math.abs(now.scrollTop - before.scrollTop) > 1 && !listClamped) {
      wrong.push(
        `${where}: after Enter on the first thread's Dismiss the list scrolled ${now.scrollTop - before.scrollTop} px, with the focus on ${now.name} at ${now.top} px (${numbers})`
      );
    }
    if (before.pane !== null && now.pane !== null) {
      const columnClamped =
        now.pane.top >= now.pane.farthest - 1 && before.pane.top > now.pane.farthest;
      if (Math.abs(now.pane.top - before.pane.top) > 1 && !columnClamped) {
        wrong.push(
          `${where}: after Enter on the first thread's Dismiss the reading column scrolled ${now.pane.top - before.pane.top} px, with the focus on ${now.name} at ${now.top} px (${numbers})`
        );
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

test("a thread's Dismiss in the Inbox's list leaves a reading column that can scroll where it stood, at 1440 @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.setViewportSize({ height: 900, width: 1440 });
  const issue = await createIssue({ project: "CORE", title: "Mirror lag with a long reply" });
  const reply = Array.from({ length: 40 }, (_, line) => `Line ${line + 1} of the report.`).join(
    "\n\n"
  );
  for (const word of ["first", "second", "third"]) {
    await seedCommentThread(issue.key, `Is the ${word} mirror caught up?`, reply);
  }
  await page.goto("/");
  const dismissable = page
    .locator("[data-inbox-row]")
    .filter({ has: page.locator("[data-inbox-dismiss]") });
  await expect(dismissable.nth(2)).toBeVisible();
  const target = (await dismissable.first().getAttribute("data-inbox-row")) ?? "";
  const row = page.locator(`[data-inbox-row="${target}"]`);
  await row.locator("[data-inbox-dismiss]").focus();
  await nextFrames(page);
  const column = page.getByTestId("inbox-pane-scroller");
  const standing = () =>
    column.evaluate((box) => ({
      farthest: Math.round(box.scrollHeight - box.clientHeight),
      top: Math.round(box.scrollTop),
    }));
  await expect
    .poll(async () => (await standing()).farthest, {
      message: "the reading column can scroll before the press",
    })
    .toBeGreaterThan(0);
  await settledScrollTop(column);
  const before = await standing();
  await page.keyboard.press("Enter");
  await expect(row).toHaveCount(0);
  await settledScrollTop(column);
  const now = await standing();
  const clamped = now.top >= now.farthest - 1 && before.top > now.farthest;
  expect(
    Math.abs(now.top - before.top) <= 1 || clamped,
    `after Enter on the first thread's Dismiss the reading column scrolled from ${before.top} to ${now.top} px (farthest ${before.farthest} -> ${now.farthest})`
  ).toBe(true);
});

// SLOW(>=2s): three questions seeded and the Inbox opened at each of two widths, and a decline
test("the Inbox's Decline dialog keeps the keyboard focus inside itself while its write is out, and the reading column keeps it on a control after it lands @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const asker = {
    actor: { id: "e2e-decline-asker", kind: "session" as const },
    as: "agent" as const,
  };
  const held: Route[] = [];
  await page.route("**/api/v1/asks/*/decline", async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    held.push(route);
  });
  const inDialog = '[role="dialog"][aria-label="Decline to answer"]';
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Inbox at ${size.width}x${size.height}`;
    const asks: string[] = [];
    for (const what of ["lease format", "rollout order", "cache size"]) {
      const issue = await createIssue({ project: "CORE", title: `The ${what} at ${size.width}` });
      await patchIssue(issue.key, { assignee: "alice" });
      const question = `Which ${what} at ${size.width}?`;
      const ask = await createAsk(
        issue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question },
        asker
      );
      asks.push(ask.id);
    }
    await page.goto("/");
    for (const id of asks) await expect(inboxRow(page, id)).toBeVisible();
    const target = asks[0] ?? "";
    const card = await askCard(page, target);
    await pressMenuItem(card, "decline");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByLabel("Note (optional)")).toBeFocused();
    await page.keyboard.type("Not ours to decide.");
    await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(
        () => new Set(held.map((route) => route.request().headers()["idempotency-key"])).size,
        `${where}: the decline was never sent`
      )
      .toBe(1);
    await expect(dialog.getByRole("button", { name: "Declining…" })).toBeVisible();
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: the decline is held, and its press's renders have all run.
    const holding = await focusPlace(page, inDialog);
    if (!holding.inside) {
      wrong.push(
        `${where}: with the decline held the focus is on ${holding.name}, outside the open Decline to answer dialog`
      );
    }
    await page.keyboard.press("Tab");
    await nextFrames(page);
    // One read is the answer: the Tab has moved the focus, and its renders have run.
    const tabbed = await focusPlace(page, inDialog);
    if (!tabbed.inside) {
      wrong.push(
        `${where}: with the decline held a Tab moves the focus to ${tabbed.name}, outside the open Decline to answer dialog`
      );
    }
    for (const route of held.splice(0)) await route.continue();
    await expect(dialog).toHaveCount(0);
    await expect(inboxRow(page, target)).toHaveCount(0);
    if (hasReadingPane(page)) {
      await settledScrollTop(page);
      await nextFrames(page);
      // One read is the answer: the decline has landed, its row is gone, the window holds still.
      const landed = await focusPlace(page);
      if (landed.body) {
        wrong.push(`${where}: after the decline lands the focus is on the body`);
      } else if (!landed.inSight) {
        wrong.push(
          `${where}: after the decline lands the focus is on ${landed.name}, out of sight (window.scrollY ${landed.scrollY})`
        );
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): a question's backlinks read answered, failed over its answer and retried in the
test("the Inbox card's Referenced by Retry keeps the keyboard focus while its read is out @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const asker = {
    actor: { id: "e2e-backlink-asker", kind: "session" as const },
    as: "agent" as const,
  };
  const reads = { held: [] as Route[], mode: "answer" as "answer" | "fail" | "hold", target: "" };
  await page.route(
    (url) =>
      url.pathname === "/api/v1/references" &&
      reads.target !== "" &&
      (url.searchParams.get("to") ?? "").includes(reads.target),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      if (reads.mode === "hold") {
        reads.held.push(route);
        return;
      }
      if (reads.mode === "answer") return route.continue();
      await route.fulfill({
        body: JSON.stringify({ code: "INTERNAL", error: "The backlinks read failed." }),
        contentType: "application/json",
        status: 500,
      });
    }
  );
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Inbox at ${size.width}x${size.height}`;
    const issue = await createIssue({ project: "CORE", title: `Rollout order at ${size.width}` });
    await patchIssue(issue.key, { assignee: "alice" });
    const ask = await createAsk(
      issue.key,
      {
        options: [{ label: "Ship" }, { label: "Hold" }],
        question: `Which rollout order at ${size.width}?`,
      },
      asker
    );
    const source = await createIssue({ project: "OPS", title: `Mirror plan at ${size.width}` });
    await createMessage(source.key, { body: `Depends on dispatch://${issue.key}/ask/${ask.id}.` });
    reads.mode = "answer";
    reads.target = ask.id;
    await page.goto("/");
    await expect(inboxRow(page, ask.id)).toBeVisible();
    const card = await askCard(page, ask.id);
    await card.getByRole("button", { name: /^Referenced by \(1\)$/ }).focus();
    await page.keyboard.press("Enter");
    const panel = card.getByRole("region", { name: "Referenced by" });
    await expect(panel.getByText(`Message · ${source.key}`).first()).toBeVisible();
    reads.mode = "fail";
    await createMessage(source.key, { body: `Again dispatch://${issue.key}/ask/${ask.id}.` });
    const failed = panel.getByText("Referenced by unavailable.");
    await expect(failed).toBeVisible();
    await panel.getByRole("button", { exact: true, name: "Retry" }).focus();
    reads.mode = "hold";
    await page.keyboard.press("Enter");
    await expect.poll(() => reads.held.length, `${where}: Retry sent no read`).toBe(1);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: Retry's read is held, and its press's renders have all run.
    const holding = await focusPlace(page);
    if (holding.body) {
      wrong.push(`${where}: with the read Retry sent held the focus is on the body`);
    }
    reads.mode = "answer";
    for (const route of reads.held.splice(0)) await route.continue();
    await expect(failed).toHaveCount(0);
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): four questions seeded with a follower and a subscriber, and an Unfollow and an
test("Unfollow and Unsubscribe on an Inbox card's recipients keep the keyboard focus on a control of the card while their write is out @webkit", async ({
  page,
}) => {
  test.setTimeout(150_000);
  await createProject({ key: "CORE", name: "Core" });
  const asker = { id: "e2e-recipients-asker", kind: "session" as const };
  const replier = { id: "e2e-recipients-replier", kind: "session" as const };
  const watcher = "e2e-recipients-watcher";
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: replier.id, title: "Replier (e2e)" },
    { session_id: watcher, title: "Watcher (e2e)" },
  ]);
  const writes = { held: [] as Route[], path: "" };
  await page.route(
    (url) => url.pathname === writes.path,
    async (route) => {
      if (route.request().method() !== "DELETE") return route.fallback();
      writes.held.push(route);
    }
  );
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const label of ["Unfollow", "Unsubscribe"] as const) {
      const where = `Inbox at ${size.width}x${size.height}, ${label}`;
      const issue = await createIssue({
        project: "CORE",
        title: `Who hears the ${label} at ${size.width}`,
      });
      await patchIssue(issue.key, { assignee: "alice" });
      const ask = await createAsk(
        issue.key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Ship the ${label} at ${size.width}?`,
        },
        { actor: asker, as: "agent" }
      );
      await createComment(
        issue.key,
        { ask_id: ask.id, body: "Tests are green on my side." },
        { actor: replier, as: "agent" }
      );
      await setInterests([
        { session_id: watcher, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
      ]);
      const who = label === "Unfollow" ? replier.id : watcher;
      writes.path =
        label === "Unfollow"
          ? `/api/v1/asks/${ask.id}/followers/${replier.id}`
          : `/api/v1/issues/${issue.key}/subscribers/${watcher}`;
      await page.goto("/");
      await expect(inboxRow(page, ask.id)).toBeVisible();
      const card = await askCard(page, ask.id);
      const inCard = `[data-testid="ask-${ask.id}"], [role="dialog"]:has([aria-label="Recipients"])`;
      const recipients = await openAskRecipients(card);
      await expect(recipients.getByRole("heading", { name: /^Reaches/ })).toHaveText(/^Reaches 3/);
      const chip = recipients
        .getByRole("listitem")
        .filter({ has: page.locator(`[title="${who}"]`) });
      const opener = chip.getByRole("button", { exact: true, name: label });
      await opener.focus();
      await page.keyboard.press("Enter");
      const dialog = page.getByRole("dialog", { name: label });
      await expect(dialog).toBeVisible();
      await dialog.getByRole("button", { exact: true, name: "Confirm" }).focus();
      await page.keyboard.press("Enter");
      await expect.poll(() => writes.held.length > 0, `${where}: Confirm sent no write`).toBe(true);
      await expect(dialog).toHaveCount(0);
      await nextFrames(page);
      await nextFrames(page);
      // One read is the answer: the write is held, and its press's renders have all run.
      const holding = await focusPlace(page, inCard);
      if (!holding.inside) {
        wrong.push(
          `${where}: with the write held the focus is on ${holding.name}, not on a control of the card`
        );
      }
      for (const route of writes.held.splice(0)) await route.continue();
      await expect(chip).toHaveCount(0);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): one issue's Conversation at two widths, its decided ask changed four times.
test("Change answer opens the answer form with its first choice whole in the window, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release train" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    SURFACE_SESSION
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const press of ["Enter", "click"] as const) {
      const at = `${size.width}x${size.height}, by ${press}`;
      await page.goto(`/issues/${issue.key}/conversation`);
      const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
      await expect(turn).toContainText("Answered by alice");
      const change = turn.getByRole("button", { name: "Change answer" });
      await change.scrollIntoViewIfNeeded();
      if (press === "Enter") {
        await change.focus();
        await page.keyboard.press("Enter");
      } else {
        await change.click();
      }
      const form = turn.locator("form").filter({ has: page.getByRole("radio", { name: "Ship" }) });
      await expect(form, `${at}: Change answer opened no answer form`).toBeVisible();
      const ship = form.getByRole("radio", { name: "Ship" });
      const whole = await expect
        .poll(() =>
          ship.evaluate((node) => {
            const box = node.getBoundingClientRect();
            return (
              box.top >= 0 &&
              box.bottom <= window.innerHeight &&
              box.left >= 0 &&
              box.right <= window.innerWidth
            );
          })
        )
        .toBe(true)
        .then(
          () => true,
          () => false
        );
      if (!whole) wrong.push(`${at}: the form's first choice, Ship, is not whole in the window`);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): an issue page opened at each of two widths, and its Status list walked by the arrows
test("the issue header's Status list keeps the option its arrows mark active wholly inside the list's box, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Statuses in sight" });
  const statuses = ISSUE_STATUSES.filter((status) => status !== "done");
  const activeOptionSight = () =>
    page.evaluate(() => {
      const id = document.activeElement?.getAttribute("aria-activedescendant") ?? "";
      const option = id === "" ? null : document.getElementById(id);
      const none = {
        bottom: 0,
        height: 0,
        inside: false,
        name: "no option",
        scrollTop: 0,
        shownBottom: 0,
        shownTop: 0,
        top: 0,
      };
      if (option === null) return none;
      const name = `"${(option.textContent ?? "").replace("✓", "").replace(/\s+/g, " ").trim()}"`;
      let found = option.parentElement;
      while (found !== null && !/(auto|scroll)/.test(getComputedStyle(found).overflowY)) {
        found = found.parentElement;
      }
      if (found === null) return { ...none, name };
      const box = found;
      const boxTop = box.getBoundingClientRect().top + box.clientTop;
      let shownTop = Math.max(boxTop, 0);
      let shownBottom = Math.min(boxTop + box.clientHeight, window.innerHeight);
      for (const child of box.children) {
        if (getComputedStyle(child).position !== "sticky") continue;
        const stuck = child.getBoundingClientRect();
        if (stuck.top <= boxTop + 1) shownTop = Math.max(shownTop, stuck.bottom);
        else if (stuck.bottom >= boxTop + box.clientHeight - 1) {
          shownBottom = Math.min(shownBottom, stuck.top);
        }
      }
      const own = option.getBoundingClientRect();
      const content = (y: number) => Math.round(y - boxTop + box.scrollTop);
      return {
        bottom: content(own.bottom),
        height: box.clientHeight,
        inside: own.top >= shownTop - 1 && own.bottom <= shownBottom + 1,
        name,
        scrollTop: Math.round(box.scrollTop),
        shownBottom: content(shownBottom),
        shownTop: content(shownTop),
        top: content(own.top),
      };
    });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `the issue header's Status at ${size.width}x${size.height}`;
    await page.goto(`/issues/${issue.key}/artifacts`);
    const trigger = listTrigger(page.getByTestId("issue-header"), "Status");
    await expect(trigger).toBeVisible();
    await trigger.focus();
    await page.keyboard.press("Enter");
    const panel = listOf(trigger);
    await expect(panel.getByRole("combobox", { name: "Search statuses" })).toBeFocused();
    await expect(panel.getByRole("option")).toHaveCount(statuses.length);
    for (let step = 0; step < statuses.length; step += 1) {
      if (step > 0) {
        await page.keyboard.press("ArrowDown");
        await nextFrames(page);
      }
      // One read is the answer: the key's render has run, and nothing else scrolls the box.
      const sight = await activeOptionSight();
      if (!sight.inside) {
        wrong.push(
          `${where}: after ${step} ArrowDown the list marks ${sight.name} active at ${sight.top}-${sight.bottom} px of its content, and its box shows ${sight.shownTop}-${sight.shownBottom} px of it (scrollTop ${sight.scrollTop}, height ${sight.height}): the active option is out of sight`
        );
        break;
      }
    }
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): eight questions seeded at each of two widths, and two snoozes of two marked rows
test("a second Enter on the held Snooze selected asks leaves the focus where the pick alone puts it once the snooze lands and the bar goes, never on the body @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  let holding = false;
  const held: Route[] = [];
  await page.route("**/api/v1/me/asks/*/snooze", async (route) => {
    if (route.request().method() !== "PUT" || !holding) return route.fallback();
    held.push(route);
  });
  const landingOf = (slots: Record<string, string>) =>
    page.evaluate((slots) => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { body: true, name: "the body", place: "the body" };
      }
      const words = (focused.getAttribute("aria-label") || focused.textContent || "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 40);
      const name = `${focused.tagName.toLowerCase()} "${words}"`;
      const row = focused.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow;
      if (row === undefined) return { body: false, name, place: name };
      const what = focused.matches('input[type="checkbox"]')
        ? "the checkbox"
        : `a ${focused.tagName.toLowerCase()}`;
      return { body: false, name, place: `${what} of ${slots[row] ?? "a row no pick seeded"}` };
    }, slots);
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const landings: Partial<
      Record<"no second Enter" | "a second Enter", { body: boolean; name: string; place: string }>
    > = {};
    for (const press of ["no second Enter", "a second Enter"] as const) {
      const where = `Snooze selected asks at ${size.width}x${size.height} with ${press}`;
      const ids: string[] = [];
      for (const part of ["below", "second marked", "first marked", "above"]) {
        const owner = await createIssue({
          force: true,
          project: "CORE",
          title: `Snooze the ${part} row at ${size.width} with ${press}`,
        });
        const question = `Defer the ${part} row at ${size.width} with ${press}?`;
        ids.push((await createAsk(owner.key, { question }, SURFACE_SESSION)).id);
      }
      const [below = "", second = "", first = "", above = ""] = ids;
      const slots = {
        [above]: "the row above the marked two",
        [first]: "the first marked row",
        [second]: "the second marked row",
        [below]: "the row below the marked two",
      };
      await page.goto("/");
      for (const id of ids) await expect(inboxRow(page, id)).toBeVisible();
      await inboxRow(page, first).getByRole("checkbox").first().check();
      await inboxRow(page, second).getByRole("checkbox").first().check();
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      const trigger = listTrigger(bar, "Snooze selected asks");
      await trigger.focus();
      holding = true;
      await page.keyboard.press("Enter");
      await page.keyboard.type("tom");
      await expect(listOf(trigger).getByRole("option")).toHaveText(["Tomorrow"]);
      await page.keyboard.press("Enter");
      await expect
        .poll(() => held.length, { message: `${where}: the bar sent no snooze` })
        .toBeGreaterThan(0);
      await expect(trigger, `${where}: the trigger is not held`).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await expect(trigger, `${where}: the held trigger lost the focus`).toBeFocused();
      if (press === "a second Enter") {
        await page.keyboard.press("Enter");
        await nextFrames(page);
        await expect(trigger, `${where}: the held trigger opened its list`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
      }
      holding = false;
      for (const route of held.splice(0)) await route.continue();
      await expect(bar).toHaveCount(0);
      await expect(inboxRow(page, first)).toHaveCount(0);
      await expect(inboxRow(page, second)).toHaveCount(0);
      await nextFrames(page);
      await nextFrames(page);
      // One read is the answer: the snooze has landed, the bar has gone and its hand-off has run.
      const landed = await landingOf(slots);
      landings[press] = landed;
      if (landed.body && press === "no second Enter") {
        wrong.push(`${where}: once the snooze lands and the bar goes the focus is on the body`);
      }
    }
    const alone = landings["no second Enter"];
    const again = landings["a second Enter"];
    if (alone !== undefined && again !== undefined && again.place !== alone.place) {
      wrong.push(
        `Snooze selected asks at ${size.width}x${size.height}: with a second Enter on the held trigger, once the snooze lands and the bar goes the focus is on ${again.body ? "the body" : `${again.name} (${again.place})`}; the same pick with no second Enter puts it on ${alone.name} (${alone.place})`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): twenty-two seeded questions, ten narrowings, and the Filter panel walked chip by chip.
test("each chip the Tab key reaches in the Inbox's Filter panel stands wholly inside the panel's visible box while the panel scrolls, at 390 @firefox", async ({
  page,
}) => {
  await seedLongInbox();
  await page.setViewportSize({ height: 664, width: 390 });
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(rowControls(main), CONTROL.panelTrigger);
  await page.goto(
    "/?section=needs-you&q=Item&assignee=everyone&priority=P0,P1,P2&urgency=blocking,high,med&type=question,approval&project=CORE"
  );
  await showPhoneOptions(page);
  expect(
    await chipsLeaveLine(row, "390x664"),
    "390x664: the Inbox's bar is 640 px wide or wider"
  ).toBe(true);
  await expect(
    trigger,
    "390x664: the trigger does not count the ten narrowings"
  ).toHaveAccessibleName("Filter · 10");
  await trigger.focus();
  await page.keyboard.press("Enter");
  const panel = page.getByRole("dialog", { name: "Filter" });
  await expect(
    panel.getByRole("button", { name: REMOVE_CHIP }),
    "390x664: the Filter panel does not list every narrowing"
  ).toHaveCount(10);
  // The count of listed chips was waited for above, so the names read here are the whole list.
  const listed = await chipNames(panel);
  const standing: {
    name: string;
    above: number;
    below: number;
    left: number;
    right: number;
    chip: string;
    box: string;
    scrolled: number;
  }[] = [];
  for (const [index, name] of listed.entries()) {
    const chip = panel.getByRole("button", { exact: true, name });
    if (index > 0) await page.keyboard.press("Tab");
    await expect(
      chip,
      `390x664: the Tab key did not bring the focus to "${name}" in the Filter panel`
    ).toBeFocused();
    const reading = await chip.evaluate((node) => {
      const holder = node.closest('[role="dialog"]') ?? document.documentElement;
      const frame = holder.getBoundingClientRect();
      const top = Math.max(0, frame.top + holder.clientTop);
      const left = Math.max(0, frame.left + holder.clientLeft);
      const bottom = Math.min(innerHeight, frame.top + holder.clientTop + holder.clientHeight);
      const right = Math.min(innerWidth, frame.left + holder.clientLeft + holder.clientWidth);
      const own = node.getBoundingClientRect();
      return {
        above: Math.max(0, top - own.top),
        below: Math.max(0, own.bottom - bottom),
        left: Math.max(0, left - own.left),
        right: Math.max(0, own.right - right),
        chip: `${Math.round(own.top)}-${Math.round(own.bottom)} px down, ${Math.round(own.left)}-${Math.round(own.right)} px across`,
        box: `${Math.round(top)}-${Math.round(bottom)} px down, ${Math.round(left)}-${Math.round(right)} px across`,
        scrolled: Math.round(holder.scrollTop),
      };
    });
    standing.push({ name, ...reading });
  }
  await test.info().attach("the Filter panel's chips walked by the Tab key at 390x664", {
    body: standing
      .map(
        ({ name, chip, box, scrolled }) => `${name}: ${chip}, box ${box}, scrolled ${scrolled} px`
      )
      .join("\n"),
    contentType: "text/plain",
  });
  expect(
    Math.max(...standing.map(({ scrolled }) => scrolled)),
    `390x664: the Filter panel never scrolled while the Tab key walked ${listed.join(", ")}`
  ).toBeGreaterThan(0);
  const cut = standing.flatMap(({ name, above, below, left, right, chip, box, scrolled }) => {
    const sides = [
      [above, "above"],
      [below, "below"],
      [left, "left of"],
      [right, "right of"],
    ] as const;
    const out = sides
      .filter(([pixels]) => pixels > 1)
      .map(([pixels, side]) => `${Math.round(pixels)}px ${side}`);
    return out.length === 0
      ? []
      : [
          `390x664: "${name}" holds the focus with ${out.join(" and ")} the panel's visible box (the chip at ${chip}, the box at ${box}, the panel scrolled ${scrolled} px)`,
        ];
  });
  expect(cut, cut.join("; ")).toEqual([]);
});

// SLOW(>=2s): twenty-three seeded rows, and two presses at 390 px waiting out the list's redraw.
test("taking off the Inbox's only narrowing by its chip in the Filter panel at 390 leaves the focus on a control in sight, with the window scrolled a little or not at all, and no Clear filters is drawn there @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 664, width: 390 });
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 20; index++) {
    const issue = await createIssue({ project: "CORE", title: `Narrowed ask ${index}` });
    await createAsk(
      issue.key,
      { question: `Narrowed ${index}: what is the rule?` },
      SURFACE_SESSION
    );
  }
  for (let index = 0; index < 3; index++) {
    const issue = await createIssue({ project: "CORE", title: `Unnarrowed thread ${index}` });
    await seedCommentThread(issue.key, `Unnarrowed ${index}: when does it run?`, "At 03:00.");
  }
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(rowControls(main), CONTROL.panelTrigger);
  const panel = page.getByRole("dialog", { name: "Filter" });
  const chip = panel.getByRole("button", { name: REMOVE_CHIP });
  const clear = row.getByRole("button", { exact: true, name: "Clear filters" });
  const rows = page.locator("[data-inbox-row]");
  const threads = page.locator('[data-inbox-row^="reply:"]');
  const focusNow = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { control: null, inSight: false, name: "the body", top: null };
      }
      const own = focused.getBoundingClientRect();
      let top = 0;
      let bottom = window.innerHeight;
      let left = 0;
      let right = window.innerWidth;
      for (let box = focused.parentElement; box !== null; box = box.parentElement) {
        const style = getComputedStyle(box);
        const clip = box.getBoundingClientRect();
        if (style.overflowY !== "visible") {
          top = Math.max(top, clip.top);
          bottom = Math.min(bottom, clip.bottom);
        }
        if (style.overflowX !== "visible") {
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
        }
      }
      return {
        control: focused.getAttribute("data-control"),
        inSight:
          own.height > 0 &&
          own.top >= top - 1 &&
          own.bottom <= bottom + 1 &&
          own.left >= left - 1 &&
          own.right <= right + 1,
        name: focused.getAttribute("aria-label") || focused.textContent?.trim() || focused.tagName,
        top: Math.round(own.top),
      };
    });
  const wrong: string[] = [];
  for (const offset of [30, 0]) {
    const where = `Inbox at 390x664, the window at ${offset} px, Enter on the only chip`;
    await page.goto("/?group=none&type=question");
    await showPhoneOptions(page);
    await expect(
      trigger,
      `${where}: the trigger does not count one narrowing`
    ).toHaveAccessibleName("Filter · 1");
    await expect(rows.nth(12), `${where}: the list is no longer than the window`).toBeAttached();
    await expect(threads, `${where}: the narrowing lists a thread`).toHaveCount(0);
    expect(await chipsLeaveLine(row, where), `${where}: the bar is 640 px wide or wider`).toBe(
      true
    );
    await expect(clear, `${where}: Clear filters stands in the narrow bar`).toHaveCount(0);
    await page.evaluate((top) => window.scrollTo(0, top), offset);
    await trigger.evaluate((node) => (node as HTMLElement).focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await expect(chip, `${where}: the Filter panel does not list the one narrowing`).toHaveCount(1);
    await expect(chip, `${where}: the Filter panel opened with the focus elsewhere`).toBeFocused();
    const before = await settledScrollTop(page);
    await page.keyboard.press("Enter");
    await expect(chip, `${where}: the narrowing stayed on`).toHaveCount(0);
    await expect(threads, `${where}: the list did not draw the threads again`).toHaveCount(3);
    await nextFrames(page);
    const after = await settledScrollTop(page);
    // One read is the answer: the hand-off and the anchor ran in the commit waited for above,
    // and the window has settled since, so nothing moves the focus or the page after this.
    const focus = await focusNow();
    if (!focus.inSight) {
      wrong.push(
        `${where}: the focus is on "${focus.name}" (data-control ${focus.control}), its top at ${focus.top} px in the 664 px window, out of sight; window.scrollY ${before} -> ${after}`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): twenty labelled issues seeded, and at each of two widths the issue header's Status
test("the shared list keeps the option it marks active wholly inside its box when a typed word narrows it and when the word is cleared, in the issue header's Status and the project List's Labels filter, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Statuses in sight" });
  for (let label = 1; label <= 20; label += 1) {
    const labelled = await createIssue({ project: "CORE", title: `Labelled ${label}` });
    await patchIssue(labelled.key, { labels: [`lab-${String(label).padStart(2, "0")}`] });
  }
  const activeOptionSight = () =>
    page.evaluate(() => {
      const id = document.activeElement?.getAttribute("aria-activedescendant") ?? "";
      const option = id === "" ? null : document.getElementById(id);
      const none = {
        bottom: 0,
        height: 0,
        inside: false,
        name: "no option",
        scrollTop: 0,
        shownBottom: 0,
        shownTop: 0,
        top: 0,
      };
      if (option === null) return none;
      const spoken = option.getAttribute("aria-label") ?? option.textContent ?? "";
      const name = `"${spoken.replace("✓", "").replace(/\s+/g, " ").trim()}"`;
      let found = option.parentElement;
      while (found !== null && !/(auto|scroll)/.test(getComputedStyle(found).overflowY)) {
        found = found.parentElement;
      }
      if (found === null) return { ...none, name };
      const box = found;
      const boxTop = box.getBoundingClientRect().top + box.clientTop;
      let shownTop = Math.max(boxTop, 0);
      let shownBottom = Math.min(boxTop + box.clientHeight, window.innerHeight);
      for (const child of box.children) {
        if (getComputedStyle(child).position !== "sticky") continue;
        const stuck = child.getBoundingClientRect();
        if (stuck.top <= boxTop + 1) shownTop = Math.max(shownTop, stuck.bottom);
        else if (stuck.bottom >= boxTop + box.clientHeight - 1) {
          shownBottom = Math.min(shownBottom, stuck.top);
        }
      }
      const own = option.getBoundingClientRect();
      const content = (y: number) => Math.round(y - boxTop + box.scrollTop);
      return {
        bottom: content(own.bottom),
        height: box.clientHeight,
        inside: own.top >= shownTop - 1 && own.bottom <= shownBottom + 1,
        name,
        scrollTop: Math.round(box.scrollTop),
        shownBottom: content(shownBottom),
        shownTop: content(shownTop),
        top: content(own.top),
      };
    });
  const lists = [
    {
      name: "the issue header's Status",
      listbox: "Status options",
      options: 8,
      downs: 5,
      word: "e",
      narrowed: 6,
      reach: async () => {
        await page.goto(`/issues/${issue.key}/artifacts`);
        return listTrigger(page.getByTestId("issue-header"), "Status");
      },
    },
    {
      name: "the project List's Labels filter",
      listbox: "Labels options",
      options: 20,
      downs: 19,
      word: "1",
      narrowed: 11,
      reach: async () => {
        await openIssuesTab(page, "CORE", "List");
        await expect(page.locator("[data-issue-row]").first()).toBeVisible();
        return filterPicker(page, "Labels");
      },
    },
  ];
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const list of lists) {
      const where = `${list.name} at ${size.width}x${size.height}`;
      const trigger = await list.reach();
      await expect(trigger).toBeVisible();
      await trigger.focus();
      await page.keyboard.press("Enter");
      const listbox = page.getByRole("listbox", { name: list.listbox });
      await expect(listbox.getByRole("option")).toHaveCount(list.options);
      for (let step = 0; step < list.downs; step += 1) {
        await page.keyboard.press("ArrowDown");
        await nextFrames(page);
      }
      await expect
        .poll(() => listbox.evaluate((node) => node.parentElement?.scrollTop ?? 0), {
          message: `${where}: ${list.downs} ArrowDown scrolled the list's box nothing`,
        })
        .toBeGreaterThan(0);
      for (const { change, key, count } of [
        { change: `typing "${list.word}"`, key: list.word, count: list.narrowed },
        { change: "clearing the word", key: "Backspace", count: list.options },
      ]) {
        await page.keyboard.press(key);
        await expect(listbox.getByRole("option")).toHaveCount(count);
        await nextFrames(page);
        // One read is the answer: the list has drawn its rows, and nothing else scrolls the box.
        const sight = await activeOptionSight();
        if (!sight.inside) {
          wrong.push(
            `${where}: after ${list.downs} ArrowDown and ${change} the list marks ${sight.name} active at ${sight.top}-${sight.bottom} px of its content, and its box shows ${sight.shownTop}-${sight.shownBottom} px of it (scrollTop ${sight.scrollTop}, height ${sight.height}): the active option is out of sight`
          );
        }
      }
      await page.keyboard.press("Escape");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): forty issues and thirty asks seeded, and three Clear selection presses read once the window settles.
test("at 390 the selection bar's return to the row marked last, with its checkbox cut by the window's bottom edge, scrolls the window no further than the cut, on the project List and the Inbox, as it does with the checkbox cut by the window's top edge @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 664, width: 390 });
  await createProject({ key: "WIN", name: "Window" });
  for (let index = 0; index < 40; index++) {
    await createIssue({ project: "WIN", title: `Window row ${index}` });
  }
  await createProject({ key: "ASKS", name: "Asks" });
  for (let index = 0; index < 30; index++) {
    const owner = await createIssue({ force: true, project: "ASKS", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const standing = (selector: string) =>
    page.evaluate((selector) => {
      const own = document.querySelector(selector)?.getBoundingClientRect();
      return {
        bottom: own?.bottom ?? Number.NaN,
        scrollY: window.scrollY,
        top: own?.top ?? Number.NaN,
      };
    }, selector);
  const focusedIs = (selector: string) =>
    page.evaluate(
      (selector) => document.activeElement === document.querySelector(selector),
      selector
    );
  const landings: { ok: boolean; text: string }[] = [];
  const clearAndRead = async (
    where: string,
    bar: Locator,
    selector: string,
    edge: "bottom" | "top"
  ) => {
    const before = await standing(selector);
    const cut = edge === "bottom" ? before.bottom - 664 : -before.top;
    await bar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    await page.keyboard.press("Enter");
    await expect(bar).toHaveCount(0);
    await expect
      .poll(() => focusedIs(selector), { message: `${where}: the focus is not on the checkbox` })
      .toBe(true);
    await settledScrollTop(page);
    await nextFrames(page);
    const after = await standing(selector);
    const moved = Math.abs(after.top - before.top);
    const scrolled = Math.round(after.scrollY - before.scrollY);
    landings.push({
      ok: after.top >= -1 && after.bottom <= 665 && moved <= cut + 1,
      text:
        `${where}: the checkbox was cut by ${Math.round(cut * 10) / 10} px, and the window ` +
        `scrolled ${scrolled} px, leaving it at top ${Math.round(after.top * 10) / 10} to bottom ` +
        `${Math.round(after.bottom * 10) / 10}`,
    });
  };

  const issueBar = page.getByRole("toolbar", { name: "Selected issues" });
  const box = page.getByTestId("issues-table-scroll");
  const issueRows = page.locator("[data-issue-row]");
  await openIssuesTab(page, "WIN", "List");
  await expect.poll(() => issueRows.count()).toBeGreaterThanOrEqual(12);
  await box.evaluate((node) => {
    window.scrollBy(0, node.getBoundingClientRect().top - 60);
    node.scrollTop = (node.scrollHeight - node.clientHeight) / 2;
  });
  await settledScrollTop(page);
  await settledScrollTop(box);
  const order = await issueRows.evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-issue-row") ?? "")
  );
  const issue = order[Math.floor(order.length / 2)] ?? "";
  const issueMark = page.getByRole("checkbox", { exact: true, name: `Select ${issue}` });
  await issueMark.focus();
  await page.keyboard.press("Space");
  await expect(issueMark).toBeChecked();
  await issueMark.evaluate((mark) => {
    const scroller = mark.closest<HTMLElement>('[data-testid="issues-table-scroll"]');
    window.scrollBy(0, (scroller?.getBoundingClientRect().top ?? 0) - (window.innerHeight - 260));
    const own = mark.getBoundingClientRect();
    scroller?.scrollBy(0, own.top - (window.innerHeight - own.height / 2));
  });
  await settledScrollTop(page);
  await settledScrollTop(box);
  await clearAndRead(
    "project List with the checkbox cut by the window's bottom edge",
    issueBar,
    `[data-issue-row="${issue}"] input[type="checkbox"]`,
    "bottom"
  );

  const rowBar = page.getByRole("toolbar", { name: "Selected rows" });
  for (const edge of ["bottom", "top"] as const) {
    await page.goto("/?group=none");
    await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
    const ids = await page
      .locator("[data-inbox-row]")
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
    const upper = ids[12] ?? "";
    const lower = ids[13] ?? "";
    for (const id of [lower, upper]) await inboxRow(page, id).getByRole("checkbox").first().check();
    await expect(rowBar).toBeVisible();
    await inboxRow(page, upper)
      .getByRole("checkbox")
      .first()
      .evaluate((mark, edge) => {
        const own = mark.getBoundingClientRect();
        window.scrollBy(
          0,
          edge === "bottom"
            ? own.bottom - (window.innerHeight + own.height * 0.3)
            : own.top + own.height * 0.3
        );
      }, edge);
    await settledScrollTop(page);
    await clearAndRead(
      `Inbox with the checkbox cut by the window's ${edge} edge`,
      rowBar,
      `[data-inbox-row="${upper}"] input[type="checkbox"]`,
      edge
    );
  }
  expect(
    landings.map((landing) => landing.ok),
    landings.map((landing) => landing.text).join("; ")
  ).toEqual(landings.map(() => true));
});

function rowRect(page: Page, id: string): Promise<{ bottom: number; top: number }> {
  return page.evaluate((id) => {
    const own = document.querySelector(`[data-inbox-row="${id}"]`)?.getBoundingClientRect();
    return { bottom: own?.bottom ?? Number.NaN, top: own?.top ?? Number.NaN };
  }, id);
}

// SLOW(>=2s): eighty threads seeded, and two Dismiss presses read once the scroll settles.
test("the Inbox bar's Dismiss with the row marked last cut by 30% at the bottom of the reader's sight shows the row now at the place whole by the least scroll, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 80; index++) {
    const issue = await createIssue({ project: "CORE", title: `Thread issue ${index}` });
    await seedCommentThread(
      issue.key,
      `Thread ${index}: when does it run?`,
      `At 0${index % 10}:00.`
    );
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const readerSight = () =>
    page.evaluate(() => {
      const box = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
      const scrolls =
        box !== null &&
        box.scrollHeight > box.clientHeight + 1 &&
        getComputedStyle(box).overflowY !== "visible";
      const frame = scrolls && box !== null ? box.getBoundingClientRect() : null;
      return {
        bottom: Math.min(window.innerHeight, frame?.bottom ?? window.innerHeight),
        scroll: scrolls && box !== null ? box.scrollTop : window.scrollY,
        top: Math.max(0, frame?.top ?? 0),
      };
    });
  const checkboxRect = (id: string) =>
    page.evaluate((id) => {
      const own = document
        .querySelector(`[data-inbox-row="${id}"] input[type="checkbox"]`)
        ?.getBoundingClientRect();
      return {
        bottom: own?.bottom ?? Number.NaN,
        height: own?.height ?? Number.NaN,
        top: own?.top ?? Number.NaN,
      };
    }, id);
  const landings: { ok: boolean; text: string }[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    const where = `Inbox at ${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto("/?group=none");
    await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
    const ids = await page
      .locator("[data-inbox-row]")
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
    const upper = ids[12] ?? "";
    const lower = ids[13] ?? "";
    const after = ids[14] ?? "";
    for (const id of [lower, upper]) await inboxRow(page, id).getByRole("checkbox").first().check();
    await expect(bar).toBeVisible();
    const view = await readerSight();
    const own = await checkboxRect(upper);
    const by = own.bottom - (view.bottom + own.height * 0.3);
    await page.evaluate((by) => {
      const box = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
      if (
        box !== null &&
        box.scrollHeight > box.clientHeight + 1 &&
        getComputedStyle(box).overflowY !== "visible"
      )
        box.scrollBy(0, by);
      else window.scrollBy(0, by);
    }, by);
    await settledScrollTop(page);
    await settledScrollTop(page.getByTestId("inbox-list"));
    await nextFrames(page);
    const before = await readerSight();
    const placed = await rowRect(page, upper);
    const cut = placed.bottom - before.bottom;
    await bar.getByRole("button", { name: /selected threads$/u }).focus();
    await page.keyboard.press("Enter");
    await expect(page.locator(`[data-inbox-row="${upper}"]`)).toHaveCount(0, { timeout: 15_000 });
    await expect(page.locator(`[data-inbox-row="${lower}"]`)).toHaveCount(0, { timeout: 15_000 });
    await expect
      .poll(
        () =>
          page.evaluate(
            (id) => document.activeElement === document.querySelector(`[data-inbox-row="${id}"]`),
            after
          ),
        { message: `${where}: the focus is not on the row now at the place` }
      )
      .toBe(true);
    await settledScrollTop(page);
    await settledScrollTop(page.getByTestId("inbox-list"));
    await nextFrames(page);
    // One read is the answer: both rows have gone, the focus has landed and the scroll has held
    // still, so nothing moves the focus or the rows after this.
    const now = await readerSight();
    // Read in the same settled moment as the sight above, so it is where the press left it.
    const landed = await rowRect(page, after);
    const scrolled = Math.round(now.scroll - before.scroll);
    landings.push({
      ok:
        landed.top >= now.top - 1 &&
        landed.bottom <= now.bottom + 1 &&
        Math.abs(scrolled) <= cut + 1,
      text:
        `${where}: the row marked last was cut by ${Math.round(cut * 10) / 10} px, ` +
        `the rows scrolled ${scrolled} px, and the row now at the place stands at top ` +
        `${Math.round(landed.top)} to bottom ${Math.round(landed.bottom)} in a sight from ` +
        `${Math.round(now.top)} to ${Math.round(now.bottom)}`,
    });
  }
  expect(
    landings.map((landing) => landing.ok),
    landings.map((landing) => landing.text).join("; ")
  ).toEqual(landings.map(() => true));
});

// SLOW(>=2s): thirty asks seeded, and one Snooze read once the list's box settles.
test("the Inbox bar's Snooze with the row marked last cut by 70% at the list's bottom edge shows the row now at the place whole by the least scroll @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "ASKS", name: "Asks" });
  for (let index = 0; index < 30; index++) {
    const owner = await createIssue({ force: true, project: "ASKS", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const list = page.getByTestId("inbox-list");
  const readerSight = () =>
    list.evaluate((box) => {
      const frame = box.getBoundingClientRect();
      return {
        bottom: Math.min(window.innerHeight, frame.bottom),
        scroll: box.scrollTop,
        top: Math.max(0, frame.top),
      };
    });
  const checkboxRect = (id: string) =>
    page.evaluate((id) => {
      const own = document
        .querySelector(`[data-inbox-row="${id}"] input[type="checkbox"]`)
        ?.getBoundingClientRect();
      return {
        bottom: own?.bottom ?? Number.NaN,
        height: own?.height ?? Number.NaN,
        top: own?.top ?? Number.NaN,
      };
    }, id);
  await page.goto("/?group=none");
  await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
  const ids = await page
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  const upper = ids[12] ?? "";
  const lower = ids[13] ?? "";
  const after = ids[14] ?? "";
  for (const id of [lower, upper]) await inboxRow(page, id).getByRole("checkbox").first().check();
  await expect(bar).toBeVisible();
  const view = await readerSight();
  const own = await checkboxRect(upper);
  await list.evaluate(
    (box, by) => box.scrollBy(0, by),
    own.bottom - (view.bottom + own.height * 0.7)
  );
  await settledScrollTop(list);
  await nextFrames(page);
  const before = await readerSight();
  const placed = await rowRect(page, upper);
  const cut = placed.bottom - before.bottom;
  const trigger = listTrigger(bar, "Snooze selected asks");
  await trigger.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.type("tom");
  await expect(listOf(trigger).getByRole("option")).toHaveText([/^Tomorrow/]);
  await page.keyboard.press("Enter");
  await expect(page.locator(`[data-inbox-row="${upper}"]`)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.locator(`[data-inbox-row="${lower}"]`)).toHaveCount(0, { timeout: 15_000 });
  await settledScrollTop(list);
  await settledScrollTop(page);
  await nextFrames(page);
  // One read is the answer: both rows have gone and the box has held still, so nothing moves the
  // focus or the rows after this.
  const now = await readerSight();
  // Read in the same settled moment as the sight above, so it is where the press left it.
  const landed = await rowRect(page, after);
  // The focus read once, in that same settled moment: nothing moves it after the box holds still.
  const focused = await page.evaluate(
    (id) => ({
      name:
        document.activeElement?.getAttribute("aria-label") ??
        document.activeElement?.tagName ??
        "nothing",
      onRow: document.activeElement === document.querySelector(`[data-inbox-row="${id}"]`),
    }),
    after
  );
  const scrolled = Math.round(now.scroll - before.scroll);
  const text =
    `the row marked last was cut by ${Math.round(cut * 10) / 10} px; the focus is on ` +
    `${focused.name}, the box scrolled ${scrolled} px, and the row now at the place stands at ` +
    `top ${Math.round(landed.top)} to bottom ${Math.round(landed.bottom)} in a sight from ` +
    `${Math.round(now.top)} to ${Math.round(now.bottom)}`;
  expect(
    focused.onRow &&
      landed.top >= now.top - 1 &&
      landed.bottom <= now.bottom + 1 &&
      Math.abs(scrolled) <= cut + 1,
    text
  ).toBe(true);
});

// SLOW(>=2s): thirty asks seeded, and the reads of the Inbox held until the landing is read.
test("the Inbox bar's Snooze with the Inbox's own read held lands while the read is out, on the row now at the snoozed rows' place, and the held read's answer moves nothing once the page has it @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "ASKS", name: "Asks" });
  for (let index = 0; index < 30; index++) {
    const owner = await createIssue({ force: true, project: "ASKS", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  await page.goto("/?group=none");
  await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
  const ids = await page
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  const upper = ids[4] ?? "";
  const lower = ids[5] ?? "";
  const after = ids[6] ?? "";
  for (const id of [lower, upper]) await inboxRow(page, id).getByRole("checkbox").first().check();
  await expect(bar).toBeVisible();
  let heldNow = 0;
  const unanswered = new Set<Request>();
  const held = Promise.withResolvers<void>();
  page.on("requestfinished", (request) => unanswered.delete(request));
  page.on("requestfailed", (request) => unanswered.delete(request));
  await page.route(/\/api\/v1\/inbox(?:\?|$)/u, async (route) => {
    unanswered.add(route.request());
    heldNow += 1;
    await held.promise;
    heldNow -= 1;
    return route.fallback();
  });
  const trigger = listTrigger(bar, "Snooze selected asks");
  await trigger.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.type("tom");
  await expect(listOf(trigger).getByRole("option")).toHaveText([/^Tomorrow/]);
  await page.keyboard.press("Enter");
  const landing = inboxRow(page, after);
  await expect(landing).toBeFocused({ timeout: 1_500 });
  expect(heldNow, "no read of the Inbox was out when the landing was made").toBeGreaterThan(0);
  await expect(page.locator(`[data-inbox-row="${upper}"]`)).toHaveCount(0);
  await expect(page.locator(`[data-inbox-row="${lower}"]`)).toHaveCount(0);
  held.resolve();
  await expect.poll(() => heldNow, { timeout: 15_000 }).toBe(0);
  await page.unroute(/\/api\/v1\/inbox(?:\?|$)/u);
  await expect.poll(() => unanswered.size, { timeout: 15_000 }).toBe(0);
  await nextFrames(page);
  await expect(landing).toBeFocused();
  await expect(page.locator(`[data-inbox-row="${upper}"]`)).toHaveCount(0);
  await expect(page.locator(`[data-inbox-row="${lower}"]`)).toHaveCount(0);
});

// SLOW(>=2s): eighty threads seeded, and one Dismiss read once the box settles.
test("the Inbox bar's Dismiss with the row marked last cut by 70% at the list's bottom edge shows the row now at the place whole by the least scroll @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 80; index++) {
    const issue = await createIssue({ project: "CORE", title: `Thread issue ${index}` });
    await seedCommentThread(
      issue.key,
      `Thread ${index}: when does it run?`,
      `At 0${index % 10}:00.`
    );
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const list = page.getByTestId("inbox-list");
  const readerSight = () =>
    list.evaluate((box) => {
      const frame = box.getBoundingClientRect();
      return {
        bottom: Math.min(window.innerHeight, frame.bottom),
        scroll: box.scrollTop,
        top: Math.max(0, frame.top),
      };
    });
  const checkboxRect = (id: string) =>
    page.evaluate((id) => {
      const own = document
        .querySelector(`[data-inbox-row="${id}"] input[type="checkbox"]`)
        ?.getBoundingClientRect();
      return {
        bottom: own?.bottom ?? Number.NaN,
        height: own?.height ?? Number.NaN,
        top: own?.top ?? Number.NaN,
      };
    }, id);
  await page.goto("/?group=none");
  await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
  const ids = await page
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  const upper = ids[12] ?? "";
  const lower = ids[13] ?? "";
  const after = ids[14] ?? "";
  for (const id of [lower, upper]) await inboxRow(page, id).getByRole("checkbox").first().check();
  await expect(bar).toBeVisible();
  const view = await readerSight();
  const own = await checkboxRect(upper);
  await list.evaluate(
    (box, by) => box.scrollBy(0, by),
    own.bottom - (view.bottom + own.height * 0.7)
  );
  await settledScrollTop(list);
  await nextFrames(page);
  const before = await readerSight();
  const placed = await rowRect(page, upper);
  const cut = placed.bottom - before.bottom;
  await bar.getByRole("button", { name: /selected threads$/u }).focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(`[data-inbox-row="${upper}"]`)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.locator(`[data-inbox-row="${lower}"]`)).toHaveCount(0, { timeout: 15_000 });
  await settledScrollTop(list);
  await settledScrollTop(page);
  await nextFrames(page);
  // One read is the answer: both rows have gone and the box has held still, so nothing moves the
  // focus or the rows after this.
  const now = await readerSight();
  // Read in the same settled moment as the sight above, so it is where the press left it.
  const landed = await rowRect(page, after);
  // The focus read once, in that same settled moment: nothing moves it after the box holds still.
  const focused = await page.evaluate(
    (id) => ({
      name:
        document.activeElement?.getAttribute("aria-label") ??
        document.activeElement?.tagName ??
        "nothing",
      onRow: document.activeElement === document.querySelector(`[data-inbox-row="${id}"]`),
    }),
    after
  );
  const scrolled = Math.round(now.scroll - before.scroll);
  const text =
    `the row marked last was cut by ${Math.round(cut * 10) / 10} px; the focus is on ` +
    `${focused.name}, the box scrolled ${scrolled} px, and the row now at the place stands at ` +
    `top ${Math.round(landed.top)} to bottom ${Math.round(landed.bottom)} in a sight from ` +
    `${Math.round(now.top)} to ${Math.round(now.bottom)}`;
  expect(
    focused.onRow &&
      landed.top >= now.top - 1 &&
      landed.bottom <= now.bottom + 1 &&
      Math.abs(scrolled) <= cut + 1,
    text
  ).toBe(true);
});

// SLOW(>=2s): seeded asks and a thread, then the phone's two bar replacements.
test("at 390 the Inbox selection bar replaces the reading strip and preserves item control focus @phone @phone-only", async ({
  page,
}) => {
  const scene = await seedPhoneBar(4);
  await page.goto("/?group=none");
  await selectRow(page, scene.id);
  const strip = readingView(page).locator("[data-inbox-reading-bar]");
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const item = (surface: Locator, name: string) =>
    surface.getByRole("button", { exact: true, name });
  for (const name of ["Next item", "Previous item", "More", "Back to the Inbox list"]) {
    const control = item(strip, name);
    const state = await settledState(`${name} in the reading strip`, [
      ["enabled", control.and(page.locator(":enabled"))],
      ["disabled", control.and(page.locator(":disabled"))],
    ]);
    if (state === "disabled") continue;
    await control.focus();
    await page.keyboard.press("x");
    await expect(item(bar, name), `${name} in the selection bar`).toBeFocused();
    await page.keyboard.press("x");
    await expect(control, `${name} back in the reading strip`).toBeFocused();
  }

  await strip.getByRole("link", { name: new RegExp(scene.issue) }).focus();
  await page.keyboard.press("x");
  await expect(paneScroller(page), "the selection bar has no matching title link").toBeFocused();
});

// SLOW(>=2s): seeded asks and a thread, then a mark that does not itself take focus.
test("at 390 marking while Inbox options holds focus moves it into the list selection bar @phone @phone-only", async ({
  page,
}) => {
  const scene = await seedPhoneBar(2);
  await page.goto("/?group=none");
  const options = page.getByRole("button", { name: "Inbox options" });
  await options.focus();
  await page.keyboard.press("x");
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  await expect(bar).toHaveCount(0);
  await expect(options).toBeFocused();
  await inboxRow(page, scene.id)
    .getByRole("checkbox")
    .evaluate((mark: HTMLInputElement) => mark.click());
  await expect(bar.getByRole("button", { name: "Snooze selected asks" })).toBeFocused();
});

// SLOW(>=2s): a long question opened, scrolled, marked and cleared.
test("at 390 an upward scroll after Clear selection keeps the reading strip shown @phone @phone-only", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const owner = await createIssue({ project: "CORE", title: "Long report" });
  const ask = await createAsk(
    owner.key,
    {
      question: Array.from({ length: 25 }, (_, i) => `Paragraph ${i + 1}: which way?`).join("\n\n"),
    },
    SURFACE_SESSION
  );
  await page.goto("/?group=none");
  await selectRow(page, ask.id);
  const strip = readingView(page).locator("[data-inbox-reading-bar]");
  const scroller = paneScroller(page);
  await scroller.evaluate((node) => node.scrollTo(0, 400));
  await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
  await page.keyboard.press("x");
  await page.getByRole("button", { name: "Clear selection" }).click();
  await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
  const before = await scroller.evaluate((node) => node.scrollTop);
  expect(before, "the pane is still scrolled below its strip").toBeGreaterThan(54);
  await scroller.evaluate((node) => node.scrollBy(0, -10));
  await nextFrames(page);
  expect(await scroller.evaluate((node) => node.scrollTop)).toBe(before - 10);
  await expect(strip, "the upward scroll must not slide the strip away").not.toHaveAttribute(
    "data-inbox-strip-hidden",
    ""
  );
});

// SLOW(>=2s): six asks seeded, and a reading view opened before the press.
test("at 390 the Inbox selection bar replaces the reading strip, and clearing it focuses the open item's scroller @phone @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 664, width: 390 });
  await createProject({ key: "ASKS", name: "Asks" });
  for (let index = 0; index < 6; index++) {
    const owner = await createIssue({ force: true, project: "ASKS", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  await page.goto("/?group=none");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
  const ids = await page
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  const marked = ids[4] ?? "";
  const open = ids[5] ?? "";
  await inboxRow(page, marked).getByRole("checkbox").first().check();
  await expect(bar).toContainText("1 selected");
  await selectRow(page, open);
  const view = readingView(page);
  await expect(view).toHaveAttribute("data-inbox-reading-row", open);
  await expect(inboxList(page)).toBeHidden();
  const strip = view.locator("[data-inbox-reading-bar]");
  await expect(strip).toBeHidden();
  await expect.poll(async () => (await bar.boundingBox())?.height).toBe(44);
  await expect(bar.getByRole("button", { name: "Back to the Inbox list" })).toBeVisible();
  const openMark = inboxRow(page, open).locator('input[type="checkbox"]').first();
  const scroller = paneScroller(page);
  await expect(openMark).not.toBeChecked();
  await expect(bar).toContainText("1 selected");

  const clear = bar.getByRole("button", { name: "Clear selection" });
  for (let press = 0; press < 12; press++) {
    // Each Shift+Tab moves the focus at once, and nothing else moves it while this loop runs, so
    // one read of where the focus stands is the answer.
    if (await clear.evaluate((node) => node === document.activeElement)) break;
    await page.keyboard.press("Shift+Tab");
  }
  await expect(clear).toBeFocused();
  await expect(scroller).not.toBeFocused();
  await page.keyboard.press("Enter");
  await expect(bar).toHaveCount(0);
  await expect(strip).toBeVisible();
  await expect(scroller).toBeFocused();
  await nextFrames(page);
  // Read once the landing has settled: the focus and where the scroller stands in the window.
  const sight = await scroller.evaluate((box) => {
    const rect = box.getBoundingClientRect();
    const drawn = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
    return {
      bottom: rect.bottom,
      focused: document.activeElement === box,
      height: window.innerHeight,
      left: rect.left,
      onTop: drawn !== null && box.contains(drawn),
      right: rect.right,
      top: rect.top,
      width: window.innerWidth,
    };
  });
  expect(
    sight.focused &&
      sight.onTop &&
      sight.top >= 0 &&
      sight.left >= 0 &&
      sight.bottom <= sight.height &&
      sight.right <= sight.width,
    `the view's scroller ${sight.focused ? "holds" : "does not hold"} the focus and stands at ` +
      `${Math.round(sight.left)}-${Math.round(sight.right)} x ${Math.round(sight.top)}-` +
      `${Math.round(sight.bottom)} in ${sight.width}x${sight.height}, ` +
      `${sight.onTop ? "drawn over by nothing" : "under another element"}`
  ).toBe(true);
  expect(
    await scroller.evaluate((box) => box.matches(":focus-visible")),
    "the view's scroller, landed on by the hand-off Enter drove, does not match :focus-visible"
  ).toBe(true);
  await scroller.evaluate((box) => box.blur());
  await expect(scroller).not.toBeFocused();
  await scroller.click({ position: { x: 4, y: 60 } });
  await expect(scroller).toBeFocused();
  expect(
    await scroller.evaluate((box) => box.matches(":focus-visible")),
    "the view's scroller, focused by a pointer's press, matches :focus-visible"
  ).toBe(false);
});

// SLOW(>=2s): twenty-four asks and a thread seeded, and a snooze written from the bar at each of
test("the Inbox selection bar keeps the last checkbox reachable and Snooze lands clear of the bar at 390 and 1440 @phone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "ASKS", name: "Asks" });
  const threadOwner = await createIssue({ force: true, project: "ASKS", title: "Thread owner" });
  await seedCommentThread(threadOwner.key, "When does the mirror run?", "At 03:00.");
  for (let index = 0; index < 24; index++) {
    const owner = await createIssue({ force: true, project: "ASKS", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const rows = page.locator("[data-inbox-row]");
  const list = page.getByTestId("inbox-list");
  const standing = (box: Locator) =>
    box.evaluate((node) => {
      const own = node.getBoundingClientRect();
      const bar = document.querySelector('[data-control="selection-bar"]')?.getBoundingClientRect();
      const barTop = bar?.top ?? Number.NaN;
      const held = document.querySelector('[data-testid="inbox-list"]');
      const middle = document.elementFromPoint(own.left + own.width / 2, own.top + own.height / 2);
      return {
        band: window.innerHeight - barTop,
        barBottom: bar?.bottom ?? Number.NaN,
        barHeight: bar?.height ?? Number.NaN,
        barTop,
        bottom: own.bottom,
        height: window.innerHeight,
        onTop: node.contains(middle),
        room: held === null ? Number.NaN : Number.parseFloat(getComputedStyle(held).paddingBottom),
        top: own.top,
      };
    });
  const clearOfBar = (
    reading: {
      barBottom: number;
      barTop: number;
      bottom: number;
      height: number;
      onTop: boolean;
      top: number;
    },
    phone: boolean
  ) => ({
    ok:
      (phone
        ? reading.top >= reading.barBottom && reading.bottom <= reading.height
        : reading.top >= 0 && reading.bottom <= reading.barTop) && reading.onTop,
    text: `stands from ${Math.round(reading.top)} to ${Math.round(reading.bottom)} px with the bar at ${Math.round(reading.barTop)}–${Math.round(reading.barBottom)} px, ${reading.onTop ? "drawn over by nothing" : "under another element"}`,
  });
  const roomAtEnd = () => list.evaluate((node) => getComputedStyle(node).paddingBottom);
  const toEnd = async () => {
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await list.evaluate((node) => {
      node.scrollTop = node.scrollHeight;
    });
    await settledScrollTop(page);
    await settledScrollTop(list);
  };
  for (const size of [
    { height: 664, width: 390 },
    { height: 900, width: 1440 },
  ]) {
    await page.setViewportSize(size);
    const phone = size.width === 390;
    const phoneHeader = page.locator("header[data-inbox-phone-bar]");
    const where = `Inbox at ${size.width}x${size.height}`;
    await page.goto("/?group=none");
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(20);
    await expect(bar).toHaveCount(0);
    if (phone) await expect(phoneHeader).toBeVisible();
    expect(await roomAtEnd(), `${where}: the list keeps room at its end with no bar`).toBe("0px");

    await rows.first().getByRole("checkbox").first().check();
    await expect(bar).toContainText("1 selected");
    if (phone) await expect(phoneHeader).toBeHidden();
    await toEnd();
    const lastBox = rows.last().getByRole("checkbox").first();
    const atEnd = await standing(lastBox);
    const last = clearOfBar(atEnd, phone);
    expect(last.ok, `${where}, the list at its end: the last row's checkbox ${last.text}`).toBe(
      true
    );
    if (phone) {
      expect(atEnd.barTop, where).toBe(0);
      expect(atEnd.barHeight, where).toBe(44);
      expect(atEnd.room, where).toBe(0);
    } else {
      expect(
        Math.abs(atEnd.band - atEnd.room),
        `${where}: the bar's band is ${atEnd.band} px and the room at the list's end ${atEnd.room} px`
      ).toBeLessThanOrEqual(1);
    }
    await lastBox.click();
    await expect(
      lastBox,
      `${where}: a click on the last row's checkbox did not tick it`
    ).toBeChecked();
    await expect(bar).toContainText("2 selected");
    await bar.getByRole("button", { exact: true, name: "Clear selection" }).click();
    await expect(bar).toHaveCount(0);
    await expect
      .poll(roomAtEnd, { message: `${where}: the room at the list's end outlived the bar` })
      .toBe("0px");

    const ids = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
    );
    const thread = ids.find((id) => isThreadRow(id)) ?? "";
    const ask = [...ids].reverse().find((id) => id !== "" && !isThreadRow(id)) ?? "";
    const askIndex = ids.indexOf(ask);
    const nextRow = inboxRow(page, ids[askIndex + 1] ?? ids[askIndex - 1] ?? "");
    await toEnd();
    await inboxRow(page, thread).getByRole("checkbox").first().check();
    await expect(bar).toContainText("1 selected");
    await toEnd();
    await inboxRow(page, ask).getByRole("checkbox").first().check();
    await expect(bar).toContainText("2 selected");
    const picker = listTrigger(bar, "Snooze selected asks");
    await picker.focus();
    await pickFromList(picker, "Later today");
    await expect(picker, `${where}: the Snooze left its control in the bar`).toHaveCount(0);
    await expect(bar).toContainText("1 selected");
    await expect(nextRow, `${where}: the bar's Snooze did not focus the next row`).toBeFocused();
    await nextFrames(page);
    await settledScrollTop(page);
    await settledScrollTop(list);
    const landed = clearOfBar(await standing(nextRow), phone);
    expect(landed.ok, `${where}: after the bar's Snooze the focused row ${landed.text}`).toBe(true);
    await bar.getByRole("button", { exact: true, name: "Clear selection" }).click();
    await expect(bar).toHaveCount(0);
    if (phone) {
      await page.evaluate(() => window.scrollTo(0, 0));
      await settledScrollTop(page);
      await expect(phoneHeader).toBeVisible();
    }
  }
});

// SLOW(>=2s): thirty threads and thirty asks seeded, and four bar presses with a `j` while the rows
test("a j while the selection bar's landing is owed leaves the focus on a control of the Inbox list, never the page body, once the rows the bar's Dismiss or Snooze took have gone, at 1024 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 30; index++) {
    const owner = await createIssue({ force: true, project: "CORE", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  for (let index = 0; index < 30; index++) {
    const issue = await createIssue({ project: "CORE", title: `Thread issue ${index}` });
    await seedCommentThread(
      issue.key,
      `Thread ${index}: when does it run?`,
      `At 0${index % 10}:00.`
    );
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const pointerTravels = (on: boolean) =>
    page.evaluate((go) => {
      const w = window as unknown as { __travelTimer?: number };
      window.clearInterval(w.__travelTimer);
      if (!go) return;
      w.__travelTimer = window.setInterval(() => {
        const root =
          document.querySelector('[data-testid="inbox-list"]')?.firstElementChild ?? null;
        const target = root?.querySelector("ul") ?? root;
        if (target === null || target === undefined) return;
        const rect = target.getBoundingClientRect();
        target.dispatchEvent(
          new PointerEvent("pointermove", {
            bubbles: true,
            clientX: rect.left + 3,
            clientY: rect.top + 3,
            pointerType: "mouse",
          })
        );
      }, 40);
    }, on);
  const wrong: string[] = [];
  for (const size of [
    { height: 768, width: 1024 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const press of ["Dismiss", "Snooze"] as const) {
      const where = `${press} at ${size.width}x${size.height}`;
      await page.goto("/?group=none");
      let ids: string[] = [];
      await expect
        .poll(
          async () => {
            ids = await drawnIds(page);
            const threads = ids.filter(isThreadRow).length;
            return Math.min(threads, ids.length - threads);
          },
          { message: `${where}: the list draws ten thread rows and ten ask rows`, timeout: 0 }
        )
        .toBeGreaterThanOrEqual(10);
      const kindRows = ids.filter((id) => isThreadRow(id) === (press === "Dismiss"));
      const upper = kindRows[8] ?? "";
      const lower = kindRows[9] ?? "";
      for (const id of [lower, upper]) {
        const mark = inboxRow(page, id).getByRole("checkbox").first();
        await mark.evaluate((node) => (node as HTMLInputElement).click());
        await expect(mark).toBeChecked();
      }
      await expect(bar).toBeVisible();
      await inboxRow(page, upper)
        .getByRole("checkbox")
        .first()
        .evaluate((node) => node.scrollIntoView({ block: "center" }));
      await settledScrollTop(page);
      await settledScrollTop(page.getByTestId("inbox-list"));
      await pointerTravels(true);
      if (press === "Dismiss") {
        await bar.getByRole("button", { name: /selected threads$/u }).focus();
        await page.keyboard.press("Enter");
      } else {
        const trigger = listTrigger(bar, "Snooze selected asks");
        await trigger.focus();
        await page.keyboard.press("Enter");
        await page.keyboard.type("tom");
        await expect(listOf(trigger).getByRole("option")).toHaveText(["Tomorrow"]);
        await page.keyboard.press("Enter");
      }
      await expect(bar).toHaveCount(0, { timeout: 15_000 });
      await nextFrames(page);
      await page.keyboard.press("j");
      await nextFrames(page);
      await pointerTravels(false);
      await expect(inboxRow(page, upper)).toHaveCount(0, { timeout: 15_000 });
      await expect(inboxRow(page, lower)).toHaveCount(0, { timeout: 15_000 });
      await settledScrollTop(page);
      await nextFrames(page);
      // One read is the answer: both rows have gone and the window holds still, so nothing moves
      // the focus after this.
      const focus = await page.evaluate(() => {
        const active = document.activeElement;
        const list = document.querySelector('[data-testid="inbox-list"]');
        return {
          body: active === null || active === document.body,
          inList: active !== null && list?.contains(active) === true,
          name:
            active === null
              ? "nothing"
              : `${active.tagName.toLowerCase()} "${(active.getAttribute("aria-label") ?? active.textContent ?? "").trim().slice(0, 60)}"`,
        };
      });
      if (focus.body || !focus.inList) {
        wrong.push(
          `${where}: after j and the rows' going the focus is on ${focus.body ? "the page body" : focus.name}`
        );
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): sixty asks seeded, and one bar Snooze read for two seconds after its landing.
test("after the Inbox bar's Snooze lands with the pointer travelling over the list, the list's box scrolls by nothing and the landed row and the reader's row stay where the landing left them @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 60; index++) {
    const owner = await createIssue({ force: true, project: "CORE", title: `Ask owner ${index}` });
    await createAsk(owner.key, { question: `Ask ${index}: which way?` }, SURFACE_SESSION);
  }
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  const list = page.getByTestId("inbox-list");
  await page.goto("/?group=none");
  await expect.poll(() => page.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(20);
  const ids = await page
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
  const upper = ids[12] ?? "";
  const lower = ids[13] ?? "";
  const after = ids[14] ?? "";
  const reader = ids[17] ?? "";
  for (const id of [lower, upper]) {
    const mark = inboxRow(page, id).getByRole("checkbox").first();
    await mark.evaluate((node) => (node as HTMLInputElement).click());
    await expect(mark).toBeChecked();
  }
  await expect(bar).toBeVisible();
  await list.evaluate((box, id) => {
    const mark = box.querySelector(`[data-inbox-row="${id}"] input[type="checkbox"]`);
    if (mark === null) return;
    const frame = box.getBoundingClientRect();
    box.scrollTop += mark.getBoundingClientRect().top - (frame.top + frame.height * 0.2);
  }, upper);
  await settledScrollTop(list);
  const readerBox = await inboxRow(page, reader).boundingBox();
  expect(readerBox, "the reader's row is drawn").not.toBeNull();
  await page.mouse.move(
    (readerBox?.x ?? 0) + (readerBox?.width ?? 0) - 8,
    (readerBox?.y ?? 0) + 10
  );
  await list.evaluate((box) => {
    const w = window as unknown as { __travelTimer?: number };
    window.clearInterval(w.__travelTimer);
    w.__travelTimer = window.setInterval(() => {
      const root = box.firstElementChild;
      const target = root?.querySelector("ul") ?? root;
      if (target === null || target === undefined) return;
      const rect = target.getBoundingClientRect();
      target.dispatchEvent(
        new PointerEvent("pointermove", {
          bubbles: true,
          clientX: rect.left + 3,
          clientY: rect.top + 3,
          pointerType: "mouse",
        })
      );
    }, 40);
  });
  await list.evaluate(
    (box, rows) => {
      const w = window as unknown as {
        __afterLanding?: { first: number[] | null; last: number[] | null; on: boolean };
      };
      const record = { first: null as number[] | null, last: null as number[] | null, on: true };
      w.__afterLanding = record;
      const top = (id: string) =>
        box.querySelector(`[data-inbox-row="${id}"]`)?.getBoundingClientRect().top ?? Number.NaN;
      const step = () => {
        if (!record.on) return;
        const landedRow = box.querySelector(`[data-inbox-row="${rows.after}"]`);
        const barGone =
          document.querySelector('[role="toolbar"][aria-label="Selected rows"]') === null;
        if (barGone && landedRow !== null && document.activeElement === landedRow) {
          const now = [box.scrollTop, top(rows.after), top(rows.reader)];
          if (record.first === null) record.first = now;
          record.last = now;
        }
        requestAnimationFrame(step);
      };
      requestAnimationFrame(step);
    },
    { after, reader }
  );
  const trigger = listTrigger(bar, "Snooze selected asks");
  await trigger.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.type("tom");
  await expect(listOf(trigger).getByRole("option")).toHaveText(["Tomorrow"]);
  await page.keyboard.press("Enter");
  await expect(bar).toHaveCount(0, { timeout: 15_000 });
  // The pointer goes on travelling for a second and a half after the bar has gone, as a reader's
  // hand moving over the list does, which keeps the snoozed rows drawn that long.
  await page.waitForTimeout(1500);
  await list.evaluate(() => {
    const w = window as unknown as { __travelTimer?: number };
    window.clearInterval(w.__travelTimer);
  });
  await expect(inboxRow(page, upper)).toHaveCount(0, { timeout: 15_000 });
  await expect(inboxRow(page, lower)).toHaveCount(0, { timeout: 15_000 });
  // A second after the rows have gone, which is past the 11 to 16 ms the scroll-back took, so the
  // page's record holds every frame the landing could still be moved in.
  await page.waitForTimeout(1000);
  await settledScrollTop(list);
  // One read is the answer: the rows have gone, the pointer rests and the box holds still, so the
  // record's first and last frames on the landed row are final.
  const seen = await page.evaluate(() => {
    const w = window as unknown as {
      __afterLanding?: { first: number[] | null; last: number[] | null; on: boolean };
    };
    const record = w.__afterLanding;
    if (record !== undefined) record.on = false;
    return { first: record?.first ?? null, last: record?.last ?? null };
  });
  const [scrollAt, landedAt, readerAt] = seen.first ?? [Number.NaN, Number.NaN, Number.NaN];
  const [scrollNow, landedNow, readerNow] = seen.last ?? [Number.NaN, Number.NaN, Number.NaN];
  const text =
    seen.first === null
      ? "the focus never stood on the row now at the place once the bar had gone"
      : `from the landing on, the box scrolled ${Math.round(scrollNow - scrollAt)} px, the landed row moved ` +
        `${Math.round(landedNow - landedAt)} px and the reader's row ${Math.round(readerNow - readerAt)} px`;
  expect(
    seen.first !== null &&
      Math.abs(scrollNow - scrollAt) <= 1 &&
      Math.abs(landedNow - landedAt) <= 1 &&
      Math.abs(readerNow - readerAt) <= 1,
    text
  ).toBe(true);
});

// SLOW(>=2s): thirty issues and fourteen asks seeded, and the drawer opened twice at each of two widths.
test("with rows of the project List marked, the Inbox drawer opened over the List keeps no room at its list's end for the List's selection bar, which the drawer covers, at 1440 and 1280", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const keys: string[] = [];
  for (let index = 0; index < 30; index++) {
    keys.push((await createIssue({ project: "CORE", title: `Drawer row ${index}` })).key);
  }
  for (let index = 0; index < 14; index++) {
    await createAsk(
      keys[index] ?? "",
      { options: [{ label: "Yes" }, { label: "No" }], question: `Drawer ask ${index}: ship it?` },
      asSession()
    );
  }
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const aside = page.getByTestId("inbox-drawer");
  const roomAtDrawerEnd = async (): Promise<number> => {
    await peekTrigger(page).click();
    await expect(drawer(page)).toBeVisible();
    await expect.poll(() => aside.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(5);
    await aside.evaluate((node) => {
      node.scrollTop = node.scrollHeight;
    });
    await settledScrollTop(aside);
    await nextFrames(page);
    const room = await aside.evaluate((node) => {
      const rows = node.querySelectorAll("[data-inbox-row]");
      const last = rows[rows.length - 1];
      const bottom = Math.min(window.innerHeight, node.getBoundingClientRect().bottom);
      return last === undefined ? Number.NaN : bottom - last.getBoundingClientRect().bottom;
    });
    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);
    return room;
  };
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
  ]) {
    await page.setViewportSize(size);
    const where = `the Inbox drawer over the project List at ${size.width}x${size.height}`;
    await page.goto("/projects/CORE/issues");
    await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(8);
    const unmarked = await roomAtDrawerEnd();
    const order = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
        .sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)
        .map((row) => row.getAttribute("data-issue-row") ?? "")
    );
    for (const key of [order[2] ?? "", order[3] ?? ""]) {
      const mark = page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      await mark.focus();
      await page.keyboard.press("Space");
      await expect(mark).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    const marked = await roomAtDrawerEnd();
    await expect(bar, `${where}: the List's bar went with the drawer`).toHaveCount(1);
    if (!(Math.abs(marked - unmarked) <= 1)) {
      wrong.push(
        `${where}: scrolled to its end the drawer shows ${Math.round(marked * 10) / 10} px below its last row with two List rows marked, against ${Math.round(unmarked * 10) / 10} px with none`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): thirty issues and eighteen asks seeded, and the drawer opened twice at each of two widths.
test("with rows of the project List marked, a landing of the Inbox drawer's selection bar near the drawer's foot scrolls the drawer's list no more than with none marked, at 1440 and 1280", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const keys: string[] = [];
  for (let index = 0; index < 30; index++) {
    keys.push((await createIssue({ project: "CORE", title: `Drawer row ${index}` })).key);
  }
  for (let index = 0; index < 18; index++) {
    await createAsk(
      keys[index] ?? "",
      { options: [{ label: "Yes" }, { label: "No" }], question: `Drawer ask ${index}: ship it?` },
      asSession()
    );
  }
  const listBar = page.getByRole("toolbar", { name: "Selected issues" });
  const drawerBar = page.getByRole("toolbar", { name: "Selected rows" });
  const aside = page.getByTestId("inbox-drawer");
  const markOf = (id: string) => aside.locator(`[data-inbox-row="${id}"] input[type="checkbox"]`);
  const clearLanding = async (): Promise<{ focused: boolean; moved: number }> => {
    await peekTrigger(page).click();
    await expect(drawer(page)).toBeVisible();
    await expect.poll(() => aside.locator("[data-inbox-row]").count()).toBeGreaterThanOrEqual(10);
    const ids = await aside.evaluate((node) =>
      [...node.querySelectorAll<HTMLElement>("[data-inbox-row]")]
        .filter((row) => row.querySelector('input[type="checkbox"]') !== null)
        .map((row) => row.getAttribute("data-inbox-row") ?? "")
    );
    const last = ids[7] ?? "";
    const place = async () => {
      await markOf(last).evaluate((mark) => {
        const box = mark.closest('[data-testid="inbox-drawer"]');
        if (box === null) return;
        const own = mark.getBoundingClientRect();
        const bottom = Math.min(window.innerHeight, box.getBoundingClientRect().bottom);
        box.scrollTop += (own.top + own.bottom) / 2 - (bottom - 30);
      });
      await settledScrollTop(aside);
      await nextFrames(page);
    };
    await place();
    for (const id of [ids[5] ?? "", last]) {
      await markOf(id).focus();
      await page.keyboard.press("Space");
      await expect(markOf(id)).toBeChecked();
    }
    await expect(drawerBar).toBeVisible();
    await place();
    await drawerBar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    const before = await aside.evaluate((node) => node.scrollTop);
    await page.keyboard.press("Enter");
    await expect(drawerBar).toHaveCount(0);
    await settledScrollTop(aside);
    await nextFrames(page);
    return {
      focused: await markOf(last).evaluate((mark) => mark === document.activeElement),
      moved: (await aside.evaluate((node) => node.scrollTop)) - before,
    };
  };
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
  ]) {
    await page.setViewportSize(size);
    const where = `the Inbox drawer over the project List at ${size.width}x${size.height}`;
    await page.goto("/projects/CORE/issues");
    await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(8);
    const none = await clearLanding();
    await page.goto("/projects/CORE/issues");
    await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(8);
    const order = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
        .sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)
        .map((row) => row.getAttribute("data-issue-row") ?? "")
    );
    for (const key of [order[2] ?? "", order[3] ?? ""]) {
      const mark = page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      await mark.focus();
      await page.keyboard.press("Space");
      await expect(mark).toBeChecked();
    }
    await expect(listBar).toContainText("2 selected");
    const marked = await clearLanding();
    await expect(listBar, `${where}: the List's bar went with the drawer's landing`).toHaveCount(1);
    if (!none.focused || !marked.focused) {
      wrong.push(
        `${where}: the drawer bar's Clear selection left the focus off the mark of the row marked last`
      );
    }
    if (!(Math.abs(marked.moved - none.moved) <= 1)) {
      wrong.push(
        `${where}: the drawer bar's Clear selection, landing on a mark 30 px above the drawer's bottom edge, scrolled the drawer's list ${Math.round(marked.moved)} px with two List rows marked, against ${Math.round(none.moved)} px with none`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the Delivery page opened four times, in each view, at two widths.
test("the Delivery page reaches every facet from its row, in both views, and its list answers keys only on a focused row", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await seedDeliveryFixture();
  await sql(
    `UPDATE delivery_settings
       SET last_error = 'the GitHub App is not installed on acme/widgets'
     WHERE singleton`,
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
       ('acme/widgets', 3, 'feat: a hubot widget', 'https://github.com/acme/widgets/pull/3', 'hubot',
        '2024-06-01T04:00:00Z', '2024-06-01T05:00:00Z', 2, 1, false, null, ARRAY['e2e-delivery-row'], false)`
  );
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(row, CONTROL.panelTrigger);
  const shown = main.getByText(/^\d+ PRs in current filter\/window$/);

  await page.goto(`/delivery?${DELIVERY_WINDOW}&author=octocat`);
  await expect(main.getByRole("img", { name: /^Delivery timeline/ })).toBeVisible();
  await expect(shown).toHaveText("2 PRs in current filter/window");
  const octocat = row.getByRole("button", { exact: true, name: "Remove Author: octocat filter" });
  await expect(octocat, "the Timeline draws no chip for ?author=").toBeVisible();
  await expect(trigger).toHaveText("Filter · 1");
  await octocat.click();
  await expect(shown).toHaveText("3 PRs in current filter/window");
  await expect(page).not.toHaveURL(/[?&]author=/);
  await expect(trigger).toHaveText("Filter");

  const panel = await openFilterPanel(page, main);
  for (const facet of [
    "Repository",
    "Session",
    "Priority",
    "Component",
    "Issue",
    "Parent agent",
    "Author",
    "Rework",
    "Deployed",
  ]) {
    await expect(
      panel.getByRole("button", { name: new RegExp(`^${facet}: `) }),
      `the Timeline's panel offers no ${facet}`
    ).toHaveCount(1);
  }
  await closeControlPanel(main);

  await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
  const prs = page.locator("tbody tr[data-pr-row]");
  await expect(prs).toHaveCount(3);
  await main.getByRole("button", { exact: true, name: "Filter Author" }).click();
  await page
    .getByRole("listbox", { name: "Author options" })
    .getByRole("option", { name: /^hubot/ })
    .click();
  await page.keyboard.press("Escape");
  await expect(prs).toHaveCount(1);
  const hubot = row.getByRole("button", { exact: true, name: "Remove Author: hubot filter" });
  await expect(hubot, "the List draws no chip for its Author column's filter").toBeVisible();
  await expect(trigger).toHaveText("Filter · 1");
  await hubot.click();
  await expect(prs).toHaveCount(3);
  await expect(main.getByRole("button", { exact: true, name: "Filter Author" })).toBeVisible();

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
  await expect(prs).toHaveCount(3);
  await focusThePage(page);
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
  await page.keyboard.press("ArrowDown");
  expect(
    await focusedRowOf(page, "data-pr-row"),
    "ArrowDown with the focus on the body put it in a row"
  ).toBeNull();
  await expect
    .poll(() => page.evaluate(() => window.scrollY), {
      message: "ArrowDown with the focus on the body did not scroll the page",
    })
    .toBeGreaterThan(0);
});

test("a column filter is visible and removable from the row even while its column is hidden", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  for (const [title, label] of [
    ["Ledger rollout", "frontend"],
    ["Mirror retries", "backend"],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { labels: [label] });
  }
  const main = page.getByTestId("main-content");
  const row = controlRow(main);
  const trigger = control(row, CONTROL.panelTrigger);
  const rows = page.locator("[data-issue-row]");
  const chip = row.getByRole("button", { exact: true, name: "Remove Label: frontend filter" });

  await openIssuesTab(page, "CORE", "List");
  await page.goto("/projects/CORE/issues?label=frontend");
  await expect(rows).toHaveCount(1);
  await expect(chip).toBeVisible();
  await expect(trigger).toHaveText("Filter · 1");

  await control(row, CONTROL.columnsMenu).click();
  await page.getByRole("checkbox", { exact: true, name: "Labels" }).click();
  await page.keyboard.press("Escape");
  await expect(main.getByRole("button", { name: /^Filter Labels/ })).toHaveCount(0);
  await expect(rows).toHaveCount(1);

  await expect(chip, "no chip is left for a filter whose column is hidden").toBeVisible();
  await expect(trigger).toHaveText("Filter · 1");
  await chip.click();
  await expect(rows).toHaveCount(2);
  await expect(page).not.toHaveURL(/[?&]label=/);
  await expect(trigger).toHaveText("Filter");
  await expect(chip).toHaveCount(0);
});

// SLOW(>=2s): the search bar and its Filter panel opened twice, for a typed date and a set one.
test("a date the reader gives the search bar's Updated since is their press, so the focus stays in the Filter panel @firefox @webkit", async ({
  browserName,
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Harbour lights" });
  await page.setViewportSize({ height: 900, width: 1440 });
  const wrong: string[] = [];
  for (const how of ["typed", "set"] as const) {
    if (how === "typed" && browserName === "webkit") continue;
    await page.goto("/");
    await expect(page.getByText("Nothing needs you", { exact: true })).toBeVisible();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const bar = page.getByRole("dialog", { name: "Search" });
    await expect(bar).toBeVisible();
    await page.keyboard.type("Harbour");
    await control(controlRow(bar), CONTROL.panelTrigger).click();
    const filters = page.getByRole("dialog", { name: "Filter" });
    const since = filters.getByLabel("Updated since", { exact: true });
    await expect(since).toBeVisible();
    const day = await page.evaluate(() => {
      const next = new Date();
      next.setDate(next.getDate() + 1);
      const pad = (value: number) => String(value).padStart(2, "0");
      return {
        iso: `${next.getFullYear()}-${pad(next.getMonth() + 1)}-${pad(next.getDate())}`,
        typed: `${pad(next.getMonth() + 1)}${pad(next.getDate())}${next.getFullYear()}`,
      };
    });
    if (how === "typed") {
      await since.focus();
      await page.keyboard.type(day.typed);
    } else {
      await since.fill(day.iso);
    }
    await expect(since).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    // The answer is read now: every hand-off of the loss has run, and nothing else moves the focus.
    const holder = await focusHolder(page);
    // Read after the same hand-offs as the holder above, so where the focus is is settled.
    const inFilter = await filters.evaluate((panel) => panel.contains(document.activeElement));
    if (!inFilter)
      wrong.push(`a ${how} date: the focus is on ${holder.name}, outside the Filter panel`);
    else if (holder.takesText)
      wrong.push(`a ${how} date: the focus is in ${holder.name}, which takes text`);
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): a save whose re-read is held offline until the 30 s request deadline ends its hold.
test("Save delivery settings keeps the keyboard focus through a save whose re-read the browser cannot send", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await seedDeliveryFixture();
  await seedFakeGithub({ "acme/widgets": { contents: "read", installation_id: 301 } });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  const save = page.getByRole("button", { name: "Save delivery settings" });
  await expect(save).toBeEnabled();
  await page.getByLabel("Deploy workflow").fill(".github/workflows/deploy-two.yml");
  const context = page.context();
  await page.route("**/api/v1/settings/delivery", async (route) => {
    if (route.request().method() !== "PUT") return route.fallback();
    const response = await route.fetch();
    await context.setOffline(true);
    await page.waitForFunction(() => !navigator.onLine);
    await route.fulfill({ response });
  });
  try {
    await save.focus();
    const entered = await save.evaluateHandle((button) => {
      const log: string[] = [];
      document.addEventListener(
        "focusin",
        (event) => {
          const target = event.target;
          if (target === button) {
            log.push("Save");
            return;
          }
          if (!(target instanceof HTMLElement)) return;
          const label = target instanceof HTMLInputElement ? target.labels?.[0]?.textContent : null;
          const named = target.getAttribute("aria-label") || label || target.textContent || "";
          log.push(`${target.tagName.toLowerCase()} "${named.trim().slice(0, 40)}"`);
        },
        true
      );
      return log;
    });
    await page.keyboard.press("Enter");
    await expect(save).toBeEnabled({ timeout: 45_000 });
    await nextFrames(page);
    await nextFrames(page);
    const wrong: string[] = [];
    // One read is the answer: Save is enabled again, and nothing else moves the focus now.
    const onSave = await save.evaluate((button) => button === document.activeElement);
    const holder = await focusHolder(page);
    if (!onSave) wrong.push(`1440 px, offline re-read: the focus is on ${holder.name}, not Save`);
    const others = (await entered.jsonValue()).filter((name) => name !== "Save");
    if (others.length > 0)
      wrong.push(
        `1440 px, offline re-read: after the press the focus entered ${others.join(", ")}`
      );
    expect(wrong, wrong.join("; ")).toEqual([]);
  } finally {
    await context.setOffline(false);
  }
});
