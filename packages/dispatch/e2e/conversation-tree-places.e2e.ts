/** @stack real the tree's places are stored by the server: a row written between two others keeps
 *  its place after a reload and in a second browser, and opening a question's answer moves no row
 *  of the window unless the field would be outside it. A written row is its own person's: another
 *  person who signs in to the same browser neither sees nor sends it, and an edit the server refuses
 *  is sent once */

import {
  NEW_POST_PAUSE_MS,
  POST_PAUSE_MS,
} from "../web/src/features/conversation-tree/useTreeLines";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  devSignInPath,
  e2eAgentToken,
  userHeaders,
} from "./api";
import { outage } from "./keyed-writes";
import { marksWritten } from "./mark-requests";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser, signIn } from "./users";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent: { readonly kind: string; readonly id: string } | null;
  readonly text: string;
  readonly author?: readonly { readonly kind: string; readonly id: string }[];
}

async function write(path: string, body: object, agent: boolean): Promise<{ readonly id: string }> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(agent ? { actor: SESSION, ...body } : body),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `${path}: ${await response.clone().text()}`).toBe(true);
  return response.json();
}

async function comment(key: string, under: string, body: string, agent = false): Promise<string> {
  return (await write(`/api/v2/issues/${key}/comments`, { body, under }, agent)).id;
}

async function ask(key: string, under: string, question: string, options: readonly string[]) {
  const written = await write(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    true
  );
  return written.id;
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: { readonly nodes: readonly ReadNode[] } = await response.json();
  return page.nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

async function drawnRows(page: Page): Promise<readonly string[]> {
  return page
    .locator("[data-tree-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-tree-row") ?? ""));
}

const BETWEEN = "Written between the two replies.";

