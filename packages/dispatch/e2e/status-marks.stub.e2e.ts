/** @stack stub
 *  The marks every stream draws (INFRA-6758 t-foundation; Verification c-fixes rows 4, 7 and 8,
 *  and triage fixes 17, 18 and 32), each read at 1440 and 1024 px with a mouse and at 390 px with
 *  a finger: each issue status's rings icon (`components/list/status-glyph.ts`), 16 px square,
 *  one icon for each status, named and with no word beside it, as a reference in a comment draws
 *  it (`refs/RefLink.tsx`) and as the Issues list's Status column draws it in its pill; an issue
 *  in progress, under test, in review or in its retro in the page's yellow; in the Inbox's rows,
 *  priority grey and urgency grey but for Blocking's red; an ask card's edge and a record's
 *  urgency notch grey but for Blocking's red; the Issues list's status bar in no blue; the issue
 *  page's priority "+" a ghost control at the one control height, which takes its press square
 *  with a finger; and the new issue page's "Add a priority" with its padding hung outside its
 *  place in the line. Each row reads what the page draws over one fixed answer, so it runs
 *  against a recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The
 *  stubbed layer"). The Board's cards draw no status mark of their own: a card stands in its
 *  status's column. The same two rows, one for each pointer, also run the design audits' own
 *  controls (`design-audits-controls.ts`) and read the compact popover (`compact-popover.ts`)
 *  over this scene's project POP, so that the pull-request lane pays one row for each pointer for
 *  all of this pull request's stubbed readings (its budget, `e2e/__tests__/pull-request-lane.test.ts`). */
import { expect, type Locator, type Page } from "@playwright/test";

import { answerAsk, createAsk, createComment, createIssue, createProject, patchIssue } from "./api";
import {
  expectLongChoiceWraps,
  type PopoverScene,
  popoverWithFinger,
  popoverWithMouse,
  seedCompactPopover,
} from "./compact-popover";
import {
  CONTROL_HEIGHT,
  type DesignAudit,
  designFindings,
  expectDesignAudits,
} from "./design-audits";
import { auditControlsWithFinger, auditControlsWithMouse } from "./design-audits-controls";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { withIssuePage } from "./issue-page-option";
import { stubbed } from "./stub/stub-test";

const agent = {
  actor: { id: "e2e-status-marks", kind: "session" as const },
  as: "agent" as const,
};

const DASHED = "circle r=6.25 dash=2.45 1.83";
const RING = "circle r=6.25";

/** Each status, and the first two shapes that tell its rings icon from every other's: the dashed
 *  ring before the work is taken on, the ring once it is to do, the pie that fills a quarter at
 *  a time as the work moves, and done's disc and check. */
const ICONS = {
  triage: { first: DASHED, second: "circle r=1.75" },
  icebox: { first: DASHED, second: "path M5 8h6" },
  backlog: { first: DASHED, second: null },
  todo: { first: RING, second: null },
  in_progress: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z" },
  testing: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z" },
  needs_review: { first: RING, second: "path M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z" },
  retro: { first: RING, second: "circle r=3.75" },
  done: { first: "circle r=7", second: "path M4.9 8.2l2.1 2.1 4.1-4.6" },
} as const;

type Shown = keyof typeof ICONS;

const SHOWN = Object.keys(ICONS) as Shown[];

/** The words each status is named by. */
const NAMES: Record<Shown, string> = {
  backlog: "Backlog",
  done: "Done",
  icebox: "Icebox",
  in_progress: "In progress",
  needs_review: "Needs review",
  retro: "Retro",
  testing: "Testing",
  todo: "Todo",
  triage: "Triage",
};

/** The tone each status's mark and bar segment is drawn in (the design's Part 5, rule 7): grey
 *  before the work starts, yellow while it moves or is in its retro, green once it is done. */
const TONES: Record<Shown, Tone> = {
  backlog: "grey",
  done: "green",
  icebox: "grey",
  in_progress: "yellow",
  needs_review: "yellow",
  retro: "yellow",
  testing: "yellow",
  todo: "grey",
  triage: "grey",
};

