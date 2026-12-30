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
 *  status's column. The two rows, one for each pointer, also run the design audit controls
 *  (`design-audits-controls.ts`) and read the compact popover (`compact-popover.ts`) in project POP. */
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
import { revealStatusMark, showStatusColumns } from "./filters";
import { withIssuePage } from "./issue-page-option";
import { markIssuesRead } from "./stub/read-issues";
import { stubbed } from "./stub/stub-test";

const agent = {
  actor: { id: "e2e-status-marks", kind: "session" as const },
  as: "agent" as const,
};

const NAMES = {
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

type Shown = keyof typeof NAMES;
const SHOWN = Object.keys(NAMES) as Shown[];
const ALL_STATUSES = SHOWN.map((status) => `status=${status}`).join("&");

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
  await markIssuesRead([source.key, ...Object.values(asked), settled.key, popover.long]);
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

interface Drawn {
  readonly a: number;
  readonly b: number;
  readonly g: number;
  readonly r: number;
  readonly text: string;
}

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

const DESKTOP = [
  ["1440 px", 1440],
  ["1024 px", 1024],
] as const;

async function markOf(mark: Locator) {
  return mark.evaluate((svg) => {
    const box = svg.getBoundingClientRect();
    return {
      ring: svg.firstElementChild?.localName,
      glyph: svg.getAttribute("data-status-glyph"),
      name: svg.getAttribute("aria-label"),
      size: `${Math.round(box.width)} by ${Math.round(box.height)}`,
      testId: svg.getAttribute("data-testid"),
      words: (svg.textContent ?? "").trim(),
    };
  });
}

/** The source conversation's links, one for each status, as the loaded page draws them. */
function referenceLinks(
  page: Page,
  scene: { targets: Record<Shown, string> }
): (status: Shown) => Locator {
  const turns = page.getByRole("list", { name: "Conversation turns" });
  return (status: Shown) =>
    turns.locator(`a[data-dispatch-ref][href="/issues/${scene.targets[status]}"]`).first();
}

async function references(page: Page, scene: { source: string; targets: Record<Shown, string> }) {
  await page.goto(`/issues/${scene.source}/conversation`);
  return referenceLinks(page, scene);
}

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
      ring: "circle",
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
  expect(drawn.size, `${where}: one icon for each status`).toBe(SHOWN.length);
  if (process.env.STATUS_MEDIA) {
    await page.screenshot({
      path: `${process.env.STATUS_MEDIA}/references-${where}.png`,
      fullPage: true,
    });
  }
}

/** Each row's rings icon on the loaded Issues list of every status (`coreIssues`). */
async function expectListIcons(page: Page, where: string): Promise<void> {
  const table = page.getByRole("table", { name: "Project issues table" });
  await expect(table).toBeVisible();
  const rows = table.getByRole("row").filter({ hasText: /Target [a-z_]+/u });
  await expect(rows).toHaveCount(SHOWN.length);
  const observed = new Map<Shown, string>();
  const read = new Set<Shown>();
  for (const row of await rows.all()) {
    const status = /Target ([a-z_]+)/u.exec(await row.innerText())?.[1] as Shown | undefined;
    if (status === undefined || !Object.hasOwn(NAMES, status)) continue;
    const mark = row.locator('[data-list-part="status"] svg[data-status-glyph]');
    await expect(
      mark,
      `${where}: ${status}'s row draws one rings icon in its Status pill`
    ).toHaveCount(1);
    expect
      .soft(await mark.getAttribute("data-testid"), `${where}: ${status}'s row`)
      .toBe(`status-icon-rings-${status}`);
    observed.set(status, (await row.innerText()).match(/CORE-\d+/u)?.[0] ?? "");
    const colour = await drawnColour(mark, "color");
    expect
      .soft(toneOf(colour), `${where}: ${status}'s row icon is ${TONES[status]} (${said(colour)})`)
      .toBe(TONES[status]);
    read.add(status);
  }
  expect([...read].sort(), `${where}: the list draws each status once`).toEqual([...SHOWN].sort());
  if (process.env.STATUS_MEDIA) {
    const restore = await showStatusColumns(page);
    try {
      for (const [status, key] of observed) {
        const row = table.getByRole("row").filter({ has: page.getByText(key, { exact: true }) });
        const mark = row.locator(`[data-list-part="status"] svg[data-status-glyph="${status}"]`);
        await revealStatusMark(mark);
        await page.screenshot({
          animations: "disabled",
          path: `${process.env.STATUS_MEDIA}/row-${where}-${status}.png`,
        });
      }
    } finally {
      await restore();
    }
  }
}

