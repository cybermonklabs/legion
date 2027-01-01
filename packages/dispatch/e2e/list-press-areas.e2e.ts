/** @stack real an issue's labels, components, links and priorities, and the agents listed, are the
 *  server's own rows */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { boxSession, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createPriority,
  createProject,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { asSession } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, issuePage, marginShell, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { SELECTORS, threadsPath, threadsView } from "./issue-page-threads";
import { expectView, viewPanel } from "./issue-views";
import { besideTouchTest } from "./mouse-beside-touch";
import { readPresses, TOUCH_PRESS } from "./press-areas";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const TWELVE = Array.from({ length: 12 }, (_unused, index) => index);
const MORE = "button[data-layout-more], [data-layout-more] > button";
const TOGGLE = "[data-list-group-toggle]";
const PINNED_CELL = "[data-issue-row] > td.sticky";
const LEFT_BESIDE_THE_PINNED = { height: 44, width: 46 };
const WIDTHS = [390, 1280];
const CHILD_TITLE =
  "A child whose title is so long that on a wide screen it stands right over the button that shows its other links";

function rolesWithTheirMoreAt(length: number): string[] {
  const long = "a-role-whose-name-takes-half-a-line-of-the-row-of-its-agent".slice(0, 56);
  return TWELVE.map((role) => {
    const name = role < 8 ? long : "r".repeat(role === 8 ? 1 : length);
    return `${name}-${role}`;
  });
}

async function seed() {
  await createProject({ key: "CORE", name: "Core" });
  const full = await createIssue({ project: "CORE", title: "Twelve of everything" });
  const ids = TWELVE.map((index) => (index === 0 ? "a" : `part-${index}`));
  const files = Object.fromEntries(ids.map((id) => [`${id}.md`, `---\ntitle: ${id}\n---\nA.\n`]));
  await seedFakeGithub({ "legion/arch": { contents: "read", files, installation_id: 101 } });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  await syncArchitectureSource("CORE", "legion/arch");
  const pulls = (from: number, repo = "acme/w") =>
    TWELVE.map((index) => ({
      kind: "github_pr" as const,
      url: `https://github.com/${repo}/pull/${from + index}`,
    }));
  await patchIssue(full.key, {
    components: { ids, mode: "explicit" },
    external_links: [
      ...pulls(1),
      ...TWELVE.map((index) => ({
        kind: "url" as const,
        url: `https://docs.example.com/${index}`,
      })),
    ],
    labels: "a b ui api frontend c docs d e long-label-name-here f g".split(" "),
  });
  const advances: string[] = [];
  for (const index of TWELVE) {
    const { id } = await createPriority({
      owner: "alice",
      title: index === 0 ? "P" : `P ${index}`,
    });
    advances.push(id);
    await patchIssue(full.key, { advances });
  }
  const child = await createIssue({ parent: full.key, project: "CORE", title: CHILD_TITLE });
  await patchIssue(child.key, { external_links: pulls(1, "a/b") });
  for (const title of ["First in the queue", "Second in the queue", "Third in the queue"]) {
    const queued = await createIssue({ project: "CORE", title });
    await patchIssue(queued.key, { labels: ["legion"], status: "todo" });
  }
  await setLiveSessions(
    TWELVE.map((index) =>
      boxSession(`e2e-press-${index}`, index === 0 ? "A" : `Agent ${index + 1}`, {
        last_seen: Date.now() - 5_000,
        roles: index < 4 ? rolesWithTheirMoreAt(14 + index * 3) : [],
      })
    )
  );
  return full.key;
}

interface Place {
  readonly name: string;
  readonly path: string;
  readonly pinnedBesideIt?: boolean;
  readonly prepare?: (page: Page) => Promise<unknown>;
  readonly shows: readonly string[];
  readonly standsUnder?: string;
  readonly within?: string;
}

function placesOf(key: string): readonly Place[] {
  const details = ["labels", "priorities", "components", "pull requests", "links"];
  return [
    {
      name: "an issue's Details",
      path: `/issues/${key}`,
      prepare: openIssueDetails,
      shows: details,
    },
    {
      name: "an issue's child row",
      path: `/issues/${key}/children`,
      shows: ["links"],
      standsUnder: "main li a",
      within: "main li",
    },
    {
      name: "a list row",
      path: "/projects/CORE/issues?nofilter=1",
      pinnedBesideIt: true,
      shows: ["labels"],
    },
    {
      name: "a Board card",
      path: "/projects/CORE/issues?nofilter=1",
      prepare: (page) => page.getByRole("button", { exact: true, name: "Board" }).tap(),
      shows: ["labels"],
      within: "article",
    },
    {
      name: "the roles of four agents",
      path: "/agents",
      shows: ["roles", "roles", "roles", "roles"],
      within: "article",
    },
    {
      name: "the broadcast's agents",
      path: "/agents",
      prepare: (page) => page.getByRole("checkbox", { name: "Select all matching agents" }).click(),
      shows: ["agents"],
      within: '[aria-label="Broadcast"]',
    },
  ];
}

async function expectClear(controls: Locator, count: number, where: string, cover?: string) {
  await expect(controls, `the controls of ${where}`).toHaveCount(count);
  const least = {
    ...(cover === undefined ? TOUCH_PRESS : LEFT_BESIDE_THE_PINNED),
    acceptMinimum: true as const,
  };
  const read = await readPresses(controls, { cover, least });
  expect(
    read.map(({ name }) => name),
    `the controls read in ${where}`
  ).toHaveLength(count);
  for (const { face, faults, free, name, press } of read) {
    const size = `"${name}" is ${face.width}x${face.height} px in ${where}`;
    expect
      .soft(Math.min(press.height, press.width), `the press of ${size}`)
      .toBeGreaterThanOrEqual(44);
    expect.soft(faults, `what the press of ${size} lies over`).toEqual([]);
    const hit = `a finger hits "${name}" on ${free.width}x${free.height} px in ${where}`;
    expect.soft(free.width, hit).toBeGreaterThanOrEqual(least.width);
    expect.soft(free.height, hit).toBeGreaterThanOrEqual(least.height);
  }
}

async function expectDrawnChipsAmidTheirPress(links: Locator, where: string): Promise<void> {
  const read = await links.evaluateAll((all) =>
    all.map((link) => {
      link.scrollIntoView({ behavior: "instant", block: "center" });
      const drawn = link.firstElementChild?.getBoundingClientRect() ?? new DOMRect();
      const middle = { x: drawn.left + drawn.width / 2, y: drawn.top + drawn.height / 2 };
      const reach = (across: number, down: number) => {
        let px = 0;
        const hit = () =>
          document.elementFromPoint(middle.x + across * (px + 1), middle.y + down * (px + 1));
        while (px < 44 && link.contains(hit())) px += 1;
        return px;
      };
      const next = link.nextElementSibling;
      const chip = next?.matches("a") ? next.firstElementChild?.getBoundingClientRect() : undefined;
      const beside = chip !== undefined && Math.abs(chip.top - drawn.top) < 1;
      return {
        gap: beside ? Math.round(chip.left - drawn.right) : 24,
        name: link.textContent,
        sides: [reach(-1, 0), reach(1, 0), reach(0, -1), reach(0, 1)],
      };
    })
  );
  for (const { gap, name, sides } of read) {
    const from = `the press from the middle of the drawn ${name}: left, right, up, down, ${where}`;
    for (const side of sides) {
      expect.soft(Math.abs(side - 22), `${from}: ${sides}`).toBeLessThanOrEqual(1);
    }
    expect.soft(gap, `the space between the drawn ${name} and the next, ${where}`).toBe(24);
  }
}

async function showOnlyKeys(page: Page): Promise<void> {
  await page.getByRole("button", { exact: true, name: "Columns" }).click();
  const shown = page
    .getByRole("dialog", { name: "Columns" })
    .getByRole("checkbox", { checked: true });
  for (let left = await shown.count(); left > 0; left -= 1) {
    await shown.first().click();
    await expect(shown).toHaveCount(left - 1);
  }
  await page.keyboard.press("Escape");
}

async function byTouch(
  browser: Browser,
  width: number,
  read: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width },
  });
  try {
    const page = await context.newPage();
    const name = test.info().title;
    const checkMinimum = name.startsWith("by touch, the fold toggle of each group heading") ||
      name.startsWith('by touch, "+N", "Show fewer" and "Start next"');
    if (checkMinimum && width === 390) {
      const probe = await context.newPage();
      try {
        await probe.setContent(`
          <button type="button" aria-label="Planted press"
            style="position:fixed;left:80px;top:80px;width:44px;height:44px;border:0;padding:0">
          </button>`);
        const press = probe.getByRole("button", { name: "Planted press", exact: true });
        await expectClear(press, 1, "the unobstructed planted press");
        await probe.evaluate(() => {
          const blocker = document.createElement("div");
          blocker.style.cssText =
            "position:fixed;left:92.5px;top:93.5px;width:1px;height:1px;background:black;z-index:1";
          document.body.append(blocker);
          if (document.elementFromPoint(93, 94) !== blocker) {
            throw new Error("the 1 px press plant did not intercept its expected lattice point");
          }
        });
        await expectClear(press, 1, "the press with the occluder at 92.5×93.5 px");
      } finally {
        await probe.close();
      }
    }
    await read(page);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): an issue with twelve of each part and twelve agents, read on seven pages at two widths.