/** What the seed hands each row: the issue that holds each open ask and the ask, by urgency; the
 *  project; the answered asks, by urgency, and their issue; the issue whose comment names each
 *  status's issue; those issues, by status; and the compact popover's own project. */
interface Scene {
  readonly asked: Record<string, string>;
  readonly asks: Record<string, string>;
  readonly popover: PopoverScene;
  readonly project: string;
  readonly records: Record<string, string>;
  readonly settled: string;
  readonly source: string;
  readonly targets: Record<Shown, string>;
}

/** One issue in each status, a comment that names each of them, in the Inbox one open ask of
 *  each urgency on issues of P0 to P3, and on one more issue a High and a Blocking ask, each
 *  answered, whose records draw the urgency notch; and the compact popover's project. */
const test = stubbed(async (): Promise<Scene> => {
  await createProject({ key: "CORE", name: "Core" });
  const targets: Partial<Record<Shown, string>> = {};
  for (const status of SHOWN) {
    const target = await createIssue({ project: "CORE", title: `Target ${status}` });
    await patchIssue(target.key, { status });
    targets[status] = target.key;
  }
  const source = await createIssue({ project: "CORE", title: "Status marks source" });
  const named = SHOWN.map((status) => `dispatch://${targets[status]}`);
  await createComment(source.key, { body: `See ${named.join(", ")}.` }, agent);
  const asks: Record<string, string> = {};
  const asked: Record<string, string> = {};
  for (const [urgency, priority] of [
    ["blocking", 0],
    ["high", 1],
    ["med", 2],
    ["low", 3],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title: `Asked ${urgency}` });
    await patchIssue(issue.key, { priority });
    const ask = await createAsk(issue.key, { question: `Ask ${urgency}`, urgency }, agent);
    asks[urgency] = ask.id;
    asked[urgency] = issue.key;
  }
  const settled = await createIssue({ project: "CORE", title: "Answered asks" });
  const records: Record<string, string> = {};
  for (const urgency of ["blocking", "high"] as const) {
    const ask = await createAsk(
      settled.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship ${urgency}?`, urgency },
      agent
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
    records[urgency] = ask.id;
  }
  const popover = await seedCompactPopover();
  return {
    asked,
    asks,
    popover,
    project: "CORE",
    records,
    settled: settled.key,
    source: source.key,
    targets: targets as Record<Shown, string>,
  };
});

type Tone = "blue" | "green" | "grey" | "other" | "red" | "yellow";

/** A colour the page drew, as sRGB bytes and its alpha, beside the computed value it came from:
 *  the page reads it through a canvas, so a computed `oklch()` reads as an `rgb()` does. */
interface Drawn {
  readonly a: number;
  readonly b: number;
  readonly g: number;
  readonly r: number;
  readonly text: string;
}

/** The colour `property` of `element` draws in. */
async function drawnColour(
  element: Locator,
  property: "backgroundColor" | "borderLeftColor" | "color"
): Promise<Drawn> {
  return element.evaluate((node, name) => {
    const text = getComputedStyle(node)[name];
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const context = canvas.getContext("2d", { willReadFrequently: true });
    if (context === null) throw new Error("the page has no 2D canvas to read a colour through");
    context.fillStyle = text;
    context.fillRect(0, 0, 1, 1);
    const [r = 0, g = 0, b = 0, a = 0] = context.getImageData(0, 0, 1, 1).data;
    return { a: a / 255, b, g, r, text };
  }, property);
}

/** The tone of a drawn colour: grey is a neutral or the cool slate the design's greys are drawn
 *  in, or nothing at all; the others by hue, each well away from grey. */
function toneOf({ a, b, g, r }: Drawn): Tone {
  if (a === 0) return "grey";
  const max = Math.max(r, g, b);
  const spread = max - Math.min(r, g, b);
  let hue = 0;
  if (spread !== 0) {
    if (max === r) hue = 60 * (((g - b) / spread) % 6);
    else if (max === g) hue = 60 * ((b - r) / spread + 2);
    else hue = 60 * ((r - g) / spread + 4);
  }
  hue = (hue + 360) % 360;
  if (spread <= 12 || (spread <= 60 && hue >= 200 && hue <= 240)) return "grey";
  if (r >= 120 && r - Math.max(g, b) >= 80 && (hue >= 330 || hue <= 15)) return "red";
  if (spread >= 80 && hue >= 25 && hue <= 70) return "yellow";
  if (spread >= 60 && hue >= 90 && hue <= 170) return "green";
  if (spread >= 60 && hue >= 190 && hue <= 250) return "blue";
  return "other";
}

const said = (colour: Drawn) =>
  `${colour.text} = rgba(${colour.r}, ${colour.g}, ${colour.b}, ${colour.a})`;

/** The three windows each row reads, as `[name, width]`; 390 px is the `stub-phone` project's
 *  own, with a finger. */
const DESKTOP = [
  ["1440 px", 1440],
  ["1024 px", 1024],
] as const;

/** What a drawn mark shows: the status it names, its name, its test id, its size, its first two
 *  shapes, and any words drawn in it. */
async function markOf(mark: Locator) {
  return mark.evaluate((svg) => {
    const shape = (element: Element | undefined) => {
      if (element === undefined) return null;
      if (element.tagName === "path") return `path ${element.getAttribute("d")}`;
      const dash = element.getAttribute("stroke-dasharray");
      return `circle r=${element.getAttribute("r")}${dash === null ? "" : ` dash=${dash}`}`;
    };
    const box = svg.getBoundingClientRect();
    return {
      first: shape(svg.children[0]),
      glyph: svg.getAttribute("data-status-glyph"),
      name: svg.getAttribute("aria-label"),
      second: shape(svg.children[1]),
      size: `${Math.round(box.width)} by ${Math.round(box.height)}`,
      testId: svg.getAttribute("data-testid"),
      words: (svg.textContent ?? "").trim(),
    };
  });
}

/** Each target's reference in the source's comment, once the comment is drawn. */
async function references(page: Page, scene: { source: string; targets: Record<Shown, string> }) {
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  return (status: Shown) =>
    turns.locator(`a[data-dispatch-ref][href="/issues/${scene.targets[status]}"]`).first();
}

// c-fixes rows 4 and 8: each status draws its own rings icon, and the reference holds its key
// alone beside it, no status word.
async function expectReferenceIcons(
  page: Page,
  scene: { source: string; targets: Record<Shown, string> },
  where: string
): Promise<void> {
  const reference = await references(page, scene);
  const drawn = new Set<string>();
  for (const status of SHOWN) {
    const link = reference(status);
    await expect(link).toBeVisible();
    const mark = link.locator("svg[data-status-glyph]");
    await expect(mark).toHaveCount(1);
    expect(await markOf(mark), `${where}: ${status}'s mark`).toEqual({
      ...ICONS[status],
      glyph: status,
      name: NAMES[status],
      size: "16 by 16",
      testId: `status-icon-rings-${status}`,
      words: "",
    });
    expect
      .soft(
        (await link.innerText()).replace(/\s+/gu, " ").trim(),
        `${where}: ${status}'s reference draws its key alone`
      )
      .toBe(scene.targets[status]);
    drawn.add(await mark.innerHTML());
  }
  // No two statuses draw the same icon.
  expect(drawn.size, `${where}: one icon for each status`).toBe(SHOWN.length);
}

