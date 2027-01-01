/** @stack real a pick by key writes the issue's priority, and a card that it moves to another lane
 *  keeps the focus on its control */
import { createIssue, createProject, getIssue } from "./api";
import { listOf, listTrigger } from "./filters";
import { untilRoutesSeeRequests } from "./held-press";
import { openIssue } from "./keyboard-issue";
import { sql } from "./psql";
import { holdReads } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

function issueWrites(page: Page, key: string): unknown[] {
  const writes: unknown[] = [];
  page.on("request", (request) => {
    if (request.method() === "PATCH" && new URL(request.url()).pathname.endsWith(`/issues/${key}`))
      writes.push(request.postDataJSON());
  });
  return writes;
}

async function openMenu(trigger: Locator): Promise<{ box: Locator; list: Locator }> {
  await trigger.click();
  const list = listOf(trigger);
  const box = list.getByRole("combobox");
  await expect(box).toBeFocused();
  return { box, list };
}

async function expectMarked(box: Locator, list: Locator, name: string): Promise<void> {
  const id = await list.getByRole("option", { exact: true, name }).getAttribute("id");
  await expect(box, `the mark is on ${name}`).toHaveAttribute("aria-activedescendant", id ?? "");
}

const pressHeights = (list: Locator) =>
  list.getByRole("option").evaluateAll((options) =>
    options.map((option) => {
      const { height, left, top, width } = option.getBoundingClientRect();
      let owned = 0;
      for (let y = Math.floor(top) - 20; y < top + height + 20; y += 1) {
        const hit = document.elementFromPoint(left + width / 2, y);
        if (hit?.closest('[role="option"]') === option) owned += 1;
      }
      return owned;
    })
  );

const lowestContrast = (list: Locator) =>
  list.evaluate((panel) => {
    const context = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
    if (context === null) throw new Error("no canvas");
    const over = (colours: string[]) => {
      context.clearRect(0, 0, 1, 1);
      for (const colour of colours) {
        context.fillStyle = colour;
        context.fillRect(0, 0, 1, 1);
      }
      const [red = 0, green = 0, blue = 0] = [...context.getImageData(0, 0, 1, 1).data]
        .slice(0, 3)
        .map((part) => part / 255)
        .map((part) => (part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4));
      return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
    };
    const ratios: number[] = [];
    for (const words of panel.querySelectorAll('[role="option"] > span:not(:first-child)')) {
      const grounds: string[] = [];
      for (let at: Element | null = words; at !== null; at = at.parentElement)
        grounds.unshift(getComputedStyle(at).backgroundColor);
      const ground = over(grounds);
      const ink = over([...grounds, getComputedStyle(words).color]);
      ratios.push((Math.max(ink, ground) + 0.05) / (Math.min(ink, ground) + 0.05));
    }
    return { least: Math.min(...ratios), read: ratios.length };
  });

test("the priority list opens on the issue's priority, shows its keys, and 0 to 3 pick at once @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 2, project: "CORE", title: "Keyed priority" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Keyed priority");
    const writes = issueWrites(page, issue.key);
    const trigger = listTrigger(page.getByTestId("issue-header"), `Priority level of ${issue.key}`);
    let { box, list } = await openMenu(trigger);
    await expectMarked(box, list, "P2");
    await expect(list.getByRole("option", { selected: true })).toHaveAccessibleName("P2");
    await expect(list.getByRole("option")).toHaveText(["Unset", "P00", "P11", "P22", "P33"]);
    for (const [keys, row] of [
      ["ArrowUp", "P1"],
      ["End", "P3"],
      ["Home", "Unset"],
    ] as const) {
      await page.keyboard.press(keys);
      await expectMarked(box, list, row);
    }
    await page.addStyleTag({ content: "* { transition: none !important; }" });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      for (const keys of ["Home", "End"]) {
        await page.keyboard.press(keys);
        const { least, read } = await lowestContrast(list);
        expect(read, "the words of five rows and four keys").toBe(9);
        expect(least, `least contrast in ${colorScheme} after ${keys}`).toBeGreaterThanOrEqual(4.5);
      }
    }
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect(trigger).toBeFocused();
    expect(writes).toEqual([]);

    ({ box, list } = await openMenu(trigger));
    await page.keyboard.type("p");
    await expect(box).toHaveValue("p");
    await expect(list.getByRole("option")).toHaveCount(4);
    for (let press = 0; press < 5; press += 1) await page.keyboard.down("0");
    await page.keyboard.up("0");
    await expect(trigger).toHaveAccessibleName(`Priority level of ${issue.key} P0`);
    await expect(trigger).toBeFocused();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 0 });
    expect(writes).toEqual([{ priority: 0 }]);
  } finally {
    await context.close();
  }
});