test(`by touch, "+N", "Show fewer" and "Start next" take a 44 px press that covers no words and meets no other control`, async ({
  browser,
}) => {
  const key = await seed();
  const startNext = (page: Page) => page.getByRole("button", { exact: true, name: "Start next" });
  for (const width of WIDTHS) {
    await byTouch(browser, width, async (page) => {
      await page.goto("/projects/CORE/issues?nofilter=1");
      await expectClear(
        startNext(page),
        2,
        `the queued rows at ${width} px`,
        width === 390 ? PINNED_CELL : undefined
      );
      for (const held of await startNext(page).locator("..").all()) {
        await expect(held, "a finger cannot hover, so the button shows").toHaveCSS("opacity", "1");
      }

      for (const place of placesOf(key)) {
        const where = `${place.name} at ${width} px`;
        await page.goto(place.path);
        await place.prepare?.(page);
        const more = page
          .locator(place.within ?? "body")
          .locator(MORE)
          .filter({ visible: true });
        await expectClear(more, place.shows.length, `${where}, closed`);
        if (width === 1280 && place.standsUnder !== undefined) {
          const title = page.locator(place.standsUnder).first();
          await page.setViewportSize({ height: 900, width: 1920 });
          await expect(async () => {
            const [over, button] = [await title.boundingBox(), await more.boundingBox()];
            if (over === null || button === null) throw new Error(`${where}: no box`);
            expect(over.x + over.width, "the title ends beside the button").toBeGreaterThan(
              button.x
            );
            expect(button.y - over.y - over.height, "a line stands between them").toBeLessThan(16);
          }).toPass({ timeout: 5_000 });
          await expectClear(more, place.shows.length, `${place.name} at 1920 px, closed`);
          await page.setViewportSize({ height: 900, width });
        }
        if (width === 1280 && place.shows.includes("roles")) {
          const above = await page.locator("[data-agent-row]").evaluateAll(
            (rows) =>
              rows.filter((row) => {
                const [more, pin] = ["[data-layout-more]", "[data-agent-pin] button"].map((part) =>
                  row.querySelector(part)?.getBoundingClientRect()
                );
                if (more === undefined || pin === undefined) return false;
                return more.bottom <= pin.top && more.left < pin.right && pin.left < more.right;
              }).length
          );
          expect(above, 'agents whose "+N" stands right over their Pin').toBeGreaterThan(0);
        }
        for (const label of place.shows) {
          await more
            .and(page.getByRole("button", { name: `show all 12 ${label}` }))
            .first()
            .tap();
        }
        await expect(more.and(page.locator("[aria-expanded=true]"))).toHaveCount(
          place.shows.length
        );
        await expectClear(
          more,
          place.shows.length,
          `${where}, opened`,
          width === 390 && place.pinnedBesideIt ? PINNED_CELL : undefined
        );
      }
    });
  }

  await byTouch(browser, 1280, async (page) => {
    await page.goto("/projects/CORE/issues?nofilter=1");
    await showOnlyKeys(page);
    await expectClear(startNext(page), 2, "two queued rows of a list with only its keys");
  });
});