// SLOW(>=2s): a real write, a reload and a second signed-in browser read the stored place.
test("a row written between two others is still between them after a reload and in a second browser", async ({
  browser,
  page,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Keep the log in order" })).key;
  const top = await comment(key, `dispatch://${key}`, "I want a log that keeps its order.");
  const topRef = `dispatch://${key}/comment/${top}`;
  const first = await comment(key, topRef, "The first reply.", true);
  const second = await comment(key, topRef, "The second reply.", true);
  const expected = [`comment/${first}`, "written", `comment/${second}`];

  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(treeOf(page)).toBeVisible();
  await rowOf(page, `comment/${first}`).getByText("The first reply.").click();
  await page.keyboard.press("Enter");
  const field = treeOf(page).getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type(BETWEEN);
  await page.keyboard.press("Escape");

  let written = "";
  await expect
    .poll(async () => {
      const nodes = await readNodes(key);
      written = nodes.find((node) => node.text === BETWEEN)?.id ?? "";
      return nodes
        .filter((node) => node.parent?.id === top)
        .map((node) => (node.id === written ? "written" : `comment/${node.id}`));
    }, "the read stands the new row between the two replies")
    .toEqual(expected);
  const between = [`comment/${first}`, `comment/${written}`, `comment/${second}`];
  const inOrder = (rows: readonly string[]) => rows.filter((row) => between.includes(row));

  await page.reload();
  await expect(rowOf(page, `comment/${written}`)).toContainText(BETWEEN);
  expect(inOrder(await drawnRows(page)), "the place after a reload").toEqual(between);
  await expect(rowOf(page, `comment/${written}`)).toHaveAttribute(
    "data-tree-parent",
    `comment/${top}`
  );

  const other = await browser.newContext();
  try {
    await signIn(other, "alice");
    const second = await other.newPage();
    await second.goto(new URL(`/issues/${key}/conversation?conversation=tree`, baseUrl).href);
    await expect(rowOf(second, `comment/${written}`)).toContainText(BETWEEN);
    expect(inOrder(await drawnRows(second)), "the place in a second browser").toEqual(between);
  } finally {
    await other.close();
  }
});

function rowWith(page: Page, words: string): Locator {
  return treeOf(page).locator("[data-tree-row]").filter({ hasText: words });
}

async function openRowAfter(page: Page, id: string): Promise<void> {
  await rowOf(page, id).focus();
  await page.keyboard.press("Enter");
  await expect(treeOf(page).getByRole("textbox", { name: "Row words" })).toBeFocused();
}

const ALICES = "Alice's words that got no answer.";
const DRAFT = "Alice's draft that was never sent.";

// SLOW(>=2s): two tabs of one browser, two people signed in one after the other.
test("tree-line-person: a row whose save got no answer and a draft never sent are neither shown to nor sent for another person who signs in; their own person finds both, and the first is saved as hers", async ({
  browser,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Whose words" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const logins: (string | undefined)[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().endsWith(`/issues/${key}/comments`)) {
        logins.push(request.headers()["dispatch-login"]);
      }
    });
    const network = await outage(page, `**/api/v2/issues/${key}/comments`, "POST");
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await openRowAfter(page, top);
    await page.keyboard.type(ALICES);
    await page.keyboard.press("Escape");
    await expect(rowWith(page, ALICES), "the row that was left takes the focus").toBeFocused();
    await expect.poll(() => logins.length).toBeGreaterThan(0);
    await openRowAfter(page, top);
    await page.keyboard.type(DRAFT);

    const field = treeOf(page).getByRole("textbox", { name: "Row words" });
    const other = await context.newPage();
    await other.goto(devSignInPath("bob"));
    await expect(page.getByText(ALICES)).toHaveCount(0);
    await expect(rowOf(page, top)).toBeVisible();
    await expect(field, "bob's tree opens no field with alice's draft").toHaveCount(0);
    network.end();
    await page.reload();
    await expect(rowOf(page, top)).toBeVisible();
    await expect(treeOf(page)).not.toContainText(ALICES);
    await expect(field, "nor does it after a reload").toHaveCount(0);
    const held = [ALICES, DRAFT];
    expect((await readNodes(key)).filter((node) => held.includes(node.text ?? ""))).toEqual([]);

    await other.goto(devSignInPath("alice"));
    await page.reload();
    await expect(field, "alice finds her draft in the open field").toHaveValue(DRAFT);
    await expect(treeOf(page)).toContainText(ALICES);
    await expect
      .poll(async () =>
        (await readNodes(key))
          .filter((node) => node.text === ALICES)
          .map((node) => node.author?.map(({ id, kind }) => `${kind} ${id}`))
      )
      .toEqual([["user alice"]]);
    expect((await readNodes(key)).filter((node) => node.text === DRAFT)).toEqual([]);
    expect(new Set(logins)).toEqual(new Set(["alice"]));
  } finally {
    await context.close();
  }
});

const SENT = "Stored, and its answer never came.";

// SLOW(>=2s): a write whose answer is held, and a page load.
test("tree-line-reload: a page loaded again before the answer of a stored row came draws the stored row once, with no field open", async ({
  page,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Loaded again" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  const written = async () => (await readNodes(key)).filter((node) => node.text === SENT);
  let posts = 0;
  await page.route(`**/api/v2/issues/${key}/comments`, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    posts += 1;
    if (posts > 1) return route.fallback();
    await route.fetch();
  });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await openRowAfter(page, top);
  await page.keyboard.type(SENT);
  await page.keyboard.press("Escape");
  await expect.poll(async () => (await written()).length).toBe(1);
  const id = `comment/${(await written())[0]?.id}`;

  await page.reload();
  await expect(rowOf(page, id)).toContainText(SENT);
  await expect(treeOf(page).getByText(SENT)).toHaveCount(1);
  await expect(treeOf(page).getByRole("textbox", { name: "Row words" })).toHaveCount(0);
  expect(await written(), "the second send wrote no second row").toHaveLength(1);
});

