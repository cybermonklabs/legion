/** @stack real a row's status follows a change that the server tells an open Inbox */
import { setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  dismissInbox,
  getIssue,
  patchIssue,
  requestApproval,
  reviewArtifact,
  withOpenedAsk,
} from "./api";
import { setDefaultFont } from "./default-font";
import { inboxList, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { readPresses } from "./press-areas";
import { expectClear, expectReadable, rowGround, themeGround } from "./row-grounds";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

interface Seeded {
  readonly ask: string;
  readonly askIssue: string;
  readonly thread: string;
  readonly threadIssue: string;
  readonly unowned: readonly string[];
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asked = await createIssue({
    priority: 1,
    project: "CORE",
    title: "Replay the corrected mirror checkpoint before the maintenance window",
  });
  const replied = await createIssue({
    priority: 2,
    project: "CORE",
    title: "Restore the delayed billing export once every archive has been copied",
  });
  await patchIssue(asked.key, { status: "in_progress" });
  const ask = await createAsk(
    asked.key,
    { question: "Which checkpoint should we keep?", urgency: "high" },
    asSession()
  );
  const thread = await seedCommentThread(replied.key, "Is the mirror current?", "It is.");
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart it.\n",
    name: "Runbook",
  });
  const documentAsk = await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    asSession()
  );
  const message = await seedAgentThread({ body: "Check the runbook.", replies: ["Checked."] });
  return {
    ask: ask.id,
    askIssue: asked.key,
    thread: replyRowId(thread),
    threadIssue: replied.key,
    unowned: [documentAsk.id, agentRowId(message)],
  };
}

function row(page: Page, id: string): Locator {
  return inboxList(page).locator(`[data-inbox-row="${id}"]`);
}

async function expectStatus(
  page: Page,
  id: string,
  issue: string,
  status: string,
  words: string
): Promise<void> {
  expect((await getIssue(issue)).status).toBe(status);
  const mark = row(page, id).locator("[data-inbox-row-status]");
  await expect(mark.locator("[data-status-glyph]")).toHaveAttribute("data-status-glyph", status);
  await expect(mark).toHaveText(`Status: ${words}`);
}

async function expectRoom(item: Locator, what: string, titleRems: number): Promise<void> {
  await expect(item.locator("[data-inbox-row-status]"), what).toBeVisible();
  const read = await item.evaluate((element, least) => {
    const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
    const part = (selector: string): HTMLElement => {
      const found = element.querySelector<HTMLElement>(selector);
      if (found === null) throw new Error(`the row draws no ${selector}`);
      return found;
    };
    const words = document.createRange();
    words.selectNodeContents(part("[data-inbox-row-context] a > span"));
    const key = words.getBoundingClientRect();
    const edge = element.getBoundingClientRect().right;
    const drawn = [...element.querySelectorAll<HTMLElement>("button, time, [data-status-glyph]")];
    const nameOf = (node: HTMLElement): string =>
      node.getAttribute("aria-label") ?? node.textContent ?? node.tagName;
    const cut = [
      ["the row's first words", part("[data-inbox-row-head] .truncate")],
      ["the issue's title", part("[data-inbox-row-context] a > .truncate")],
    ] as const;
    return {
      cut: cut
        .filter(([, node]) => node.scrollWidth > node.clientWidth && node.clientWidth < least * rem)
        .map(([name, node]) => `${name} keeps ${node.clientWidth / rem} rem`),
      outside: [...drawn, part("[data-inbox-row-context] a > span")]
        .filter((node) => node.getBoundingClientRect().right > edge + 0.5)
        .map(nameOf),
      overKey: drawn
        .filter((node) => {
          const box = node.getBoundingClientRect();
          return (
            box.left < key.right - 0.5 &&
            box.right > key.left + 0.5 &&
            box.top < key.bottom - 0.5 &&
            box.bottom > key.top + 0.5
          );
        })
        .map(nameOf),
    };
  }, titleRems);
  expect.soft(read, what).toEqual({ cut: [], outside: [], overKey: [] });
  const [select] = await readPresses(item.locator("label:has([data-inbox-mark])"));
  expect(select, `${what}: its Select`).toBeDefined();
  const covered = select?.faults.filter((fault) => fault.startsWith("covers "));
  expect.soft(covered, `${what}: the words under the press of Select`).toEqual([]);
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): seed four kinds of row, then change two issues while the Inbox is open.
  test(`at ${width} px a row of the Inbox draws its issue's status, follows its change and reads nothing for it${width < 1024 ? " @phone" : ""}`, async ({
    page,
  }) => {
    const seeded = await seed();
    const issueReads: string[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (/^\/api\/v1\/issues\/CORE-\d+$/.test(pathname)) issueReads.push(pathname);
    });
    await holdReadMarks(page);
    await page.setViewportSize({ height: 900, width });
    await page.goto("/");

    await expectStatus(page, seeded.ask, seeded.askIssue, "in_progress", "In progress");
    await expectStatus(page, seeded.thread, seeded.threadIssue, "triage", "Triage");
    for (const id of seeded.unowned) {
      await expect(row(page, id)).toBeVisible();
      await expect(row(page, id).locator("[data-status-glyph]")).toHaveCount(0);
    }

    await patchIssue(seeded.askIssue, { status: "testing" });
    await patchIssue(seeded.threadIssue, { status: "in_progress" });
    await expectStatus(page, seeded.ask, seeded.askIssue, "testing", "Testing");
    await expectStatus(page, seeded.thread, seeded.threadIssue, "in_progress", "In progress");

    expect(issueReads).toEqual([]);
    await page.evaluate((key) => fetch(`/api/v1/issues/${key}`), seeded.askIssue);
    await expect.poll(() => issueReads).toEqual([`/api/v1/issues/${seeded.askIssue}`]);
  });
}

