/** @stack real a person writes an issue's spec in its Conversation, switched to the tree by
 *  ?conversation=tree, while a scripted session plays the architect through the API: its
 *  questions, proposals and checks appear under the node they answer on the open page, the
 *  person answers, accepts, edits, rejects with a reason and opens a new branch, and every act is
 *  a write the server stores, all on one page load */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "SCENE";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const DESK = { height: 1400, width: 1280 };

const WORDS = {
  branch: "And the log must survive a restart.",
  check: "Two writes read back in the order they were made.",
  checkEdited: "Two writes read back in the order they were made, after a restart too.",
  firstQuestion: "Which order should the log keep?",
  nextQuestion: "How many writers write at once?",
  answer: "The order the writes were made in.",
  reason: "Too wide: a reader on another node may lag.",
  rejected: "Every reader sees every write at once.",
  requirement: "A read sees the writes in the order they were made.",
  thoughts: "I want a log that keeps the order of its writes.",
} as const;

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent: { readonly kind: string; readonly id: string } | null;
  readonly state: string;
  readonly text: string;
  readonly author?: readonly { readonly kind: string; readonly id: string }[];
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
}

interface Written {
  readonly address: string;
  readonly state: string;
  readonly revision: string;
}

async function asSession(path: string, body: object): Promise<Response> {
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify({ actor: SESSION, ...body }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function askUnder(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await asSession(`/api/v2/issues/${key}/asks`, {
    options: options.map((label) => ({ label })),
    question,
    under,
  });
  expect(response.status, `a session's ask under ${under}: ${await response.clone().text()}`).toBe(
    201
  );
  const written: { readonly id: string; readonly under?: string } = await response.json();
  expect(written.under, "the ask stands where the session put it").toBe(under);
  return written.id;
}

async function propose(key: string, op: object): Promise<Written> {
  const response = await asSession(`/api/v2/issues/${key}/node-operations`, { ops: [op] });
  expect(response.status, `a session's proposal: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly Written[] } = await response.json();
  const [written] = answer.nodes;
  if (written === undefined) throw new Error("the proposal wrote no node");
  expect(written.state, "a session's proposal waits for a person").toBe("proposed");
  return written;
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: { readonly nodes: readonly ReadNode[] } = await response.json();
  return page.nodes;
}

async function storedComments(key: string): Promise<readonly { id: string; body: string }[]> {
  const response = await fetch(new URL(`/api/v1/issues/${key}/comments`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the issue's comments: ${await response.clone().text()}`).toBe(200);
  const answer: readonly { id: string; body: string }[] = await response.json();
  return answer;
}

function nodeId(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function liveField(page: Page): Locator {
  return treeOf(page).getByRole("textbox", { name: "Row words" });
}

function act(row: Locator, name: "Accept" | "Edit" | "Reject"): Locator {
  return row.getByRole("button", { exact: true, name });
}

async function optionBoxes(row: Locator): Promise<readonly { x: number; y: number }[]> {
  return row.locator("label:has(> [data-ask-option])").evaluateAll((items) =>
    items.map((item) => {
      const box = item.getBoundingClientRect();
      return { x: Math.round(box.left), y: Math.round(box.top) };
    })
  );
}

async function storedNode(
  key: string,
  find: (node: ReadNode) => boolean,
  what: string
): Promise<ReadNode> {
  let found: ReadNode | undefined;
  await expect
    .poll(
      async () => {
        found = (await readNodes(key)).find(find);
        return found !== undefined;
      },
      { message: `the read holds ${what}` }
    )
    .toBe(true);
  if (found === undefined) throw new Error(`the read lacks ${what}`);
  return found;
}

// SLOW(>=2s): one page load plays the whole scene, from the first post to a new branch.
test("tree-scene: a person and a session write a spec in the Conversation outline, with no reload", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: PROJECT, name: "A log in order" });
  const issue = await createIssue({ project: PROJECT, title: "Keep the log in order" });
  const key = issue.key;
  let loads = 0;
  page.on("load", () => {
    loads += 1;
  });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const tree = treeOf(page);

  const post =
    await test.step("1: an empty tree opens on one empty row with the caret in it, and the post is saved on leaving it", async () => {
      await expect(liveField(page)).toBeFocused();
      await expect(tree.getByRole("button")).toHaveCount(1);
      await expect(tree.getByRole("button", { name: "Menu of this row" })).toHaveCount(1);
      await page.keyboard.type(WORDS.thoughts);
      await page.keyboard.press("Escape");
      const stored = await storedNode(
        key,
        (node) => node.kind === "comment" && node.text === WORDS.thoughts,
        "the person's post"
      );
      expect(stored.parent, "the post stands at the top of the tree").toMatchObject({
        id: key,
        kind: "issue",
      });
      expect(stored.author?.[0]?.kind).toBe("user");
      await expect(rowOf(page, `comment/${stored.id}`)).toContainText(WORDS.thoughts);
      await expect(liveField(page)).toHaveCount(0);
      return stored;
    });

  const postRow = rowOf(page, `comment/${post.id}`);
  const postRef = `dispatch://${key}/comment/${post.id}`;

  const firstAsk =
    await test.step("2: the session's question appears under the post on the open page, marked as here", async () => {
      const id = await askUnder(key, postRef, WORDS.firstQuestion, ["Write order", "Clock order"]);
      const question = rowOf(page, `ask/${id}`);
      await expect(question).toContainText(WORDS.firstQuestion);
      await expect(question).toHaveAttribute("aria-level", "2");
      await expect(question).toHaveAttribute("data-tree-parent", `comment/${post.id}`);
      await expect(question).toHaveAttribute("data-tree-here", "");
      await expect(tree.locator("[data-tree-here]")).toHaveCount(1);
      await expect(question.locator("[data-tree-label] [data-node-state]")).toHaveText("Open");
      await expect(question.locator("[data-tree-label]")).not.toContainText("Architect");
      await question.locator("[data-tree-bullet]").click();
      const head = page.locator("[data-tree-menu-head]");
      await expect(head, "the menu's head names the session").toContainText("Architect");
      await expect(head).not.toContainText("session:");
      await page.keyboard.press("Escape");
      await expect(head).toHaveCount(0);
      return id;
    });

  const question = rowOf(page, `ask/${firstAsk}`);

  await test.step("3: the answer field stands under the options from the start; pressing an option chooses it and moves nothing, and Enter on it puts the caret in the field", async () => {
    const options = question.locator("label:has(> [data-ask-option])");
    await expect(options).toHaveCount(2);
    const field = question.locator("[data-ask-answer]");
    await expect(field, "the answer field stands open at load").toBeVisible();
    const before = await optionBoxes(question);
    const fieldBefore = await field.boundingBox();
    await options.filter({ hasText: "Write order" }).click();
    const write = question.getByRole("radio", { name: "Write order" });
    await expect(write).toBeChecked();
    await expect(write, "the press keeps the focus on the option, as in the Inbox").toBeFocused();
    expect(await optionBoxes(question), "the options did not move").toEqual(before);
    expect(await field.boundingBox(), "the field did not move").toEqual(fieldBefore);
    const lastOption = await options.last().boundingBox();
    expect(fieldBefore?.y ?? 0).toBeGreaterThanOrEqual(
      (lastOption?.y ?? 0) + (lastOption?.height ?? 0)
    );
    await question.getByRole("radio", { name: "Clock order" }).click();
    expect(await optionBoxes(question), "a second pick moves nothing").toEqual(before);
    await question.getByRole("radio", { name: "Write order" }).click();
    await expect(field, "a press on an option does not send the answer").toBeVisible();
    await expect(question.locator('[data-tree-label] [data-node-state="answered"]')).toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(field, "Enter on the chosen option puts the caret in the field").toBeFocused();
    await field.fill(WORDS.answer);
    await field.press("Control+Enter");
    const answered = await storedNode(
      key,
      (node) => node.kind === "ask" && node.id === firstAsk && node.answer != null,
      "the answer"
    );
    expect(answered.answer?.selected).toEqual(["Write order"]);
    expect(answered.answer?.text).toBe(WORDS.answer);
    await expect(question.locator("[data-tree-label] [data-node-state]")).toHaveText("Answered");
    await expect(rowOf(page, `ask/${firstAsk}/answer`)).toContainText("Write order");
  });

  const askRef = `dispatch://${key}/ask/${firstAsk}`;

  const requirement =
    await test.step("4: the session's requirement appears under the answer, waiting; Accept stores it settled", async () => {
      const written = await propose(key, {
        kind: "requirement",
        op: "create",
        text: WORDS.requirement,
        under: askRef,
      });
      const row = rowOf(page, nodeId(written.address));
      await expect(row).toContainText(WORDS.requirement);
      await expect(row).toHaveAttribute("data-tree-state", "proposed");
      await expect(row).toHaveAttribute("data-tree-here", "");
      await act(row, "Accept").click();
      await expect(row).toHaveAttribute("data-tree-state", "settled");
      await storedNode(
        key,
        (node) =>
          `dispatch://${node.kind}/${node.id}` === written.address && node.state === "settled",
        "the accepted requirement"
      );
      return written;
    });

  await test.step("5: the session's check appears under the requirement; the person edits it, and then accepts it", async () => {
    const written = await propose(key, {
      fields: { negative_control: "Swap the two writes." },
      kind: "check",
      op: "create",
      serves: [requirement.address],
      text: WORDS.check,
      under: requirement.address,
    });
    const row = rowOf(page, nodeId(written.address));
    await expect(row).toContainText(WORDS.check);
    await expect(row).toHaveAttribute("data-tree-parent", nodeId(requirement.address));
    await act(row, "Edit").click();
    await expect(liveField(page)).toBeFocused();
    await liveField(page).fill(WORDS.checkEdited);
    await page.keyboard.press("Escape");
    await storedNode(
      key,
      (node) =>
        `dispatch://${node.kind}/${node.id}` === written.address && node.text === WORDS.checkEdited,
      "the edited check"
    );
    await expect(row).toHaveAttribute("data-tree-state", "proposed");
    await act(row, "Accept").click();
    await storedNode(
      key,
      (node) =>
        `dispatch://${node.kind}/${node.id}` === written.address && node.state === "settled",
      "the accepted check"
    );
  });

  await test.step("6: a rejected proposal is struck through where it stands and takes a reason; a new question goes deeper; a new branch from the post", async () => {
    const rejected = await propose(key, {
      kind: "requirement",
      op: "create",
      text: WORDS.rejected,
      under: askRef,
    });
    const row = rowOf(page, nodeId(rejected.address));
    await expect(row).toContainText(WORDS.rejected);
    await act(row, "Reject").click();
    await expect(row).toHaveAttribute("data-tree-state", "rejected");
    await expect(row).toBeVisible();
    await expect(row.locator("[data-tree-label] [data-node-state]")).toHaveText("Rejected");
    await expect(row.getByRole("button", { name: /^(Accept|Edit|Reject)$/ })).toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(liveField(page)).toBeFocused();
    await page.keyboard.type(WORDS.reason);
    await page.keyboard.press("Escape");
    let reasonId: string | undefined;
    await expect
      .poll(async () => {
        reasonId = (await storedComments(key)).find((comment) => comment.body === WORDS.reason)?.id;
        return reasonId !== undefined;
      })
      .toBe(true);
    await expect(tree.getByText(WORDS.reason)).toBeVisible();
    await expect(rowOf(page, `comment/${reasonId}`)).toHaveAttribute(
      "data-tree-parent",
      nodeId(rejected.address)
    );

    const next = await askUnder(key, askRef, WORDS.nextQuestion, ["One", "Many"]);
    const nextRow = rowOf(page, `ask/${next}`);
    await expect(nextRow).toContainText(WORDS.nextQuestion);
    await expect(nextRow).toHaveAttribute("data-tree-parent", `ask/${firstAsk}`);

    await postRow.getByText(WORDS.thoughts).click();
    await page.keyboard.press("Enter");
    await expect(liveField(page)).toBeFocused();
    await page.keyboard.press("Tab");
    await page.keyboard.type(WORDS.branch);
    await page.keyboard.press("Escape");
    const branch = await storedNode(
      key,
      (node) => node.kind === "comment" && node.text === WORDS.branch,
      "the new branch"
    );
    expect(branch.parent).toMatchObject({ id: post.id, kind: "comment" });
    await expect(rowOf(page, `comment/${branch.id}`)).toHaveAttribute(
      "data-tree-parent",
      `comment/${post.id}`
    );
  });

  expect(loads, "the scene ran on one page load").toBe(1);
});