// The Issues list's Status column draws each row's status as a pill holding its rings icon, in
// the status's own tone (yellow while the work moves).
async function expectListIcons(page: Page, where: string): Promise<void> {
  await page.goto("/projects/CORE/issues");
  const table = page.getByRole("table", { name: "Project issues table" });
  await expect(table).toBeVisible();
  const rows = table.getByRole("row").filter({ hasText: /Target [a-z_]+/u });
  await expect(rows.first()).toBeVisible();
  const read: string[] = [];
  // The stubbed table draws every recorded row in the render that drew the first, which the line
  // above waited for, so one read lists them all.
  for (const row of await rows.all()) {
    // A row's words are drawn with the row itself, so one read of them names its status.
    const status = /Target ([a-z_]+)/u.exec(await row.innerText())?.[1] as Shown | undefined;
    if (status === undefined || !(status in ICONS)) continue;
    const mark = row.locator('[data-list-part="status"] svg[data-status-glyph]');
    await expect(
      mark,
      `${where}: ${status}'s row draws one rings icon in its Status pill`
    ).toHaveCount(1);
    expect
      .soft(await mark.getAttribute("data-testid"), `${where}: ${status}'s row`)
      .toBe(`status-icon-rings-${status}`);
    const colour = await drawnColour(mark, "color");
    expect
      .soft(toneOf(colour), `${where}: ${status}'s row icon is ${TONES[status]} (${said(colour)})`)
      .toBe(TONES[status]);
    read.push(status);
  }
  // The list's default view leaves out at most one status of the nine.
  expect(
    read.length,
    `${where}: the rows the list draws (${read.join(", ")})`
  ).toBeGreaterThanOrEqual(8);
}