for (const width of WIDTHS) {
  // SLOW(>=2s): a sign-in on a touch screen and a load of the page with Details open.
  test(`by touch at ${width} px, Edit priorities on the issue page takes a 44 px press that covers no words and meets no other control`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: "It advances a priority" });
    const { id } = await createPriority({ owner: "alice", title: "The first priority" });
    await patchIssue(key, { advances: [id] });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await gotoIssue(page, presetPath(key, "conversation"));
      await openDetails(page);
      const details = marginShell(page);
      await expect(details.getByRole("link", { name: /The first priority/ })).toBeVisible();
      await expectClear(
        details.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_priorities }),
        1,
        "the page's Details"
      );
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): twelve priorities are seeded, and an issue's Details are opened at three widths.
test("by touch, each priority's chip in an issue's Details stands in the middle of a 44 px press that meets no other control, with three of them and with twelve", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const few = await createIssue({ project: "CORE", title: "It advances three priorities" });
  const many = await createIssue({ project: "CORE", title: "It advances twelve priorities" });
  const advances: string[] = [];
  for (const index of TWELVE) {
    advances.push((await createPriority({ owner: "alice", title: `P ${index}` })).id);
    await patchIssue(many.key, { advances });
    if (index <= 2) await patchIssue(few.key, { advances });
  }
  for (const width of [390, 800, 1280]) {
    await byTouch(browser, width, async (page) => {
      for (const { chips, controls, key } of [
        { chips: 3, controls: 4, key: few.key },
        { chips: 10, controls: 12, key: many.key },
      ]) {
        await page.goto(`/issues/${key}`);
        await openIssueDetails(page);
        const line = page.getByTestId("issue-advances");
        await expect(line.getByRole("link")).toHaveCount(chips);
        const where = `the ${chips} chips of an issue at ${width} px`;
        await expectClear(line.locator("a, button"), controls, where);
        await expectDrawnChipsAmidTheirPress(line.getByRole("link"), where);
      }
    });
  }
});