const HALF = "Ship it only";
const WHOLE = `${HALF} if the gate holds.`;

// SLOW(>=2s): two tabs of one browser on one issue, each a page load.
test("tree-line-two-tabs: a row finished in the tab it was begun in is saved once, also when a second tab that shows it is left after that", async ({
  browser,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Two tabs" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  const written = async () =>
    (await readNodes(key)).map((node) => node.text).filter((text) => text?.startsWith(HALF));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await openRowAfter(page, top);
    await page.keyboard.type(HALF);
    const other = await context.newPage();
    await other.goto(`/issues/${key}/conversation?conversation=tree`);
    const field = treeOf(other).getByRole("textbox", { name: "Row words" });
    await expect(field, "the second tab shows the row that was begun").toHaveValue(HALF);
    await expect(field).toBeFocused();

    await page.keyboard.type(WHOLE.slice(HALF.length));
    await page.keyboard.press("Escape");
    await expect.poll(written).toEqual([WHOLE]);
    await rowOf(other, top).click();
    await expect(treeOf(other)).toContainText(WHOLE);
    await other.waitForTimeout(1_000);
    expect(await written(), "the second tab sent the half it showed").toEqual([WHOLE]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two tabs of one browser on one issue, each a page load, and a held answer.
test("tree-line-two-tabs-typing: a new row opened again before its save is answered keeps its field and every letter typed on, while a second tab shows the same tree", async ({
  browser,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Two tabs, one new row" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  const [begun, more, rest] = ["A new row", ", opened again", " and read by everyone."];
  const written = async () =>
    (await readNodes(key)).map((node) => node.text).filter((text) => text?.startsWith(begun));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const held = Promise.withResolvers<void>();
    await page.route(`**/api/v2/issues/${key}/comments`, async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      const answer = await route.fetch();
      await held.promise;
      await route.fulfill({ response: answer });
    });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const other = await context.newPage();
    await other.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(other, top)).toBeVisible();
    await page.bringToFront();
    await openRowAfter(page, top);
    await page.keyboard.type(begun);
    await page.keyboard.press("Escape");
    await expect(rowWith(page, begun)).toBeFocused();
    await expect.poll(written).toEqual([begun]);
    await page.keyboard.press("Enter");
    const field = treeOf(page).getByRole("textbox");
    await expect(field).toBeFocused();
    const edits: (string | null)[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH" && marksWritten(request) === undefined)
        edits.push(request.postData());
    });
    await page.keyboard.type(more, { delay: 40 });
    held.resolve();
    await page.keyboard.type(rest, { delay: 40 });
    await page.waitForTimeout(500);
    await expect(field, "each letter stays").toHaveValue(`${begun}${more}${rest}`);
    await expect(field).toBeFocused();
    expect(edits, "half of the words went out while they were typed").toEqual([]);
    await page.keyboard.press("Escape");
    await expect.poll(written).toEqual([`${begun}${more}${rest}`]);
    expect(edits).toHaveLength(1);
    await expect(rowWith(page, begun)).not.toContainText("not saved");
    await expect(treeOf(other)).toContainText(`${begun}${more}${rest}`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two tabs of one person, one new row that both have open, three saves and their reads.
test("tree-line-two-tabs-saved: a new row that is open again in one tab with unsaved words stays open there when a second tab saves them, and the words typed on are saved once", async ({
  browser,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "Two tabs, one open row" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  const [begun, more, rest] = ["A new row", ", opened again", " and read by everyone."];
  const written = async () =>
    (await readNodes(key)).map((node) => node.text).filter((text) => text?.startsWith(begun));
  const context = await asUser(browser, "alice");
  try {
    const edits: string[] = [];
    context.on("request", (request) => {
      if (request.method() === "PATCH" && marksWritten(request) === undefined)
        edits.push(request.postData() ?? "");
    });
    const page = await context.newPage();
    const held = Promise.withResolvers<void>();
    await page.route(`**/api/v2/issues/${key}/comments`, async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      const answer = await route.fetch();
      await held.promise;
      await route.fulfill({ response: answer });
    });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const other = await context.newPage();
    await other.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(other, top)).toBeVisible();
    const [field, fieldOfOther] = [page, other].map((each) => treeOf(each).getByRole("textbox"));

    await page.bringToFront();
    await openRowAfter(page, top);
    await page.keyboard.type(begun);
    await page.keyboard.press("Escape");
    await expect(rowWith(page, begun)).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(field).toBeFocused();
    held.resolve();
    await expect.poll(written).toEqual([begun]);
    await page.waitForTimeout(500);
    await page.keyboard.type(more);
    await expect(field).toHaveValue(`${begun}${more}`);

    await other.bringToFront();
    await expect(rowWith(other, `${begun}${more}`)).toBeVisible();
    await rowWith(other, `${begun}${more}`).focus();
    await other.keyboard.press("Enter");
    await expect(fieldOfOther).toBeFocused();
    await other.keyboard.press("Escape");
    await expect.poll(written).toEqual([`${begun}${more}`]);
    await expect(fieldOfOther).toHaveCount(0);

    await page.bringToFront();
    await page.waitForTimeout(1_000);
    await expect(field, "the open field is gone").toHaveValue(`${begun}${more}`);
    await expect(field).toBeFocused();
    await page.keyboard.type(rest);
    await page.keyboard.press("Escape");
    await expect.poll(written).toEqual([`${begun}${more}${rest}`]);
    await page.waitForTimeout(1_000);
    expect(edits, "each change goes out once").toHaveLength(2);
    await expect(rowWith(page, begun)).not.toContainText("not saved");
    await expect(treeOf(other)).toContainText(`${begun}${more}${rest}`);
  } finally {
    await context.close();
  }
});

test("tree-line-refused-edit: an edit of a saved row that the server refuses is sent once, and the row says so", async ({
  page,
}) => {
  await createProject({ key: "PLACE", name: "A log in order" });
  const key = (await createIssue({ project: "PLACE", title: "One send" })).key;
  const top = `comment/${await comment(key, `dispatch://${key}`, "I want a log that keeps its order.")}`;
  let edits = 0;
  await page.route("**/api/v1/comments/*", async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    edits += 1;
    await route.fulfill({
      json: { code: "FORBIDDEN", error: "This row takes no edit." },
      status: 403,
    });
  });
  await page.clock.install();
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await openRowAfter(page, top);
  await page.keyboard.type("Saved after a pause");
  await page.clock.runFor(NEW_POST_PAUSE_MS);
  await expect
    .poll(async () => (await readNodes(key)).some((node) => node.text === "Saved after a pause"))
    .toBe(true);
  await page.keyboard.type(", then changed");
  await page.clock.runFor(POST_PAUSE_MS);
  await expect(treeOf(page)).toContainText("This row takes no edit; yours stay here, not saved.");
  await page.clock.runFor(1_000);
  expect(edits).toBe(1);
});

interface WindowTops {
  readonly option: number;
  readonly above: number;
}

async function windowTops(option: Locator, above: Locator): Promise<WindowTops> {
  const topOf = (each: Locator) => each.evaluate((element) => element.getBoundingClientRect().top);
  return { above: await topOf(above), option: await topOf(option) };
}

const WIDTHS = [
  { height: 900, width: 1440 },
  { height: 900, width: 800 },
  { height: 844, width: 390 },
] as const;

// SLOW(>=2s): three widths, each a page load with two answers opened.
test("opening the answer moves no row of the window unless the field would be outside it", async ({
  page,
}) => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: "STILL", name: "A log in order" });
  const key = (await createIssue({ project: "STILL", title: "Keep the log in order" })).key;
  const opening = await comment(key, `dispatch://${key}`, "An opening topic: writers.");
  for (let note = 1; note <= 10; note += 1) {
    await comment(key, `dispatch://${key}/comment/${opening}`, `Note ${note} before.`, true);
  }
  const top = await comment(key, `dispatch://${key}`, "I want a log that keeps its order.");
  const topRef = `dispatch://${key}/comment/${top}`;
  const middle = await ask(key, topRef, "Which order should the log keep?", [
    "Write order",
    "Clock order",
  ]);
  for (let note = 1; note <= 12; note += 1) {
    await comment(key, topRef, `Note ${note} after the question.`, true);
  }
  const lastTop = await comment(key, `dispatch://${key}`, "A second topic: readers.");
  const last = await ask(
    key,
    `dispatch://${key}/comment/${lastTop}`,
    "Where does a reader start?",
    ["At the oldest entry", "At the newest entry"]
  );
  const cases = [
    {
      above: `comment/${top}`,
      id: `ask/${middle}`,
      name: "a question in the middle",
      pick: "Clock order",
    },
    {
      above: `comment/${lastTop}`,
      id: `ask/${last}`,
      name: "the last question",
      pick: "At the newest entry",
    },
  ] as const;

  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await expect(treeOf(page)).toBeVisible();
      for (const each of cases) {
        const question = rowOf(page, each.id);
        const above = rowOf(page, each.above);
        await expect(question.locator("label:has(> [data-ask-option])")).toHaveCount(2);
        await question.evaluate((element) => element.scrollIntoView({ block: "center" }));
        if (each.id === `ask/${middle}`) {
          const room = await question.evaluate((element) => {
            let box: Element | null = element.parentElement;
            while (box !== null) {
              const style = getComputedStyle(box);
              const scrolls = style.overflowY === "auto" || style.overflowY === "scroll";
              if (scrolls && box.scrollHeight > box.clientHeight) break;
              box = box.parentElement;
            }
            const scroller = box ?? document.scrollingElement ?? document.documentElement;
            return {
              max: scroller.scrollHeight - scroller.clientHeight,
              top: scroller.scrollTop,
            };
          });
          expect(
            room.top,
            `${size.width} px: the page cannot scroll up from the middle question`
          ).toBeGreaterThan(0);
          expect(
            room.top,
            `${size.width} px: the page cannot scroll down from the middle question`
          ).toBeLessThan(room.max);
        }
        const option = question
          .locator("label:has(> [data-ask-option])")
          .filter({ hasText: each.pick });
        const before = await windowTops(option, above);
        await option.click();
        await page.keyboard.press("Enter");
        const field = question.locator("[data-ask-answer]");
        await expect(field).toBeFocused();
        await page.waitForTimeout(300);
        const after = await windowTops(option, above);
        const moved = after.above - before.above;
        const at = `${size.width} px, ${each.name}`;
        expect(
          Math.abs(after.option - before.option - moved),
          `${at}: the option moved against the row above`
        ).toBeLessThan(1);
        const height = await page.evaluate(() => window.innerHeight);
        const fieldBottom = await field.evaluate(
          (element) => element.getBoundingClientRect().bottom
        );
        if (each.id === `ask/${middle}`) {
          expect(
            Math.abs(moved),
            `${at}: the page moved, though the field fits in the window`
          ).toBeLessThan(1);
        } else if (Math.abs(moved) >= 1) {
          expect(
            fieldBottom - moved,
            `${at}: the page moved, though the field fitted`
          ).toBeGreaterThan(height);
          expect(
            Math.abs(fieldBottom - height),
            `${at}: the page moved past the field`
          ).toBeLessThan(2);
        }
        expect(fieldBottom, `${at}: the field is outside the window`).toBeLessThanOrEqual(
          height + 1
        );
        await page.keyboard.press("Escape");
        await expect(field, "Escape leaves the field standing").toBeVisible();
        await expect(question, "Escape gives the row the focus").toBeFocused();
      }
    });
  }
});
