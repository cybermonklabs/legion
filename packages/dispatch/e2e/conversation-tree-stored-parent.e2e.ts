/** @stack real a row written in the tree is stored once under the row it was written under, and the
 *  server's conversation read gives it the same parent after a reload: with a second tab of the
 *  same person opened first and left open, for a second new check under one requirement, and with
 *  more than 50 later rows below the row it was written after */

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "STOREDAT";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent?: { readonly kind: string; readonly id: string } | null;
  readonly text?: string;
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Rows stored where they were written" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | "alice"): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as: "session" | "alice") {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, "session");
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

async function storedAt(key: string, words: readonly string[]): Promise<readonly string[]> {
  const nodes = await readNodes(key);
  return words.map((each) =>
    nodes
      .filter((node) => node.text === each)
      .map((node) => `${node.parent?.kind ?? "issue"}/${node.parent?.id ?? key}`)
      .join(" and ")
  );
}

async function childrenOf(key: string, parent: string): Promise<readonly string[]> {
  return (await readNodes(key))
    .filter((node) => node.parent?.id === parent)
    .map((node) => node.text ?? "");
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function rowWith(page: Page, words: string): Locator {
  return treeOf(page).locator("[data-tree-row]").filter({ hasText: words });
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

function keysSent(page: Page, key: string, path: string): readonly string[] {
  const keys: string[] = [];
  page.on("request", (request) => {
    if (request.method() !== "POST" || !request.url().endsWith(`/issues/${key}/${path}`)) return;
    keys.push(request.headers()["idempotency-key"] ?? "");
  });
  return keys;
}

const TREE = (key: string) => `/issues/${key}/conversation?conversation=tree`;

// SLOW(>=2s): two tabs of one person, a write, and a reload of both.
test("tree-stored-second-tab: a reply written in a tab opened after a second tab that stays open is stored once under the post it was written under, and both tabs draw it there after a reload", async ({
  page,
}) => {
  const key = await newIssue("A reply beside an open tab");
  const top = await comment(
    key,
    `dispatch://${key}`,
    "I want a log that keeps its order.",
    "alice"
  );
  const first = await comment(
    key,
    `dispatch://${key}/comment/${top}`,
    "The first reply.",
    "session"
  );
  const words = "Written while an earlier tab stays open.";

  const early = await page.context().newPage();
  const fromEarly = keysSent(early, key, "comments");
  const fromPage = keysSent(page, key, "comments");
  await early.goto(TREE(key));
  await expect(rowOf(early, `comment/${first}`)).toBeVisible();
  await page.goto(TREE(key));
  await rowOf(page, `comment/${first}`).getByText("The first reply.").click();
  await page.keyboard.press("Enter");
  await expect(treeOf(page).getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");

  await expect
    .poll(() => storedAt(key, [words]), { message: "the reply stored once, under the post" })
    .toEqual([`comment/${top}`]);
  await expect(rowWith(early, words), "the earlier tab draws the reply too").toHaveAttribute(
    "data-tree-parent",
    `comment/${top}`
  );
  await page.reload();
  await early.reload();
  for (const [tab, name] of [
    [page, "the tab it was written in"],
    [early, "the tab opened before it"],
  ] as const) {
    await expect(rowWith(tab, words), `${name} after a reload`).toHaveAttribute(
      "data-tree-parent",
      `comment/${top}`
    );
  }
  expect(await storedAt(key, [words]), "the stored parent after a reload").toEqual([
    `comment/${top}`,
  ]);
  expect(await childrenOf(key, top)).toEqual(["The first reply.", words]);
  expect(new Set([...fromPage, ...fromEarly]).size, "one write key for the one reply").toBe(1);
  await early.close();
});

// SLOW(>=2s): one page load, two new checks written one after the other, and a reload.
test("tree-stored-second-check: a second new check written after a first new check under one requirement is stored once under that requirement, after the first, and keeps that parent after a reload", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Two new checks under one requirement");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.", "alice");
  const rule = await operate(key, {
    kind: "requirement",
    op: "create",
    text: "Each reader reads its own lease.",
    under: `dispatch://${key}/comment/${post}`,
  });
  const ruleRow = nodeRow(rule.address);
  const ruleId = ruleRow.split("/")[1] ?? "";
  const checks = [
    { fails: "Swap the two reads.", words: "Two reads come back in the order they were made." },
    {
      fails: "Let the store answer the late read.",
      words: "A read after the lease ends is refused.",
    },
  ];
  const sent = keysSent(page, key, "node-operations");

  await page.goto(TREE(key));
  await rowOf(page, ruleRow).click();
  await rowOf(page, ruleRow).press("Enter");
  for (const [index, { fails, words }] of checks.entries()) {
    const line = page.locator("[data-tree-line]").last();
    const field = line.getByRole("textbox").first();
    await expect(field, `the row for check ${index + 1} takes the caret`).toBeFocused();
    await field.pressSequentially("#check ");
    await expect(line).toHaveAttribute("data-tree-kind", "check");
    await field.pressSequentially(words);
    await field.press("Enter");
    const negative = line.locator("[data-tree-negative]");
    await expect(negative).toBeFocused();
    await negative.pressSequentially(fails);
    await negative.press("Enter");
    if (index === 0) {
      await expect(rowWith(page, words)).toBeFocused();
      await page.keyboard.press("Enter");
    }
  }

  const words = checks.map((check) => check.words);
  await expect
    .poll(() => storedAt(key, words), { message: "each check stored once, under the requirement" })
    .toEqual([`requirement/${ruleId}`, `requirement/${ruleId}`]);
  await page.reload();
  for (const each of words) {
    await expect(rowWith(page, each), `${each} after a reload`).toHaveAttribute(
      "data-tree-parent",
      ruleRow
    );
  }
  expect(await storedAt(key, words), "the stored parents after a reload").toEqual([
    `requirement/${ruleId}`,
    `requirement/${ruleId}`,
  ]);
  expect(await childrenOf(key, ruleId), "the second check stands after the first").toEqual(words);
  expect(new Set(sent).size, "one write key for each new check").toBe(2);
});

const LATER = 55;

// SLOW(>=2s): a post with 56 replies, a reply written after the first, and a reload.
test("tree-stored-below-many: a reply written after the first of a post's replies, with more than 50 later replies below it, is stored once under that post right after the first reply, and keeps that place after a reload", async ({
  page,
}) => {
  const key = await newIssue("A reply above many others");
  const top = await comment(
    key,
    `dispatch://${key}`,
    "I want a log that keeps its order.",
    "alice"
  );
  const under = `dispatch://${key}/comment/${top}`;
  const first = await comment(key, under, "The first reply.", "session");
  const later = Array.from({ length: LATER }, (_, index) => `Later reply ${index + 1}.`);
  for (const each of later) await comment(key, under, each, "session");
  const words = "Written right after the first reply.";
  const sent = keysSent(page, key, "comments");

  await page.goto(TREE(key));
  await rowOf(page, `comment/${first}`).getByText("The first reply.").click();
  await page.keyboard.press("Enter");
  await expect(treeOf(page).getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");

  const expected = ["The first reply.", words, ...later];
  await expect
    .poll(() => childrenOf(key, top), { message: "the reply stands right after the first" })
    .toEqual(expected);
  expect(await storedAt(key, [words])).toEqual([`comment/${top}`]);
  await page.reload();
  await expect(rowWith(page, words), "the reply after a reload").toHaveAttribute(
    "data-tree-parent",
    `comment/${top}`
  );
  expect(await storedAt(key, [words]), "the stored parent after a reload").toEqual([
    `comment/${top}`,
  ]);
  expect(await childrenOf(key, top), "the stored place after a reload").toEqual(expected);
  expect(new Set(sent).size, "one write key for the one reply").toBe(1);
});