const CHOICE_HEIGHTS = [
  [1440, 28],
  [1280, 28],
  [800, 28],
  [390, 36],
] as const;

async function expectRow(
  chips: Locator,
  count: number,
  height: number,
  where: string
): Promise<void> {
  await expect(chips, `the controls of ${where}`).toHaveCount(count);
  const heights = await chips.evaluateAll((all) =>
    all.map((chip) => Math.round(chip.getBoundingClientRect().height))
  );
  expect.soft(heights, `the heights of ${where}`).toEqual(heights.map(() => height));
  await expectClear(chips, count, where);
}

async function linesOf(chips: Locator): Promise<number> {
  const tops = await chips.evaluateAll((all) =>
    all.map((chip) => Math.round(chip.getBoundingClientRect().top))
  );
  return new Set(tops).size;
}

for (const [width, height] of CHOICE_HEIGHTS) {
  // SLOW(>=2s): a sign-in on a touch screen, and the conversation and the spec of an issue.
  test(`by touch at ${width} px, each tab of an issue takes its own 44 px press, the document's tools on the Spec tab alone`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({
      project: "CORE",
      spec: "The log keeps each write.",
      title: "It has a conversation",
    });
    await byTouch(browser, width, async (page) => {
      const tabs = page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab");
      for (const [view, address] of [
        ["Conversation", "conversation"],
        ["Spec", "spec"],
      ] as const) {
        await page.goto(`/issues/${key}/${address}`);
        await expectView(page, view);
        const where = `${view} at ${width} px`;
        const tools = viewPanel(page, view).getByRole("button", { name: "Copy link to block" });
        await expect(tools, `the document's tools with ${where}`).toHaveCount(
          view === "Spec" ? 1 : 0
        );
        await expectClear(tabs, await tabs.count(), `the tabs, ${where}`);
      }
    });
  });

  if (width >= 1280) continue;
  // SLOW(>=2s): a sign-in on a touch screen and a load of the issue page's threads.
  test(`by touch at ${width} px, the choices above the threads are ${height} px high on one line and each takes a 44 px press`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: "It has a thread" });
    await createComment(key, { body: "Where does a write go first?" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await page.goto(threadsPath(key));
      await expect(issuePage(page)).toHaveCount(1);
      const choices = threadsView(page).locator(SELECTORS.choices).getByRole("button");
      await expect(choices.and(page.locator("[aria-pressed=true]"))).toHaveText("All");
      await expect(threadsView(page).locator(SELECTORS.row)).toHaveCount(1);
      await expectRow(choices, 4, height, `the choices at ${width} px`);
      expect(await linesOf(choices), `the lines of the choices at ${width} px`).toBe(1);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): twelve priorities are seeded, a browser of its own starts, and an issue is read closed and opened.
besideTouchTest(
  `with a mouse beside touch at 1024 px, "+N", "Show fewer" and Edit priorities in an issue's Details take a 44 px press that meets no other control`,
  async ({ besideTouch }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: "It advances twelve priorities" });
    const advances: string[] = [];
    for (const index of TWELVE) {
      advances.push((await createPriority({ owner: "alice", title: `P ${index}` })).id);
      await patchIssue(key, { advances });
    }
    const context = await asUser(besideTouch, "alice", { viewport: { height: 900, width: 1024 } });
    try {
      const page = await context.newPage();
      await page.goto(`/issues/${key}`);
      await openIssueDetails(page);
      const buttons = page.getByTestId("issue-advances").getByRole("button");
      await expectClear(buttons, 2, "the priorities of an issue at 1024 px, closed");
      await buttons.and(page.locator(MORE)).click();
      await expectClear(buttons, 2, "the priorities of an issue at 1024 px, opened");
    } finally {
      await context.close();
    }
  }
);

