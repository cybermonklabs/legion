/** @stack real nothing moves in the Conversation outline while a person writes: the first saved
 *  row brings no Contents pane that pushes the row aside, and rows that arrive above the row
 *  being written leave it where it is in the window, also in a tree shorter than the window */

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function comment(key: string, under: string, body: string, agent: boolean): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify(agent ? { actor: SESSION, body, under } : { body, under }),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function storedComments(key: string): Promise<readonly { id: string; text: string }[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: { readonly nodes: readonly { kind: string; id: string; text: string }[] } =
    await response.json();
  return page.nodes.filter((node) => node.kind === "comment");
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function liveField(page: Page): Locator {
  return treeOf(page).getByRole("textbox", { name: "Row words" });
}

async function leftOf(element: Locator): Promise<number> {
  return element.evaluate((each) => each.getBoundingClientRect().left);
}

async function topOf(element: Locator): Promise<number> {
  return element.evaluate((each) => each.getBoundingClientRect().top);
}

const FIRST = "The first words of the spec: a log that keeps its order.";

// SLOW(>=2s): a page load and a real save of the first row.
test("at 800 px the first saved row brings no Contents pane that pushes the row aside", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await createProject({ key: "FIRSTROW", name: "A log in order" });
  const key = (await createIssue({ project: "FIRSTROW", title: "Keep the log in order" })).key;
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(liveField(page)).toBeFocused();
  const line = treeOf(page).locator("[data-tree-line]");
  const before = await leftOf(line);
  const fieldBefore = await leftOf(liveField(page));
  await page.keyboard.type(FIRST);
  expect(await leftOf(liveField(page)), "the first words moved the field").toBe(fieldBefore);
  await page.keyboard.press("Escape");
  let stored = "";
  await expect
    .poll(async () => {
      stored = (await storedComments(key)).find((each) => each.text === FIRST)?.id ?? "";
      return stored;
    }, "the first row is stored")
    .not.toBe("");
  const row = page.locator(`[data-tree-row="comment/${stored}"]`);
  await expect(row).toContainText(FIRST);
  await expect(page.locator("[data-tree-map]")).toHaveCount(1);
  expect(await leftOf(row), "the saved row stands where its line stood").toBe(before);
});

const WIDTHS = [
  { height: 900, title: "Keep the log in order", width: 1440 },
  { height: 844, title: "Phone notes stay put", width: 390 },
] as const;

// SLOW(>=2s): two widths, each a page load and three rows written by a session while a person writes.
test("rows that arrive above the row being written leave it in its place in the window, in a tree shorter than the window", async ({
  page,
}) => {
  await createProject({ key: "ABOVE", name: "A log in order" });
  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize({ height: size.height, width: size.width });
      const key = (await createIssue({ project: "ABOVE", title: size.title })).key;
      const first = await comment(key, `dispatch://${key}`, "A first post at the top.", false);
      const second = await comment(key, `dispatch://${key}`, "A second post below it.", false);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const secondRow = page.locator(`[data-tree-row="comment/${second}"]`);
      await expect(secondRow).toBeVisible();
      if ((await secondRow.getAttribute("aria-selected")) !== "true") {
        await secondRow.getByText("A second post below it.").click();
      }
      await expect(secondRow).toHaveAttribute("aria-selected", "true");
      await secondRow.focus();
      await page.keyboard.press("Enter");
      await expect(liveField(page)).toBeFocused();
      await page.keyboard.type("Words written under the second post");
      const line = treeOf(page).locator("[data-tree-line]");
      const scrollFits = await line.evaluate((element) => {
        let box = element.parentElement;
        while (box !== null) {
          const overflow = getComputedStyle(box).overflowY;
          if (overflow === "auto" || overflow === "scroll") break;
          box = box.parentElement;
        }
        const scroller = box ?? document.scrollingElement;
        return scroller === null || scroller.scrollHeight <= scroller.clientHeight;
      });
      expect(scrollFits, `${size.width} px: the tree is shorter than the window`).toBe(true);
      const before = await topOf(line);
      const firstRef = `dispatch://${key}/comment/${first}`;
      const replies: string[] = [];
      for (const words of ["A reply above.", "Another reply above.", "A third reply above."]) {
        replies.push(await comment(key, firstRef, words, true));
      }
      for (const reply of replies) {
        await expect(page.locator(`[data-tree-row="comment/${reply}"]`)).toBeVisible();
      }
      await expect(liveField(page)).toBeFocused();
      await expect(liveField(page)).toHaveValue("Words written under the second post");
      const after = await topOf(line);
      expect(
        Math.abs(after - before),
        `${size.width} px: the row being written moved from ${before} to ${after}`
      ).toBeLessThan(1);
    });
  }
});