/** A capture run (`STATUS_MEDIA`) scrolls and reveals parts of the page for its pictures, so it
 *  loads the page again before a read that shares the load. A run with no captures reads on the
 *  page as it was loaded. */
async function afterCaptures(page: Page): Promise<void> {
  if (process.env.STATUS_MEDIA) await page.reload();
}

/** Each status's reference on the loaded source conversation is drawn in its status's tone. */
async function expectYellowWork(
  page: Page,
  scene: { targets: Record<Shown, string> },
  where: string
): Promise<void> {
  const reference = referenceLinks(page, scene);
  for (const status of SHOWN) {
    const mark = reference(status).locator("svg[data-status-glyph]");
    await expect(mark).toHaveCount(1);
    const colour = await drawnColour(mark, "color");
    expect
      .soft(toneOf(colour), `${where}: ${status}'s mark is ${TONES[status]} (${said(colour)})`)
      .toBe(TONES[status]);
  }
}

/** The source conversation at one width, loaded once for every read of it: each status's rings
 *  icon, the tone it is drawn in, then the design audits of the references. The audits mark what
 *  they read (`auditRoots`), so they come last. */
async function sourceConversation(page: Page, scene: Scene, where: string): Promise<void> {
  await expectReferenceIcons(page, scene, where);
  await afterCaptures(page);
  await expectYellowWork(page, scene, where);
  await expect(referenceLinks(page, scene)("done")).toBeVisible();
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const roots = await auditRoots(turns.locator("a[data-dispatch-ref]"));
  await expectDesignAudits(page, roots, "a comment's references", { nothingToRead: NO_CONTROL });
}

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
    if (process.env.STATUS_MEDIA) {
      await row.screenshot({ path: `${process.env.STATUS_MEDIA}/inbox-${where}-${urgency}.png` });
    }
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

/** The Inbox of every assignee at one width, loaded once: the rows' greys, then the design audits
 *  of their priority and urgency, which mark what they read and so come last. */
async function inboxRows(page: Page, asks: Record<string, string>, where: string): Promise<void> {
  await expectInboxGrey(page, asks, where);
  await afterCaptures(page);
  const rows = Object.values(asks).map((id) => `[data-inbox-row="${id}"]`);
  const roots = await auditRoots(
    page.locator(rows.join(", ")).locator("[data-inbox-priority], [data-inbox-urgency]")
  );
  await expectDesignAudits(page, roots, "the Inbox rows' priority and urgency", {
    nothingToRead: [...NO_CONTROL, "icons"],
  });
}