async function ringsWithMouse(page: Page, scene: Scene): Promise<void> {
  for (const [where, width] of DESKTOP) {
    await page.setViewportSize({ height: 900, width });
    await expectReferenceIcons(page, scene, where);
    await expectListIcons(page, where);
  }
}

async function ringsWithFinger(page: Page, scene: Scene): Promise<void> {
  await expectReferenceIcons(page, scene, "390 px");
  await expectListIcons(page, "390 px");
}

// The plan's t-foundation outcome: an issue in progress is yellow, and so is one under test, in
// review or in its retro; before the work starts the mark is grey, and once done green.
async function expectYellowWork(
  page: Page,
  scene: { source: string; targets: Record<Shown, string> },
  where: string
): Promise<void> {
  const reference = await references(page, scene);
  for (const status of SHOWN) {
    const mark = reference(status).locator("svg[data-status-glyph]");
    await expect(mark).toHaveCount(1);
    const colour = await drawnColour(mark, "color");
    expect
      .soft(toneOf(colour), `${where}: ${status}'s mark is ${TONES[status]} (${said(colour)})`)
      .toBe(TONES[status]);
  }
}

// c-fixes row 7: in the Inbox every priority is grey, text and ground, and urgency is grey but
// for Blocking's red.
async function expectInboxGrey(
  page: Page,
  asks: Record<string, string>,
  where: string
): Promise<void> {
  await page.goto("/?assignee=everyone");
  for (const [urgency, id] of Object.entries(asks)) {
    const row = page.locator(`[data-inbox-row="${id}"]`).first();
    await expect(row).toBeVisible();
    const priority = row.locator("[data-inbox-priority]").first();
    await expect(priority, `${where}: ${urgency}'s row draws its priority`).toBeVisible();
    for (const property of ["color", "backgroundColor"] as const) {
      const colour = await drawnColour(priority, property);
      expect
        .soft(toneOf(colour), `${where}: ${urgency}'s priority ${property} (${said(colour)})`)
        .toBe("grey");
    }
    const word = row.locator(`[data-inbox-urgency="${urgency}"]`).first();
    await expect(word, `${where}: ${urgency}'s row draws its urgency`).toBeVisible();
    const colour = await drawnColour(word, "color");
    expect
      .soft(toneOf(colour), `${where}: ${urgency}'s urgency word (${said(colour)})`)
      .toBe(urgency === "blocking" ? "red" : "grey");
    if (urgency !== "blocking") {
      const ground = await drawnColour(word, "backgroundColor");
      expect
        .soft(toneOf(ground), `${where}: ${urgency}'s urgency ground (${said(ground)})`)
        .toBe("grey");
    }
  }
}

