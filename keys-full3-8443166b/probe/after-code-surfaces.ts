import type {} from "../web/src/features/doc/editor";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import {
  createPriority, getAsk, getBroadcast, getComment, getMessage,
  listAgentMessages,
} from "./api";
import { pressMenuItem } from "./ask-card";
import { barAction, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { semantics, type ReadNode, type Semantic } from "./after-code-semantics";
import { expect, type Locator, type Page, test } from "./test";
import { ANCHOR, type BoxWorld, SESSION } from "./writing-boxes";

export const boxes = [
  "comment", "reply", "ask answer", "decline note", "reason",
  "broadcast", "message", "agent live composer",
] as const;
export type Box = (typeof boxes)[number];
export const trees = { headers: { "Dispatch-Trees": "1" } } as const;

export async function openBox(page: Page, world: BoxWorld, box: Box) {
  let field: Locator;
  let scope: Locator;
  if (box === "agent live composer") {
    await page.goto(`/agents/${SESSION.session_id}/live`);
    scope = page.getByTestId("agent-composer");
    field = scope.locator("textarea");
  } else if (box === "ask answer" || box === "decline note") {
    await page.goto("/");
    scope = await askCard(page, world.ask);
    if (box === "decline note") {
      await pressMenuItem(scope, "decline");
      scope = page.getByRole("dialog", { name: "Decline to answer" });
      field = scope.getByRole("textbox", { name: "Note (optional)" });
    } else {
      field = scope.locator("[data-ask-answer]");
      await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
    }
  } else if (box === "broadcast") {
    await page.goto("/agents");
    await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
    scope = page.getByRole("region", { name: "Broadcast" });
    field = scope.getByRole("textbox", { name: "Broadcast message" });
  } else if (box === "message") {
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${world.host}/threads`);
    await page.getByRole("button", { exact: true, name: "New thread" }).click();
    await page.locator(`[data-thread-party="session:${SESSION.session_id}"]`).click();
    scope = page.locator('[data-thread-box="new"]');
    field = scope.getByRole("textbox", { exact: true, name: "Message" });
  } else if (box === "reply") {
    await openSpec(page, world.host, ANCHOR);
    const card = page.locator(`[data-margin-item="${world.anchored}"]`);
    await card.getByRole("button", { expanded: false }).first().click();
    scope = card.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Reply" });
  } else if (box === "reason") {
    await openSpec(page, world.host, ANCHOR);
    await selectEditorText(page, ANCHOR);
    await barAction(page, "Suggest");
    scope = page.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Reason" });
    await scope.getByRole("textbox", { name: "Replacement" }).fill("A revised anchor paragraph.");
  } else {
    await page.goto(`/issues/${world.host}/conversation`);
    scope = page.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Comment" });
  }
  await expect(field).toBeVisible();
  return { field, scope };
}

export async function caret(field: Locator, at: number) {
  await field.focus();
  await field.evaluate((element, offset) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    if (offset > element.value.length) throw new Error("The frozen caret is outside its body");
    element.setSelectionRange(offset, offset);
  }, at);
}

export function textareaState(field: Locator) {
  return field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return {
      text: element.value,
      selection: [element.selectionStart, element.selectionEnd] as [number, number],
      focused: document.activeElement === element,
    };
  });
}

export async function trustedPress(field: Locator, key: string) {
  const observation = await field.evaluateHandle((element, key) => {
    const expected = key.split("+").at(-1)?.toLowerCase();
    const events: { key: string; trusted: boolean; shift: boolean; control: boolean; meta: boolean }[] = [];
    const listener = (event: KeyboardEvent) => {
      if (event.target !== element || event.key.toLowerCase() !== expected) return;
      events.push({
        key: event.key, trusted: event.isTrusted, shift: event.shiftKey,
        control: event.ctrlKey, meta: event.metaKey,
      });
    };
    window.addEventListener("keydown", listener, true);
    return { events, stop: () => window.removeEventListener("keydown", listener, true) };
  }, key);
  try {
    await field.press(key);
    const events = await observation.evaluate(({ events }) => events);
    expect(events, `${key}: one actual browser keydown`).toHaveLength(1);
    expect(events[0].trusted, `${key}: trusted keydown`).toBe(true);
    return events[0];
  } finally {
    await observation.evaluate(({ stop }) => stop());
    await observation.dispose();
  }
}

export async function parserReady(field: Locator) {
  // This is the existing one-markdown-engine row's observable parser-ready boundary, not a
  // first-key timing assertion. A parser that never becomes usable still fails the precondition.
  await expect.poll(async () => {
    await field.fill("- one\n- two");
    await caret(field, 11);
    await field.press("Tab");
    return field.inputValue();
  }, { message: "The existing list-key readiness witness must act before class keys" })
    .toBe("- one\n  - two");
}

export interface Stored {
  readonly text: string;
  readonly tree: ReadNode;
  readonly route: string;
}

export async function submitBox(page: Page, field: Locator, world: BoxWorld, box: Box): Promise<Stored> {
  const endpoint = box === "ask answer" ? `/asks/${world.ask}/answer`
    : box === "decline note" ? `/asks/${world.ask}/decline`
      : box === "broadcast" ? "/broadcasts"
        : box === "message" || box === "agent live composer" ? "/messages" : "/comments";
  const answer = page.waitForResponse((response) =>
    response.request().method() === "POST" && new URL(response.url()).pathname.endsWith(endpoint));
  await trustedPress(field, box === "agent live composer" ? "Enter" : "ControlOrMeta+Enter");
  const response = await answer;
  expect(response.ok(), await response.text()).toBe(true);
  const result = await response.json() as { id: string };
  let stored: Stored;
  if (box === "ask answer" || box === "decline note") {
    const { ask } = await getAsk(world.ask, trees);
    if (box === "ask answer") {
      if (!ask.answer) throw new Error("The actual answer has no stored record");
      stored = { text: ask.answer.text, tree: ask.answer.text_tree as ReadNode, route: `GET /asks/${world.ask}` };
    } else {
      if (!ask.resolution) throw new Error("The actual decline has no stored record");
      stored = { text: ask.resolution.reason, tree: ask.resolution.reason_tree as ReadNode, route: `GET /asks/${world.ask}` };
    }
  } else if (box === "broadcast") {
    const row = await getBroadcast(result.id, trees);
    stored = { text: row.body, tree: row.body_tree as ReadNode, route: `GET /broadcasts/${result.id}` };
  } else if (box === "agent live composer") {
    const messages = await listAgentMessages(SESSION.session_id, trees);
    const row = messages.flatMap(({ message, replies }) => [message, ...(replies ?? [])])
      .find(({ id }) => id === result.id);
    if (!row) throw new Error("The sent agent message has no durable API read-back");
    stored = { text: row.body, tree: row.body_tree as ReadNode, route: `GET /agents/${SESSION.session_id}/messages` };
  } else if (box === "message") {
    const { message } = await getMessage(world.host, result.id, trees);
    stored = { text: message.body, tree: message.body_tree as ReadNode, route: `GET /issues/${world.host}/messages/${result.id}` };
  } else {
    const { comment } = await getComment(result.id, trees);
    stored = { text: comment.body, tree: comment.body_tree as ReadNode, route: `GET /comments/${result.id}` };
  }
  if (!stored.tree) throw new Error(`${stored.route} omitted Dispatch-Trees: 1's required reading`);
  return stored;
}

export async function browserReader(page: Page) {
  await page.addInitScript(() => { window.__dispatchEditorHandles = new WeakMap(); });
  const priority = await createPriority({ owner: "alice", title: "Stored key reading", description: "Reader." });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("Reader.");
  await expect.poll(() => editor.evaluate((element) => window.__dispatchEditorHandles?.has(element) === true)).toBe(true);
  return async (markdown: string) => editor.evaluate((element, markdown) => {
    const handle = window.__dispatchEditorHandles?.get(element);
    if (!handle) throw new Error("The browser reader has no actual editor handle");
    handle.setMarkdown(markdown);
    return handle.view.state.doc.toJSON() as ReadNode;
  }, markdown);
}

export function oracle(markdown: readonly string[]): Semantic[] {
  return JSON.parse(execFileSync("node", [fileURLToPath(new URL("./commonmark-oracle.cjs", import.meta.url))], {
    encoding: "utf8", input: JSON.stringify(markdown), timeout: 20_000,
  }));
}

export function askReading(markdown: string): { structure: Semantic; [reader: string]: unknown } {
  return JSON.parse(execFileSync("bun", [fileURLToPath(new URL("./after-code-ask-readers.ts", import.meta.url))], {
    encoding: "utf8", input: JSON.stringify(markdown), timeout: 20_000,
  }));
}

export async function assertStored(stored: Stored, intended: string, read: (text: string) => Promise<ReadNode>) {
  const [expected] = oracle([intended]);
  const browser = semantics(await read(stored.text));
  const server = semantics(stored.tree);
  const asks = askReading(stored.text);
  const record = { ...stored, intended, expected, browser, server, asks };
  await test.info().attach("stored-reader-record", { body: JSON.stringify(record, null, 2), contentType: "application/json" });
  expect(oracle([stored.text])[0], "The actual save keeps the key's code/list ownership and words").toEqual(expected);
  expect(browser, "The built browser parses the stored bytes as CommonMark reads the key output").toEqual(expected);
  expect(server, "Go serves the stored bytes with the intended kind, holder and words").toEqual(expected);
  expect(asks.structure, "The actual CLI/AskGate syntax reading keeps the stored ownership").toEqual(expected);
  for (const reader of ["questionBlocks", "askBlocks", "newAsks", "readAskBlocks", "askBlockNodes"]) {
    expect(asks[reader], `${reader}: these frozen list-only outputs declare no asks`).toEqual([]);
  }
  return { browser, server, ask: asks.structure };
}