const LONG_AUTHOR =
  "An agent with a name as long as a whole line of a wide list, so that the parts that come after its name stand on another line";

async function seedGroups() {
  await createProject({ key: "CORE", name: "Core" });
  const author = boxSession("e2e-press-author", LONG_AUTHOR);
  await setLiveSessions([author]);
  for (const status of ["todo", "in_progress", "testing"] as const) {
    const made = await createIssue({ project: "CORE", title: status }, asSession(author));
    await patchIssue(made.key, { status });
  }
  const own = await createIssue({ project: "CORE", title: "An issue of a person" });
  await createAsk(own.key, { question: "Is this the first band?" });
  for (const key of ["LAB", "OPS"]) {
    await createProject({ key, name: `Project ${key}` });
    const issue = await createIssue({ project: key, title: `An issue of ${key}` });
    await createAsk(issue.key, { question: `Is this the band of ${key}?` });
  }
  for (const owner of ["alice", "bob"]) await createPriority({ owner, title: `P of ${owner}` });
}

// SLOW(>=2s): three projects and their issues are seeded, and four grouped lists drawn twice.
test("by touch, the fold toggle of each group heading takes a 44 px press that covers no words and meets no other control, open and folded", async ({
  browser,
}) => {
  await seedGroups();
  for (const width of WIDTHS) {
    await byTouch(browser, width, async (page) => {
      const headings = page.locator(TOGGLE).filter({ visible: true });
      for (const { count, name, path } of [
        {
          count: width === 1280 ? 3 : 2,
          name: "the Inbox by project",
          path: "/?assignee=everyone&group=project",
        },
        {
          count: 4,
          name: "the List by status",
          path: "/projects/CORE/issues?group=status&nofilter=1",
        },
        {
          count: 2,
          name: "the List by author",
          path: "/projects/CORE/issues?group=author&nofilter=1",
        },
        { count: 2, name: "Priorities by owner", path: "/priorities?p.group=owner" },
      ]) {
        const where = `${name} at ${width} px`;
        await page.goto(path);
        await expect(headings, `the headings of ${where}`).toHaveCount(count);
        if (name === "the List by author") {
          const lines = await page
            .locator("tr[data-hand-off-container] td > div")
            .filter({ has: page.getByRole("button", { name: LONG_AUTHOR }) })
            .evaluate(
              (line) =>
                new Set([...line.children].map((part) => part.getBoundingClientRect().top)).size
            );
          expect(lines, "the long author's heading takes more than one line").toBeGreaterThan(1);
        }
        await expectClear(headings, count, `${where}, open`);
        const open = headings.and(page.locator("[aria-expanded=true]"));
        for (let left = count; left > 0; left -= 1) {
          await open.first().tap();
          await expect(open).toHaveCount(left - 1);
        }
        await expectClear(headings, count, `${where}, folded`);
      }
    });
  }
});
