/** @stack stub
 *  The marks every stream draws (INFRA-6758 t-foundation; Verification c-fixes rows 4, 7 and 8,
 *  and triage fixes 17 and 32), each read at 1440 and 1024 px with a mouse and at 390 px with a
 *  finger: each issue status's rings icon (`components/list/status-glyph.ts`), 16 px square, one
 *  icon for each status, named and with no word beside it, as a reference in a comment draws it
 *  (`refs/RefLink.tsx`) and as the Issues list's Status column draws it in its pill; an issue in
 *  progress, under test, in review or in its retro in the page's yellow; in the Inbox's rows,
 *  priority grey and urgency grey but for Blocking's red; the Issues list's status bar in no
 *  blue; and the issue page's priority "+" a ghost control at the one control height. Each row
 *  reads what the page draws over one fixed answer, so it runs against a recording rather than
 *  against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The Board's
 *  cards draw no status mark of their own: a card stands in its status's column. */
import { expect, type Locator, type Page } from "@playwright/test";

import { createAsk, createComment, createIssue, createProject, patchIssue } from "./api";
import { CONTROL_HEIGHT } from "./design-audits";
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

/** One issue in each status, a comment that names each of them, and in the Inbox one ask of
 *  each urgency on issues of P0 to P3. */
const test = stubbed(async () => {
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
  }
  return {
    asks,
    project: "CORE",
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
  property: "backgroundColor" | "color"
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
  for (const row of await rows.all()) {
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

for (const [where, width] of DESKTOP) {
  test(`a reference in a comment and the Issues list draw each status's own rings icon, 16 px square, named and with no word, at ${where} @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await expectReferenceIcons(page, scene, where);
    await expectListIcons(page, where);
  });
}

test("a reference in a comment and the Issues list draw each status's own rings icon, 16 px square, named and with no word, with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await expectReferenceIcons(page, scene, "390 px");
  await expectListIcons(page, "390 px");
});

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

for (const [where, width] of DESKTOP) {
  test(`an issue in progress, under test, in review or in its retro draws its mark in yellow at ${where} @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await expectYellowWork(page, scene, where);
  });
}

test("an issue in progress, under test, in review or in its retro draws its mark in yellow with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await expectYellowWork(page, scene, "390 px");
});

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

for (const [where, width] of DESKTOP) {
  test(`the Inbox draws every priority grey, and urgency grey but for Blocking's red, at ${where} @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await expectInboxGrey(page, scene.asks, where);
  });
}

test("the Inbox draws every priority grey, and urgency grey but for Blocking's red, with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await expectInboxGrey(page, scene.asks, "390 px");
});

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

for (const [where, width] of DESKTOP) {
  test(`the Issues list's status bar draws no blue: grey before the work, yellow while it moves, green once done, at ${where} @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await expectBarTones(page, scene.project, where);
  });
}

test("the Issues list's status bar draws no blue: grey before the work, yellow while it moves, green once done, with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await expectBarTones(page, scene.project, "390 px");
});

// Triage fix 17 on the part this pull request owns: the issue page's priority "+" in Details
// (`features/priorities/IssuePriorityLine.tsx`) is a ghost control at the design language's one
// control height, which the pointer sets and not the window's width - 28 px with a mouse, in a
// narrow window too, and 36 px with a finger, on a wide screen too - with no border and no fill
// at rest, where `main` drew an outlined 22 px square among ghost controls.
async function expectGhostPlus(
  page: Page,
  issue: string,
  height: number,
  where: string
): Promise<void> {
  await page.goto(`/issues/${issue}`);
  // Details keeps the reader's last choice in this browser (`issue.details`), so the row opens it
  // only where it is closed, once the header draws it.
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
}

test(`the issue page's priority "+" is a ghost control of the one control height with a mouse at 1440 and 390 px @pr`, async ({
  page,
  scene,
}) => {
  for (const width of [1440, 390]) {
    await page.setViewportSize({ height: 900, width });
    await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.fine, `${width} px with a mouse`);
  }
});

test(`the issue page's priority "+" is a ghost control of the one control height with a finger at 390 and 1024 px @phone @phone-only @pr`, async ({
  page,
  scene,
}) => {
  await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.coarse, "390 px with a finger");
  await page.setViewportSize({ height: 768, width: 1024 });
  await expectGhostPlus(page, scene.source, CONTROL_HEIGHT.coarse, "1024 px with a finger");
});
