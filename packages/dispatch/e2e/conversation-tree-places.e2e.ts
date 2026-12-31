/** @stack real the tree's places are stored by the server: a row written between two others keeps
 *  its place after a reload and in a second browser, and opening a question's answer moves no row
 *  of the window unless the field would be outside it */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser, signIn } from "./users";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent: { readonly kind: string; readonly id: string } | null;
  readonly text: string;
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

async function openRowAfter(page: Page, id: string): Promise<void> {
  await rowOf(page, id).focus();
  await page.keyboard.press("Enter");
  await expect(treeOf(page).getByRole("textbox", { name: "Row words" })).toBeFocused();
}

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
    await expect.poll(written).toEqual([begun]);
    await page.keyboard.press("e");
    const field = treeOf(page).getByRole("textbox");
    await expect(field).toBeFocused();
    await page.keyboard.type(more, { delay: 40 });
    held.resolve();
    await page.keyboard.type(rest, { delay: 40 });
    await page.waitForTimeout(500);
    await expect(field, "each letter stays").toHaveValue(`${begun}${more}${rest}`);
    await expect(field).toBeFocused();
    await page.keyboard.press("Escape");
    await expect.poll(written).toEqual([`${begun}${more}${rest}`]);
    await expect(treeOf(other)).toContainText(`${begun}${more}${rest}`);
  } finally {
    await context.close();
  }
});