// Triage fix 32, colour outside its one job, on the surface this part owns: the Issues list's
// status bar draws each segment in its status's tone, never in blue, which is for links, focus,
// the selected item and the unread dot alone (the design's Part 5, rule 7). The list opens on
// the open statuses, so the row picks all nine in the Status filter (`?status=`, the table's own
// column filter) to read done's segment too, once the closed issues it asks for are read.
async function expectBarTones(page: Page, project: string, where: string): Promise<void> {
  const picks = SHOWN.map((status) => `status=${status}`).join("&");
  await page.goto(`/projects/${project}/issues?${picks}`);
  const bar = page.getByRole("group", { name: "Issues by status" });
  await expect(bar).toBeVisible();
  await expect(bar.locator(`button[title^="${NAMES.done}:"]`)).toBeVisible();
  const statusOf = new Map(SHOWN.map((status) => [NAMES[status], status]));
  const read: string[] = [];
  // The bar draws all of its segments in one render, and the line above waited for its last one,
  // Done, so one read lists every segment.
  for (const segment of await bar.getByRole("button").all()) {
    // A segment's title is written in the render that draws it, so one read of it names its status.
    const name = (await segment.getAttribute("title"))?.split(":")[0] ?? "";
    const status = statusOf.get(name);
    expect(status, `${where}: the bar's segment "${name}" names a status`).toBeDefined();
    if (status === undefined) continue;
    const colour = await drawnColour(segment, "backgroundColor");
    expect
      .soft(toneOf(colour), `${where}: the ${status} segment (${said(colour)})`)
      .toBe(TONES[status]);
    read.push(status);
  }
  expect([...read].sort(), `${where}: the bar draws a segment for each status`).toEqual(
    [...SHOWN].sort()
  );
}

// Triage fix 17 on the part this pull request owns: the issue page's priority trigger in the
// sidebar's Advances row (`features/priorities/IssuePriorityLine.tsx`) is a ghost control at the
// design language's one control height, which the pointer sets and not the window's width - 28 px
// with a mouse, in a narrow window too, and 36 px with a finger, on a wide screen too - with no
// border and no fill at rest, where `main` drew an outlined 22 px square among ghost controls. With
// a finger it takes a press anywhere on its 44 px square (`ds-control`, `styles.css`), drawn by the
// real stylesheet. On an issue that advances none it says "Add a priority" (step 9's review,
// fix 29), as the seed's issue does.
async function expectGhostPlus(
  page: Page,
  issue: string,
  height: number,
  where: string
): Promise<void> {
  await page.goto(`/issues/${issue}`);
  // The sidebar stands beside the body from 1280 px, folded under the header from 761 to
  // 1279 px, where the helper opens its fold, and after the body below that.
  await openIssueDetails(page);
  const plus = issueDetailsRow(page, "advances").getByRole("button", {
    name: `Add a priority to ${issue}`,
  });
  await expect(plus).toBeVisible();
  const look = await plus.evaluate((button) => {
    const style = getComputedStyle(button);
    return {
      border: [
        style.borderTopWidth,
        style.borderRightWidth,
        style.borderBottomWidth,
        style.borderLeftWidth,
      ],
      height: Math.round(button.getBoundingClientRect().height),
      words: (button.textContent ?? "").trim(),
    };
  });
  expect.soft(look, `${where}: the priority trigger`).toEqual({
    border: ["0px", "0px", "0px", "0px"],
    height,
    words: "Add a priority",
  });
  const ground = await drawnColour(plus, "backgroundColor");
  expect.soft(ground.a, `${where}: the priority "+" has no fill at rest (${said(ground)})`).toBe(0);
  if (height === CONTROL_HEIGHT.coarse) {
    // At 390 px the sidebar stands after the body, below the first screen, and the audit reads
    // only a control in view (a square around one out of view would read what covers it).
    await plus.scrollIntoViewIfNeeded();
    await plus.evaluate((button) => button.setAttribute("data-audit-root", ""));
    expect
      .soft(
        await designFindings(page, "[data-audit-root]", "presses"),
        `${where}: the priority "+" takes a press anywhere on its square`
      )
      .toEqual([]);
  }
}

async function ghostWithMouse(page: Page, scene: Scene): Promise<void> {
  for (const width of [1440, 390]) {
    await page.setViewportSize({ height: 900, width });
    await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.fine, `${width} px with a mouse`);
  }
}

async function ghostWithFinger(page: Page, scene: Scene): Promise<void> {
  await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.coarse, "390 px with a finger");
  await page.setViewportSize({ height: 768, width: 1024 });
  await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.coarse, "1024 px with a finger");
}