test("in the status list Home and End move the mark, a digit is searched for, and Escape writes nothing", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyed status" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Keyed status");
    const writes = issueWrites(page, issue.key);
    const trigger = listTrigger(page.getByTestId("issue-header"), "Status");
    const { box, list } = await openMenu(trigger);
    await expect(list.getByRole("option", { selected: true })).toHaveAccessibleName("Triage");
    await page.keyboard.press("End");
    await expectMarked(box, list, "Retro");
    await page.keyboard.press("Home");
    await expectMarked(box, list, "Triage");
    await page.keyboard.press("1");
    await expect(box).toHaveValue("1");
    await expect(list.getByText("No status matches that.")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    expect(writes).toEqual([]);
  } finally {
    await context.close();
  }
});

test("a digit in a card's open list moves the card to its lane and leaves the focus on its control, also when the pick is refused", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 3, project: "CORE", title: "Lane card" });
  await createIssue({ priority: 0, project: "CORE", title: "Top card" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();
    const card = page.getByRole("article", { name: `${issue.key} Lane card` });
    const trigger = listTrigger(card, `Priority level of ${issue.key}`);
    const laneOf = () =>
      card.evaluate((node) => node.closest("[data-board-lane]")?.getAttribute("data-board-lane"));
    const from = await laneOf();
    await openMenu(trigger);
    await page.keyboard.press("0");
    await expect.poll(laneOf).not.toBe(from);
    await expect(trigger).toHaveAccessibleName(`Priority level of ${issue.key} P0`);
    await expect(trigger).toBeFocused();

    const top = await laneOf();
    const refuse = Promise.withResolvers<void>();
    await page.route(new RegExp(`/api/v1/issues/${issue.key}$`), async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      await refuse.promise;
      return route.fulfill({ json: { code: "ISSUE_CLOSED", error: "refused" }, status: 409 });
    });
    await untilRoutesSeeRequests(page);
    await openMenu(trigger);
    await page.keyboard.press("3");
    await expect.poll(laneOf).toBe(from);
    await expect(trigger).toBeFocused();
    refuse.resolve();
    await expect.poll(laneOf).toBe(top);
    await expect(trigger).toBeFocused();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the reads of two lanes are held, and a new card in each says that its lane has answered.
test("the priority list opened on a card just picked into another lane stays open while the lanes are read again, the old lane answering first", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 3, project: "CORE", title: "Lane card" });
  await createIssue({ priority: 0, project: "CORE", title: "Top card" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const traffic = watchApiRequests(page);
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();
    const card = (title: string) => page.getByRole("article", { name: new RegExp(` ${title}$`) });
    const trigger = listTrigger(card("Lane card"), `Priority level of ${issue.key}`);
    await expectQueriesSettled(page, traffic, () => expect(trigger).toBeVisible());
    const laneRead = (lane: string) => (read: URL) =>
      read.pathname === "/api/v2/projects/CORE/issues" &&
      read.searchParams.get("priority") === lane;
    const oldLane = await holdReads(page, laneRead("3"));
    const newLane = await holdReads(page, laneRead("0"));
    await untilRoutesSeeRequests(page);

    await openMenu(trigger);
    await page.keyboard.press("0");
    await expect(trigger).toHaveAccessibleName(`Priority level of ${issue.key} P0`);
    await Promise.all([oldLane.requested, newLane.requested]);
    await createIssue({ priority: 3, project: "CORE", title: "Old lane answered" });
    await createIssue({ priority: 0, project: "CORE", title: "New lane answered" });
    const { box } = await openMenu(trigger);

    oldLane.release();
    await expect(card("Old lane answered")).toBeVisible();
    await expect(card("New lane answered")).toHaveCount(0);
    await expect(box, "the list, once the old lane has answered").toBeFocused();
    newLane.release();
    await expect(card("New lane answered")).toBeVisible();
    await expect(box, "the list, once both lanes have answered").toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a lane of 51 cards, one more than its first read, is drawn and its reads are held.
test("Shift+K in a lane with more cards than are loaded moves a card by one place while a card picked into the lane waits at its end", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await sql(`
    insert into issues (key, project_key, number, title, status, priority, created_by, rank)
    select 'CORE-' || n, 'CORE', n, 'Card ' || n, 'todo', case n when 52 then 0 else 3 end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 52) n
  `);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const traffic = watchApiRequests(page);
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();
    const lane = page.getByRole("region", { name: "P3 lane" });
    const keys = () =>
      lane
        .getByRole("article")
        .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-board-card")));
    const trigger = listTrigger(
      page.getByRole("article", { name: "CORE-52 Card 52" }),
      "Priority level of CORE-52"
    );
    await expectQueriesSettled(page, traffic, () => expect(trigger).toBeVisible());
    const laneRead = (level: string) => (read: URL) =>
      read.pathname === "/api/v2/projects/CORE/issues" &&
      read.searchParams.get("priority") === level;
    const oldLane = await holdReads(page, laneRead("0"));
    const newLane = await holdReads(page, laneRead("3"));
    await untilRoutesSeeRequests(page);

    await openMenu(trigger);
    await page.keyboard.press("3");
    await expect(trigger).toHaveAccessibleName("Priority level of CORE-52 P3");
    await oldLane.requested;
    await expect.poll(async () => (await keys()).at(-1)).toBe("CORE-52");
    const writes = issueWrites(page, "CORE-2");
    const second = lane.getByRole("article", { name: "CORE-2 Card 2" });
    await lane.evaluate((node) => node.scrollIntoView());
    await second.focus();
    await page.keyboard.press("Shift+K");
    await expect.poll(async () => (await keys()).slice(0, 2)).toEqual(["CORE-2", "CORE-1"]);
    await expect.poll(() => writes).toEqual([{ rank: { before: "CORE-1" } }]);
    oldLane.release();
    newLane.release();
    await expectQueriesSettled(page, traffic, () => expect(second).toBeFocused());
    expect((await keys()).slice(0, 3)).toEqual(["CORE-2", "CORE-1", "CORE-3"]);
  } finally {
    await context.close();
  }
});