// SLOW(>=2s): load the Inbox once and measure its rows at four widths and two font sizes.
test("the status keeps each row's height and its one line, between the priority and the issue's key", async ({
  page,
}) => {
  const seeded = await seed();
  await holdReadMarks(page);
  await page.goto("/");
  for (const font of [16, 32]) {
    for (const width of [1440, 1024, 800, 390]) {
      await page.setViewportSize({ height: 900, width });
      await page.evaluate((size) => {
        document.documentElement.style.fontSize = `${size}px`;
      }, font);
      for (const [what, id] of [
        ["the question", seeded.ask],
        ["the thread", seeded.thread],
      ] as const) {
        const at = `${what} at ${width} px with a ${font} px font`;
        await expect(row(page, id).locator("[data-inbox-row-status]"), at).toBeVisible();
        const { besidePriority, ...drawn } = await row(page, id).evaluate((element) => {
          const part = (selector: string): HTMLElement => {
            const found = element.querySelector<HTMLElement>(
              `[data-inbox-row-context] ${selector}`
            );
            if (found === null) throw new Error(`the row draws no ${selector}`);
            return found;
          };
          const middleOf = (at: DOMRect): number => at.top + at.height / 2;
          const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
          const status = part("[data-inbox-row-status]");
          const box = status.getBoundingClientRect();
          const glyph = part("[data-status-glyph]").getBoundingClientRect();
          const priority = part("[data-inbox-priority]").getBoundingClientRect();
          const key = part("a > span").getBoundingClientRect();
          const height = element.getBoundingClientRect().height;
          status.style.display = "none";
          const without = element.getBoundingClientRect().height;
          status.style.display = "";
          return {
            added: height - without,
            toKey: Math.round(((key.left - box.right) * 16) / rem),
            offKeyMiddle: Math.round(middleOf(glyph) - middleOf(key)),
            besidePriority: box.left >= priority.right && middleOf(box) < priority.bottom,
          };
        });
        expect.soft(drawn, at).toEqual({
          added: 0,
          toKey: 4,
          offKeyMiddle: 0,
        });
        if (font === 16) expect.soft(besidePriority, `${at}, beside the priority`).toBe(true);
      }
    }
  }
});

// SLOW(>=2s): an answered question, its thread dismissed, and one load of Done.
test("in Done the status of an answered question stands directly before the issue's key, after how it was answered", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 1, project: "CORE", title: "Mirror rollout" });
  await patchIssue(issue.key, { status: "testing" });
  const ask = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const { dismissed } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: issue.key,
  });
  expect(dismissed).toBe(1);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?show=done");
  const id = replyRowId(ask);
  await expectStatus(page, id, issue.key, "testing", "Testing");
  const drawn = await row(page, id).evaluate((element) =>
    ["[data-done-handled]", "[data-inbox-row-status]", "a > span"].map((selector) => {
      const found = element.querySelector(`[data-inbox-row-context] ${selector}`);
      if (found === null) throw new Error(`the row draws no ${selector}`);
      const { left, right } = found.getBoundingClientRect();
      return { left, right };
    })
  );
  const [handled, status, key] = drawn;
  expect(Math.round((status?.left ?? 0) - (handled?.right ?? 0)), "after Answered").toBe(8);
  expect(Math.round((key?.left ?? 0) - (status?.right ?? 0)), "before the key").toBe(4);
});