// c-fixes row 7 on an ask's own card and record, as the grey ruling puts it: the left edge of an
// open ask's card (`AskCard`) and the notch a High or a Blocking record hangs over its frame
// (`UrgencyNotch`) are grey but for Blocking's red, on the issue's conversation.
async function expectAskUrgencyGrey(
  page: Page,
  scene: {
    asked: Record<string, string>;
    asks: Record<string, string>;
    records: Record<string, string>;
    settled: string;
  },
  where: string
): Promise<void> {
  for (const [urgency, issue] of Object.entries(scene.asked)) {
    await page.goto(`/issues/${issue}/conversation`);
    const card = page.locator(`[data-turn] [data-ask-card="${scene.asks[urgency]}"]`);
    await expect(card, `${where}: ${urgency}'s open card`).toBeVisible();
    const edge = await drawnColour(card, "borderLeftColor");
    expect
      .soft(toneOf(edge), `${where}: ${urgency}'s card edge (${said(edge)})`)
      .toBe(urgency === "blocking" ? "red" : "grey");
  }
  await page.goto(`/issues/${scene.settled}/conversation`);
  for (const [urgency, id] of Object.entries(scene.records)) {
    const notch = page.locator(`[data-ask-record="${id}"] [data-ask-urgency-notch]`).first();
    await expect(notch, `${where}: ${urgency}'s record draws its notch`).toBeVisible();
    const words = await drawnColour(notch, "color");
    expect
      .soft(toneOf(words), `${where}: ${urgency}'s notch words (${said(words)})`)
      .toBe(urgency === "blocking" ? "red" : "grey");
    const ground = await drawnColour(notch, "backgroundColor");
    expect
      .soft(toneOf(ground), `${where}: ${urgency}'s notch ground (${said(ground)})`)
      .toBe("grey");
  }
}

// The colours of the plan's t-foundation outcome, in one row for each pointer: an issue in
// progress, under test, in review or in its retro draws its mark in yellow; the Inbox draws every
// priority grey, and urgency grey but for Blocking's red; the Issues list's status bar draws no
// blue (grey before the work, yellow while it moves, green once done); and an ask card's edge and
// a record's urgency notch are grey but for Blocking's red.
async function coloursWithMouse(page: Page, scene: Scene): Promise<void> {
  for (const [where, width] of DESKTOP) {
    await page.setViewportSize({ height: 900, width });
    await expectYellowWork(page, scene, where);
    await expectInboxGrey(page, scene.asks, where);
    await expectBarTones(page, scene.project, where);
    await expectAskUrgencyGrey(page, scene, where);
  }
}

async function coloursWithFinger(page: Page, scene: Scene): Promise<void> {
  await expectYellowWork(page, scene, "390 px");
  await expectInboxGrey(page, scene.asks, "390 px");
  await expectBarTones(page, scene.project, "390 px");
  await expectAskUrgencyGrey(page, scene, "390 px");
}