test("on a narrow phone with large letters every row of the priority list shows its words and its key, and takes a finger", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ priority: 2, project: "CORE", title: "Narrow" });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 780, width: 280 },
  });
  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Narrow");
    const writes = issueWrites(page, issue.key);
    const trigger = listTrigger(page.getByTestId("issue-header"), `Priority level of ${issue.key}`);
    await trigger.tap();
    const list = listOf(trigger);
    await expect(list.getByRole("option")).toHaveCount(5);
    await expect
      .poll(
        async () => Math.min(...(await pressHeights(list))),
        "the least height a finger can press"
      )
      .toBeGreaterThanOrEqual(44);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
    await page.addStyleTag({ content: "html { font-size: 32px !important; }" });
    await trigger.tap();
    await expect(list.getByRole("option")).toHaveCount(5);
    const rows = await list.getByRole("option").evaluateAll((options) =>
      options.map((option) => {
        const row = option.getBoundingClientRect();
        const cut = [...option.querySelectorAll("span")].some((part) => {
          const box = part.getBoundingClientRect();
          return (
            (part.scrollWidth > part.clientWidth + 1 &&
              getComputedStyle(part).display !== "inline") ||
            box.right > row.right + 0.5 ||
            box.right > innerWidth
          );
        });
        return { cut, name: option.textContent };
      })
    );
    expect(rows.filter(({ cut }) => cut)).toEqual([]);
    await list.getByRole("option", { exact: true, name: "P1" }).tap();
    await expect(trigger).toHaveAccessibleName(`Priority level of ${issue.key} P1`);
    expect(writes).toEqual([{ priority: 1 }]);
  } finally {
    await context.close();
  }
});
