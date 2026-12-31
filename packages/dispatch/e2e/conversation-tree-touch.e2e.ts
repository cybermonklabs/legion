/** @stack real the Conversation outline on a touch screen 800 px wide: the Contents pane cuts a
 *  long entry with an ellipsis, an answer keeps the question drawn and moves no row, a letter the
 *  tree does not use stays in the tree, the act buttons are drawn as in the prototype, a waiting
 *  row keeps its words beside them, and an arriving or saved row is drawn at its full height at
 *  once */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { arrivalsAboveMoveNothing } from "./tree-arrivals";

const PROJECT = "TOUCH";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const OPTIONS = [
  { description: "In the morning.", label: "Before noon" },
  { description: "After lunch.", label: "After noon" },
] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface Frame {
  readonly at: number;
  readonly answer: boolean;
  readonly below: number;
  readonly options: number;
  readonly pressed: boolean;
}

let made = false;

test.use({ hasTouch: true, isMobile: true, viewport: { height: 1100, width: 800 } });

test.beforeEach(async () => {
  made = false;
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outline on a touch screen" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: OPTIONS, question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function tapWords(page: Page, row: Locator, words: string): Promise<void> {
  const start = await row.getByText(words).boundingBox();
  if (start === null) throw new Error(`the words "${words}" are not drawn`);
  await page.touchscreen.tap(start.x + 3, start.y + start.height / 2);
}

async function questionAbovePost(page: Page, title: string): Promise<{ id: string; post: string }> {
  const key = await newIssue(title);
  const top = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${top}`, "When do we meet?");
  const post = await comment(key, `dispatch://${key}`, "A post below the question.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${post}`)).toBeVisible();
  await expect(rowOf(page, `ask/${id}`).locator("[data-ask-answer]")).toBeVisible();
  return { id, post };
}

async function recordFrames(page: Page, id: string, post: string): Promise<void> {
  await page.evaluate(
    ({ id, post }) => {
      const frames: Frame[] = [];
      const read = () => {
        const question = document.querySelector(`[data-tree-row="ask/${id}"]`);
        const below = document.querySelector(`[data-tree-row="comment/${post}"]`);
        frames.push({
          answer: document.querySelector(`[data-tree-row="ask/${id}/answer"]`) !== null,
          at: performance.now(),
          below: below?.getBoundingClientRect().top ?? Number.NaN,
          options: question?.querySelectorAll("[data-ask-option], li[data-selected]").length ?? 0,
          pressed:
            question?.querySelector("[data-ask-action]")?.textContent?.startsWith("Answering") ??
            false,
        });
        requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
      Object.assign(window, { treeFrames: frames });
    },
    { id, post }
  );
}

async function pressAnswer(page: Page, id: string): Promise<number> {
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" }).tap();
  await expect(question.getByRole("radio", { name: "After noon" })).toBeChecked();
  const action = question.locator("[data-ask-action]");
  await expect(action).toBeVisible();
  await action.evaluate((button) => {
    button.addEventListener(
      "click",
      () => Object.assign(window, { treePressedAt: performance.now() }),
      { capture: true, once: true }
    );
  });
  await action.tap();
  return page.evaluate(() => (window as unknown as { treePressedAt: number }).treePressedAt);
}

async function framesSince(page: Page): Promise<readonly Frame[]> {
  return page.evaluate(() => (window as unknown as { treeFrames: Frame[] }).treeFrames.slice());
}


for (const [name, keys] of [
  ["a alone", ["a"]],
  ["n Escape a", ["n", "Escape", "a"]],
  ["b a", ["b", "a"]],
  ["r a", ["r", "a"]],
  ["e a", ["e", "a"]],
  ["c to m, a", [..."cdefghijklm", "a"]],
  ["o to z, a", [..."opqrstuvwxyz", "a"]],
  ["b to z without n, a", [..."bcdefghijklmopqrstuvwxyz", "a"]],
  ["a Escape a", ["a", "Escape", "a"]],
  ["n Escape n", ["n", "Escape", "n"]],
] as const) {
  // SLOW(>=2s): a probe of the letters.
  test(`probe ${name}`, async ({ page }) => {
    const { id } = await questionAbovePost(page, "Letters that stay in the answer");
    const question = rowOf(page, `ask/${id}`);
    await question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" }).tap();
    const chosen = question.getByRole("radio", { name: "After noon" });
    await expect(chosen).toBeChecked();
    await chosen.focus();
    const seen: string[] = [];
    for (const key of keys) {
      await page.keyboard.press(key);
      await page.waitForTimeout(500);
      seen.push(
        `${key}: ${await page.evaluate(() => {
          const at = document.activeElement;
          const row = at?.closest("[data-tree-row]")?.getAttribute("data-tree-row")?.split("/")[0];
          const card = at?.closest("[data-ask-card]") != null;
          const dialogs = [...document.querySelectorAll("[role=dialog]")].map((d) => d.getAttribute("aria-label") ?? d.getAttribute("aria-labelledby"));
          return `${at?.tagName} ${at?.getAttribute("type") ?? ""} ${at?.getAttribute("aria-label") ?? ""} row=${row} card=${card} dialogs=${dialogs.join("+")}`;
        })}`
      );
    }
    throw new Error(`PROBE ${name} || ${seen.join(" || ")}`);
  });
}