// Triage fix 18 on the part this pull request draws: on the new issue page, an issue that
// advances no priority draws "Add a priority" in Details' add row (`IssuePriorityLine.tsx`), a
// ghost control that hangs its own 8 px of padding outside its place in the line (`-ml-2`), so
// its words stand where the line puts its next item - the row's gap after the control before
// it, or the row's own edge where nothing is before it - and its box starts 8 px left of them.
async function expectAddPriority(page: Page, issue: string, where: string): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${issue}/conversation`);
  await expect(page.locator("[data-issue-page]")).toHaveCount(1);
  await expect(page.getByTestId("issue-column")).toBeVisible();
  await page.keyboard.press("Shift+M");
  const details = page.getByTestId("desktop-margin-shell");
  await expect(details, `${where}: Shift+M opens Details`).toBeVisible();
  const trigger = details.getByRole("button", { name: `Add a priority to ${issue}` });
  await expect(trigger).toBeVisible();
  const read = await trigger.evaluate((button) => {
    const box = button.getBoundingClientRect();
    const range = document.createRange();
    range.selectNodeContents(button);
    const words = range.getBoundingClientRect().left;
    const line = button.closest('[data-testid="issue-advances"]')?.parentElement;
    if (line === undefined || line === null) return null;
    const style = getComputedStyle(line);
    const before = [...line.querySelectorAll("button")]
      .filter((other) => other.closest('[data-testid="issue-advances"]') === null)
      .map((other) => other.getBoundingClientRect())
      .filter(
        (other) =>
          other.width > 0 &&
          other.top < box.bottom &&
          other.bottom > box.top &&
          other.right <= words
      );
    const start =
      before.length === 0
        ? line.getBoundingClientRect().left + Number.parseFloat(style.paddingLeft)
        : Math.max(...before.map((other) => other.right)) + Number.parseFloat(style.columnGap);
    return { box: box.left, start, words };
  });
  expect(read, `${where}: "Add a priority" stands in Details' add row`).not.toBeNull();
  const { box = 0, start = 0, words = 0 } = read ?? {};
  const seen = JSON.stringify(read);
  expect
    .soft(Math.abs(words - start), `${where}: its words start where the line puts them (${seen})`)
    .toBeLessThanOrEqual(0.5);
  expect
    .soft(Math.abs(words - box - 8), `${where}: its box starts 8 px left of its words (${seen})`)
    .toBeLessThanOrEqual(0.5);
}

async function addPriorityWithMouse(page: Page, scene: Scene): Promise<void> {
  for (const [where, width] of DESKTOP) {
    await page.setViewportSize({ height: 900, width });
    await expectAddPriority(page, scene.source, where);
  }
}

async function addPriorityWithFinger(page: Page, scene: Scene): Promise<void> {
  await expectAddPriority(page, scene.source, "390 px");
}

// Verification c-quality on each surface this pull request draws on: the parts it draws pass
// the design audits (`e2e/design-audits.ts`) at 1440 and 1024 px with a mouse and at 390 px with
// a finger. A part that holds no control names `controls` and `presses` in `nothingToRead`, so a
// control drawn into it fails the row; the compact popover and the Issues list's control bar are
// read in `compact-popover.ts`.

/** Marks each element `parts` finds as a root the audits read, once the first is drawn, and
 *  answers the selector of the roots. */
async function auditRoots(parts: Locator): Promise<string> {
  await expect(parts.first()).toBeVisible();
  await parts.evaluateAll((elements) => {
    for (const element of elements) element.setAttribute("data-audit-root", "");
  });
  return "[data-audit-root]";
}

interface AuditedSurface {
  /** The surface, as the row's name and each audit's message say it. */
  readonly name: string;
  /** The audits with nothing of their kind among the parts read. */
  readonly nothingToRead: readonly DesignAudit[];
  /** Opens the surface and answers the selector of the parts this pull request draws there. */
  readonly open: (page: Page, scene: Scene) => Promise<string>;
}

const NO_CONTROL: readonly DesignAudit[] = ["controls", "presses"];