/** The status bar's tones on the loaded Issues list of every status (`coreIssues`). */
async function expectBarTones(page: Page, where: string): Promise<void> {
  const bar = page.getByRole("group", { name: "Issues by status" });
  await expect(bar).toBeVisible();
  await expect(bar.locator(`button[title^="${NAMES.done}:"]`)).toBeVisible();
  const statusOf = new Map(SHOWN.map((status) => [NAMES[status], status]));
  const read: string[] = [];
  for (const segment of await bar.getByRole("button").all()) {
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

/** The project's Issues list of every status at one width, loaded once: its status bar's tones,
 *  then each row's rings icon. Both only read the page; the icons' capture run reveals parts of
 *  the list for its pictures, so the icons come last. */
async function coreIssues(page: Page, project: string, where: string): Promise<void> {
  await page.goto(`/projects/${project}/issues?${ALL_STATUSES}`);
  await expectBarTones(page, where);
  await expectListIcons(page, where);
}

async function expectGhostPlus(
  page: Page,
  issue: string,
  height: number,
  where: string
): Promise<void> {
  await page.goto(`/issues/${issue}`);
  const opener = page.getByRole("button", { exact: true, name: "Details" });
  await expect(opener).toBeVisible();
  if ((await opener.getAttribute("aria-expanded")) !== "true") await opener.click();
  await expect(opener).toHaveAttribute("aria-expanded", "true");
  const plus = page.getByTestId("issue-details").getByRole("button", { name: "Edit priorities" });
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
  expect.soft(look, `${where}: the priority "+"`).toEqual({
    border: ["0px", "0px", "0px", "0px"],
    height,
    words: "+",
  });
  const ground = await drawnColour(plus, "backgroundColor");
  expect.soft(ground.a, `${where}: the priority "+" has no fill at rest (${said(ground)})`).toBe(0);
  if (height === CONTROL_HEIGHT.coarse) {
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

/** Each open ask's card edge, on its own issue's conversation. */
async function expectAskCards(
  page: Page,
  scene: { asked: Record<string, string>; asks: Record<string, string> },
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
}

/** The answered asks' conversation at one width, loaded once: each record's urgency notch, grey
 *  but for Blocking's words in red, then the design audits of the notches, which mark what they
 *  read and so come last. */
async function settledRecords(
  page: Page,
  scene: { records: Record<string, string>; settled: string },
  where: string
): Promise<void> {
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
  const roots = await auditRoots(page.locator("[data-ask-record] [data-ask-urgency-notch]"));
  await expectDesignAudits(page, roots, "a record's urgency notch", {
    nothingToRead: [...NO_CONTROL, "icons"],
  });
}

/** Every mark, colour and audit read on the conversations, the Inbox and the Issues list of every
 *  status at one width, each page loaded once. These run before the priority "+" opens Details,
 *  which the page keeps for every later load, so each page reads as a fresh load of the context
 *  draws it. */
async function marksAndColours(page: Page, scene: Scene, where: string): Promise<void> {
  await sourceConversation(page, scene, where);
  await coreIssues(page, scene.project, where);
  await inboxRows(page, scene.asks, where);
  await expectAskCards(page, scene, where);
  await settledRecords(page, scene, where);
}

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

/** The new issue page's Details at one width, loaded once: where "Add a priority" stands, then the
 *  design audits of it, which scroll it into view and mark it, and so come last. The new issue
 *  page stays on for every later load of the context (`withIssuePage`), so this runs after every
 *  read of the issue pages `main` draws. */
async function addRow(page: Page, scene: Scene, where: string): Promise<void> {
  await expectAddPriority(page, scene.source, where);
  const add = page
    .getByTestId("desktop-margin-shell")
    .getByRole("button", { name: `Add a priority to ${scene.source}` });
  await expect(add).toBeVisible();
  await add.scrollIntoViewIfNeeded();
  await expectDesignAudits(page, await auditRoots(add), "the new issue page's add row", {
    nothingToRead: ["icons"],
  });
}

async function auditRoots(parts: Locator): Promise<string> {
  await expect(parts.first()).toBeVisible();
  await parts.evaluateAll((elements) => {
    for (const element of elements) element.setAttribute("data-audit-root", "");
  });
  return "[data-audit-root]";
}

interface AuditedSurface {
  readonly name: string;
  readonly nothingToRead: readonly DesignAudit[];
  readonly open: (page: Page, scene: Scene) => Promise<string>;
}

const NO_CONTROL: readonly DesignAudit[] = ["controls", "presses"];

/** The surfaces audited on a load of their own. The references, the Inbox rows and the notches
 *  are audited on the loads of their reads (`marksAndColours`), and the new issue page's add row on
 *  the load of its own read (`addRow`). */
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
];

test('every status mark, colour and surface this pull request draws holds its look and passes the design audits at 1440 and 1024 px, the priority "+" at 1440 and 390 px with a mouse, the design audits fail on their own seeded faults, and the compact popover passes them, draws no choice under Clear and grows a choice whose words wrap', async ({
  page,
  scene,
}) => {
  test.setTimeout(480_000);
  await auditControlsWithMouse(page);
  await popoverWithMouse(page, scene.popover);
  for (const [where, width] of DESKTOP) {
    await page.setViewportSize({ height: 900, width });
    await marksAndColours(page, scene, where);
  }
  await ghostWithMouse(page, scene);
  for (const surface of AUDITED) {
    for (const [, width] of DESKTOP) {
      await page.setViewportSize({ height: 900, width });
      const roots = await surface.open(page, scene);
      await expectDesignAudits(page, roots, surface.name, { nothingToRead: surface.nothingToRead });
    }
  }
  for (const [where, width] of DESKTOP) {
    await page.setViewportSize({ height: 900, width });
    await addRow(page, scene, where);
  }
  await page.setViewportSize({ height: 900, width: 1440 });
  await expectLongChoiceWraps(page, scene.popover.long, 28);
});

test('every status mark, colour and surface this pull request draws holds its look and passes the design audits with a finger at 390 px, the priority "+" at 390 and 1024 px, the design audits read a finger\'s press squares, and the compact popover passes them, draws no choice under Clear, gives the choice above Clear its own presses and grows a choice whose words wrap @phone @phone-only', async ({
  page,
  scene,
}) => {
  test.setTimeout(480_000);
  await auditControlsWithFinger(page);
  await popoverWithFinger(page, scene.popover);
  await marksAndColours(page, scene, "390 px");
  await ghostWithFinger(page, scene);
  await page.setViewportSize({ height: 664, width: 390 });
  for (const surface of AUDITED) {
    const roots = await surface.open(page, scene);
    await expectDesignAudits(page, roots, surface.name, { nothingToRead: surface.nothingToRead });
  }
  await addRow(page, scene, "390 px");
  await expectLongChoiceWraps(page, scene.popover.long, 36);
});