// SLOW(>=2s): one load of the Inbox on a touch screen.
test("on a phone the copy button's 44 px press lies over neither the issue's cut title nor Dismiss", async ({
  browser,
}) => {
  const seeded = await seed();
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await context.newPage();
    await page.goto("/");
    const copy = row(page, seeded.thread)
      .locator("[data-inbox-row-actions]")
      .getByRole("button", { name: /^Copy/ });
    await expect(copy).toBeVisible();
    const [read] = await readPresses(copy);
    expect(read?.press).toEqual({ height: 44, width: 44 });
    expect(read?.faults.filter((fault) => /^(?:covers|meets) /.test(fault))).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): load the Inbox in light and in dark, and open and point at each kind of row.
test("the Inbox row under the mouse is grey and the open one is light blue, and every word on both can be read", async ({
  page,
}) => {
  const seeded = await seed();
  await holdReadMarks(page);
  await page.setViewportSize({ height: 900, width: 1440 });
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await page.goto("/");
    await selectRow(page, seeded.ask);
    const grey = await themeGround(page, "--color-surface-muted");
    const blue = await themeGround(page, "--color-callout-info");
    expect(grey, `${colorScheme}: two grounds`).not.toBe(blue);
    await page.mouse.move(0, 0);
    expect(await rowGround(row(page, seeded.ask)), `${colorScheme}: the open row`).toBe(blue);
    for (const id of [seeded.thread, ...seeded.unowned]) {
      const other = row(page, id);
      await expectClear(other, `${colorScheme}: ${id} at rest`);
      await other.hover({ position: { x: 4, y: 4 } });
      expect(await rowGround(other), `${colorScheme}: ${id} under the mouse`).toBe(grey);
      await expectReadable(other, `under the mouse in ${colorScheme}, ${id}`);
    }
    await row(page, seeded.ask).hover({ position: { x: 4, y: 4 } });
    expect(
      await rowGround(row(page, seeded.ask)),
      `${colorScheme}: the open row under the mouse`
    ).toBe(blue);
    for (const id of [seeded.ask, seeded.thread, ...seeded.unowned]) {
      await row(page, id).locator('time[data-list-part="age"]').first().click();
      await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
      await page.mouse.move(0, 0);
      expect(await rowGround(row(page, id)), `${colorScheme}: ${id} open`).toBe(blue);
      await expectReadable(row(page, id), `open in ${colorScheme}, ${id}`);
    }
  }
});

// SLOW(>=2s): one load of the Inbox on a touch screen wide enough for the reading column.
test("by touch an Inbox row takes no grey, and the open one is light blue", async ({ browser }) => {
  const seeded = await seed();
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    isMobile: true,
    viewport: { height: 900, width: 1440 },
  });
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const [open, pointed] = [row(page, seeded.ask), row(page, seeded.thread)];
    await open.locator('time[data-list-part="age"]').first().tap();
    await expect(open).toHaveAttribute("data-inbox-selected", "true");
    expect(await rowGround(open), "the open row").toBe(
      await themeGround(page, "--color-callout-info")
    );
    await expect
      .poll(
        async () => {
          await pointed.hover({ position: { x: 4, y: 4 } });
          return pointed.evaluate((element) => ({
            ground: getComputedStyle(element).backgroundColor,
            pointed: element.matches(":hover"),
          }));
        },
        { message: "a row that is pointed at on a touch screen" }
      )
      .toEqual({ ground: "rgba(0, 0, 0, 0)", pointed: true });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seed the Inbox and load it once on a touch screen with large text.
test("on a phone with 32 px text nothing lies over a row's issue key or runs out of the row, Select takes no press on its words, and its first words and its issue's title can be read", async ({
  browser,
}) => {
  const seeded = await seed();
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await setDefaultFont(page, 32);
    for (const [width, titleRems] of [
      [390, 6],
      [280, 3],
    ] as const) {
      await page.setViewportSize({ height: 844, width });
      await expectRoom(row(page, seeded.ask), `the question at ${width} px`, titleRems);
      await expectRoom(row(page, seeded.thread), `the thread at ${width} px`, titleRems);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an approval asked for and sent back, then one load of Done with large text.
test("in Done with 32 px text a request answered by Changes requested keeps its issue key in the row, and its words and its issue's title can be read", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    priority: 1,
    project: "CORE",
    spec: "# Replay\n\nReplay the mirror checkpoint.\n",
    title: "Replay the corrected mirror checkpoint before the maintenance window",
  });
  const spec = issue.primary_artifact_id ?? "";
  const { ask } = withOpenedAsk(await requestApproval(spec, {}, asSession()));
  await createComment(issue.key, { ask_id: ask.id, body: "How do we roll back?" });
  await createComment(issue.key, { ask_id: ask.id, body: "From the mirror." }, asSession());
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: issue.key });
  await reviewArtifact(
    spec,
    { reason: "Name the rollback path.", state: "changes_requested" },
    { login: "alice" }
  );
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto("/?show=done");
  await setDefaultFont(page, 32);
  const item = inboxList(page).locator("[data-inbox-row]").filter({ hasText: issue.key });
  await expect(item.locator("[data-done-handled]")).toHaveText("Changes requested");
  await expectRoom(item, "the request in Done", 3);
});