const AUDITED: readonly AuditedSurface[] = [
  {
    name: "the Issues list's status pills",
    nothingToRead: NO_CONTROL,
    open: async (page, scene) => {
      await page.goto(`/projects/${scene.project}/issues`);
      const table = page.getByRole("table", { name: "Project issues table" });
      return auditRoots(table.locator('[data-list-part="status"]'));
    },
  },
  {
    name: "a comment's references",
    nothingToRead: NO_CONTROL,
    open: async (page, scene) => {
      const reference = await references(page, scene);
      await expect(reference("done")).toBeVisible();
      const turns = page.getByRole("list", { name: "Conversation turns" });
      return auditRoots(turns.locator("a[data-dispatch-ref]"));
    },
  },
  {
    name: "the Board's column headings and rails",
    nothingToRead: NO_CONTROL,
    open: async (page, scene) => {
      await page.goto(`/projects/${scene.project}`);
      await page.getByRole("button", { exact: true, name: "Board" }).click();
      const board = page.getByRole("region", { name: "Project board" });
      return auditRoots(
        board.locator('[data-testid="board-column-header"], [data-testid="board-column-rail"]')
      );
    },
  },
  {
    name: "the Inbox rows' priority and urgency",
    nothingToRead: [...NO_CONTROL, "icons"],
    open: async (page, scene) => {
      await page.goto("/?assignee=everyone");
      const rows = Object.values(scene.asks).map((id) => `[data-inbox-row="${id}"]`);
      return auditRoots(
        page.locator(rows.join(", ")).locator("[data-inbox-priority], [data-inbox-urgency]")
      );
    },
  },
  {
    name: "a record's urgency notch",
    nothingToRead: [...NO_CONTROL, "icons"],
    open: async (page, scene) => {
      await page.goto(`/issues/${scene.settled}/conversation`);
      return auditRoots(page.locator("[data-ask-record] [data-ask-urgency-notch]"));
    },
  },
  {
    name: "the new issue page's add row",
    nothingToRead: ["icons"],
    open: async (page, scene) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${scene.source}/conversation`);
      await expect(page.getByTestId("issue-column")).toBeVisible();
      await page.keyboard.press("Shift+M");
      const details = page.getByTestId("desktop-margin-shell");
      const add = details.getByRole("button", { name: `Add a priority to ${scene.source}` });
      await expect(add).toBeVisible();
      // "Add a priority" in the add row, the part this pull request draws there; the Add menu
      // before it is the new issue page's own. At 390 px Details' sheet scrolls, and the presses
      // audit reads a control only once no scroll box cuts it.
      await add.scrollIntoViewIfNeeded();
      return auditRoots(add);
    },
  },
];

// One row for each pointer reads all of this pull request's stubbed readings, so the pull-request
// lane pays one row for each (its budget, `e2e/__tests__/pull-request-lane.test.ts`): first the
// design audits' own controls, on pages the row writes; then the compact popover over POP, before
// any step switches the context to the new issue page; the rings icons, the colours, the priority
// "+", each surface's design audits, surface by surface and each at its widths; and, last,
// "Add a priority" and the popover's choice whose words wrap, since the new issue page's add row
// and they switch the context to the new issue page. Each audit is a soft assertion that names
// its surface and width.
test('every status mark, colour and surface this pull request draws holds its look and passes the design audits at 1440 and 1024 px, the priority "+" at 1440 and 390 px with a mouse, the design audits fail on their own seeded faults, and the compact popover passes them, draws no choice under Clear and grows a choice whose words wrap @pr', async ({
  page,
  scene,
}) => {
  test.setTimeout(480_000);
  await auditControlsWithMouse(page);
  await popoverWithMouse(page, scene.popover);
  await ringsWithMouse(page, scene);
  await coloursWithMouse(page, scene);
  await ghostWithMouse(page, scene);
  for (const surface of AUDITED) {
    for (const [, width] of DESKTOP) {
      await page.setViewportSize({ height: 900, width });
      const roots = await surface.open(page, scene);
      await expectDesignAudits(page, roots, surface.name, { nothingToRead: surface.nothingToRead });
    }
  }
  await addPriorityWithMouse(page, scene);
  await page.setViewportSize({ height: 900, width: 1440 });
  await expectLongChoiceWraps(page, scene.popover.long, 28);
});

test('every status mark, colour and surface this pull request draws holds its look and passes the design audits with a finger at 390 px, the priority "+" at 390 and 1024 px, the design audits read a finger\'s press squares, and the compact popover passes them, draws no choice under Clear, gives the choice above Clear its own presses and grows a choice whose words wrap @phone @phone-only @pr', async ({
  page,
  scene,
}) => {
  test.setTimeout(480_000);
  await auditControlsWithFinger(page);
  await popoverWithFinger(page, scene.popover);
  await ringsWithFinger(page, scene);
  await coloursWithFinger(page, scene);
  await ghostWithFinger(page, scene);
  await page.setViewportSize({ height: 664, width: 390 });
  for (const surface of AUDITED) {
    const roots = await surface.open(page, scene);
    await expectDesignAudits(page, roots, surface.name, { nothingToRead: surface.nothingToRead });
  }
  await addPriorityWithFinger(page, scene);
  await expectLongChoiceWraps(page, scene.popover.long, 36);
});
