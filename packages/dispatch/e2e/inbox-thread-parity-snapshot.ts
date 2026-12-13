import { writeFile } from "node:fs/promises";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type { BrowserContext, Locator, Page, Response, TestInfo } from "@playwright/test";
import type {
  ConversationStage,
  ConversationTurn,
  Json,
  ParityRecord,
  ParitySnapshot,
  ReversePinStage,
  Surface,
} from "./acceptance/inbox-thread-parity-compare";
import {
  conversationStageDifferences,
  isThreadRegistryRead,
  reversePinDifferences,
  threadRegistryHasTitle,
} from "./acceptance/inbox-thread-parity-compare";
import { inboxPane, selectRow } from "./inbox-pane";
import type { ParitySeed, ParityThread } from "./inbox-thread-parity-seed";
import { THREAD_SESSION } from "./inbox-threads";
import { settledState, settledValue } from "./settled";
import { expect } from "./test";

interface SnapshotWindow extends Window {
  __threadParity?: {
    selector: string;
    captured: Surface | null;
    read: () => Surface;
  };
}

export async function watchThreadSurface(
  page: Page,
  seed: ParitySeed,
  selector: string
): Promise<void> {
  await page.evaluate(
    ({ aliases, selector }) => {
      const host = window as SnapshotWindow;
      const normalize = (value: string): string => {
        let text = value.replace(/\s+/g, " ").trim();
        for (const [id, alias] of Object.entries(aliases)) text = text.replaceAll(id, alias);
        return text;
      };
      const textOf = (element: Element): string => {
        const copy = element.cloneNode(true) as Element;
        for (const time of copy.querySelectorAll("time")) time.remove();
        return normalize(copy.textContent ?? "");
      };
      const read = (): Surface => {
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        if (pane === null) throw new Error("the Inbox pane is absent");
        const bodies = [...pane.querySelectorAll(selector)];
        const owns = (node: Element) => bodies.some((body) => body === node || body.contains(node));
        const turns = [...pane.querySelectorAll("[data-inbox-thread-turn], [data-reply]")]
          .filter(owns)
          .map((node, index) => {
            const id = node.getAttribute("data-inbox-thread-turn");
            return {
              id: id === null ? `ask-reply/${index}` : (aliases[id] ?? id),
              text: textOf(node),
              unread: node.hasAttribute("data-inbox-thread-unread"),
            };
          });
        const question = bodies.find((body) =>
          body.matches("[data-ask-card], [data-ask-record], [data-inbox-approval-question]")
        );
        if (question !== undefined) {
          const root = question.cloneNode(true) as Element;
          for (const replies of root.querySelectorAll("[data-ask-thread]")) replies.remove();
          turns.unshift({ id: "question", text: textOf(root), unread: false });
        }
        const controls = [
          ...pane.querySelectorAll(
            "button, [role=button], input[type=radio], input[type=checkbox]"
          ),
        ].filter((node) => {
          if (!owns(node) && node.closest("header") === null) return false;
          return node.checkVisibility({ visibilityProperty: true });
        });
        const name = (node: Element) =>
          normalize(
            node.getAttribute("aria-label") ?? node.textContent ?? node.getAttribute("value") ?? ""
          );
        return {
          turns,
          actions: controls
            .filter((node) => !/^Show (\d+ earlier replies|fewer replies)$/.test(name(node)))
            .map((node) => ({
              name: name(node),
              disabled: node.matches(":disabled, [aria-disabled=true]"),
            })),
          folds: controls
            .filter((node) => /^Show (\d+ earlier replies|fewer replies)$/.test(name(node)))
            .map((node) => ({
              name: name(node),
              expanded: node.getAttribute("aria-expanded") === "true",
            })),
          quotes: [...pane.querySelectorAll("[data-inbox-thread-quote]")].map(textOf),
        };
      };
      const state = { captured: null as Surface | null, read, selector };
      host.__threadParity = state;
      const scan = () => {
        if (host.__threadParity !== state || state.captured !== null) {
          observer.disconnect();
          return;
        }
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const result = pane?.querySelector(selector);
        if (
          result === null ||
          result === undefined ||
          !result.checkVisibility({ visibilityProperty: true }) ||
          result.querySelector("[data-markdown-pending]") !== null
        )
          return;
        const surface = read();
        if (surface.turns.length > 0 && surface.turns.every((turn) => turn.text.length > 0))
          state.captured = surface;
      };
      const observer = new MutationObserver(() => requestAnimationFrame(scan));
      observer.observe(document, {
        subtree: true,
        attributes: true,
        childList: true,
        characterData: true,
      });
      requestAnimationFrame(scan);
    },
    { aliases: seed.aliases, selector }
  );
}

export function threadSelector(thread: ParityThread, id = thread.id): string {
  return thread.storage === "ask"
    ? `[data-inbox-thread="${id}"], [data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"], [data-testid="thread-${id}"]`
    : `[data-inbox-thread="${id}"]`;
}

export async function firstThreadSurface(page: Page): Promise<Surface> {
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (window as SnapshotWindow).__threadParity?.captured !== null &&
          (window as SnapshotWindow).__threadParity?.captured !== undefined
      )
    )
    .toBe(true);
  return page.evaluate(() => {
    const value = (window as SnapshotWindow).__threadParity?.captured;
    if (value === undefined || value === null) throw new Error("no completed thread surface");
    return value;
  });
}

export async function readThreadSurface(page: Page): Promise<Surface> {
  return settledValue("the selected thread's surface", () =>
    page.evaluate(() => {
      const state = (window as SnapshotWindow).__threadParity;
      if (state === undefined) throw new Error("thread observer not installed");
      return state.read();
    })
  );
}

export async function openParityThread(
  page: Page,
  seed: ParitySeed,
  thread: ParityThread
): Promise<Surface> {
  await watchThreadSurface(page, seed, threadSelector(thread));
  await selectRow(page, thread.row);
  return firstThreadSurface(page);
}

export function waitForRegistryTitle(
  page: Page,
  session: string,
  title: string
): Promise<Response> {
  return page.waitForResponse(
    async (response) =>
      response.request().method() === "GET" &&
      response.ok() &&
      isThreadRegistryRead(new URL(response.url()), session) &&
      threadRegistryHasTitle(await response.json(), session, title)
  );
}

export async function expandThread(page: Page): Promise<void> {
  const pane = inboxPane(page);
  const fold = pane.getByRole("button", { name: /^Show \d+ earlier repl/ });
  const state = await settledState("the thread fold", [
    ["folded", fold],
    ["expanded", pane.getByRole("button", { name: "Show fewer replies", exact: true })],
    [
      "no-fold",
      pane
        .locator(
          "[data-inbox-thread]:not(:has(button[aria-controls])), [data-ask-thread]:not(:has(button[aria-controls]))"
        )
        .first(),
    ],
  ]);
  if (state === "folded") await fold.click();
}

/** Opens the selected conversation's fold, and answers for a pane that draws no conversation. */
async function expandConversation(page: Page): Promise<void> {
  const pane = inboxPane(page);
  const fold = pane.getByRole("button", { name: /^Show \d+ earlier repl/ });
  const state = await settledState("the selected conversation's fold", [
    ["folded", fold],
    ["expanded", pane.getByRole("button", { name: "Show fewer replies", exact: true })],
    ["no-fold", pane.locator("[data-inbox-thread]:not(:has(button[aria-controls]))").first()],
    ["absent", page.locator("main:not(:has([data-inbox-thread]))")],
  ]);
  if (state === "folded") await fold.click();
}

export async function writeParity(
  info: TestInfo,
  records: ParityRecord[],
  updates: ParitySnapshot["updates"] = []
): Promise<void> {
  const snapshot: ParitySnapshot = {
    schema: 1,
    fixture: "inbox-thread-parity-1",
    records,
    updates,
  };
  const path = info.outputPath("parity.json");
  await writeFile(path, `${JSON.stringify(snapshot, null, 2)}\n`);
  await info.attach("Inbox thread parity", { path, contentType: "application/json" });
}

export async function showReplyBox(page: Page): Promise<Locator> {
  const pane = inboxPane(page);
  const box = pane.getByRole("textbox", { name: /^(Reply|Comment)$/ }).first();
  const write = pane.getByRole("button", { name: /^(Write a reply|Reply)$/ }).first();
  const state = await settledState("the thread's reply composer", [
    ["box", box],
    ["closed", write],
  ]);
  if (state === "closed") await write.click();
  await expect(box).toBeVisible();
  return box;
}

export async function readAskMenu(page: Page): Promise<Json[]> {
  const pane = inboxPane(page);
  const trigger = pane.locator("[data-ask-menu-button]").first();
  const state = await settledState("the selected question's action menu", [
    ["offered", trigger],
    ["settled", pane.locator("[data-ask-record], [data-inbox-approval-question]").first()],
  ]);
  if (state === "settled") return [];
  await trigger.click();
  const menu = page.locator("[data-ask-menu]");
  await expect(menu).toBeVisible();
  const items = await menu.locator("[data-ask-menu-item]").evaluateAll((nodes) =>
    nodes.map((node) => ({
      action: node.getAttribute("data-ask-menu-item"),
      name: node.textContent?.replace(/\s+/g, " ").trim() ?? "",
      disabled: node.matches(":disabled, [aria-disabled=true]"),
    }))
  );
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  return items;
}

export function normalizedJson(value: unknown, aliases: Record<string, string>): Json {
  const text = JSON.stringify(value);
  let normalized = text;
  for (const [id, alias] of Object.entries(aliases)) normalized = normalized.replaceAll(id, alias);
  return JSON.parse(normalized) as Json;
}

export function watchReplyView(
  page: Page,
  id: string,
  aliases: Record<string, string>
): { seen: boolean; block: Json; pending: Promise<void>[] } {
  const state = { seen: false, block: null as Json, pending: [] as Promise<void>[] };
  page.on("response", (response) => {
    if (
      response.request().method() !== "GET" ||
      response.status() !== 200 ||
      !/\/api\/v1\/(comments\/|issues\/[^/]+\/comments|artifacts\/[^/]+\/comments)/.test(
        new URL(response.url()).pathname
      )
    )
      return;
    state.pending.push(
      response.json().then((value: unknown) => {
        const visit = (node: unknown): void => {
          if (node === null || typeof node !== "object") return;
          if (Array.isArray(node)) {
            for (const child of node) visit(child);
            return;
          }
          const row = node as Record<string, unknown>;
          if (row.id === id && "reply_block" in row) {
            state.seen = true;
            state.block = normalizedJson(row.reply_block, aliases);
          }
          for (const child of Object.values(row)) visit(child);
        };
        visit(value);
      })
    );
  });
  return state;
}

export async function watchUpdate(page: Page, text: string, present = true): Promise<void> {
  await page.evaluate(
    ({ text, present }) => {
      const host = window as Window & { __parityUpdate?: { at: number | null } };
      const state = { at: null as number | null };
      host.__parityUpdate = state;
      const observer = new MutationObserver(() => {
        const found = [
          ...document.querySelectorAll(
            "#inbox-pane [data-inbox-thread-turn], #inbox-pane [data-reply]"
          ),
        ].some((node) => node.textContent?.includes(text));
        if (found !== present) return;
        requestAnimationFrame(() => {
          state.at = Date.now();
          observer.disconnect();
        });
      });
      observer.observe(document, { childList: true, subtree: true, characterData: true });
    },
    { text, present }
  );
}

export async function updateDelay(page: Page, answeredAt: number): Promise<number> {
  await page.waitForFunction(
    () => (window as Window & { __parityUpdate?: { at: number | null } }).__parityUpdate?.at != null
  );
  // The observer stops after storing this timestamp, so the awaited value cannot change.
  const drawnAt = await page.evaluate(
    () => (window as Window & { __parityUpdate?: { at: number | null } }).__parityUpdate?.at
  );
  if (drawnAt === null || drawnAt === undefined) throw new Error("the live change never appeared");
  return Math.max(0, drawnAt - answeredAt);
}

interface ReadMessage {
  id: string;
  tree: unknown;
  deletedAt: string | null;
  editedAt: string | null;
  deliveries: unknown[];
}

function field(value: unknown, name: string): unknown {
  return value !== null && typeof value === "object" && name in value
    ? Object.getOwnPropertyDescriptor(value, name)?.value
    : undefined;
}

function text(value: unknown): string | null {
  return typeof value === "string" ? value : null;
}

function readMessage(value: unknown): ReadMessage {
  const id = text(field(value, "id"));
  if (id === null) throw new Error("the conversation read answered a message without an id");
  const deliveries = field(value, "deliveries");
  return {
    id,
    tree: field(value, "body_tree"),
    deletedAt: text(field(value, "deleted_at")),
    editedAt: text(field(value, "edited_at")),
    deliveries: Array.isArray(deliveries) ? deliveries : [],
  };
}

/** The words a display tree renders, in order: the server's own reading of the stored text. */
function renderedWords(node: unknown): string {
  if (field(node, "type") === "text") return text(field(node, "text")) ?? "";
  const content = field(node, "content");
  return Array.isArray(content) ? content.map(renderedWords).join(" ") : "";
}

/** `withdrawnFromSession`'s rule over the server's attempts: the latest one to the session. */
function withdrawnFor(deliveries: unknown[], session: string): boolean {
  const latest = deliveries.filter((attempt) => field(attempt, "session_id") === session).at(-1);
  return text(field(latest, "withdrawn_at")) !== null;
}

/**
 * What the reader signed into `context` is owed for the conversation now: whether their own Inbox
 * lists its row, and the conversation read Dispatch answers them, each message with its unread
 * mark from that row.
 */
export async function readAuthoritativeConversation(
  context: BrowserContext,
  reader: string,
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<ConversationStage["authoritative"]> {
  const alias = (id: string) => aliases[id] ?? id;
  const listed = await context.request.get("/api/v1/me/replies?kind=agent&state=inbox");
  expect(listed.status()).toBe(200);
  const rows = field(await listed.json(), "rows");
  const row = (Array.isArray(rows) ? rows : []).find(
    (candidate) => field(candidate, "thread_id") === thread.id
  );
  const unreadIds = field(row, "unread_reply_ids");
  const unread = new Set(
    Array.isArray(unreadIds) ? unreadIds.filter((id) => text(id) !== null) : []
  );
  const response = await context.request.get(`/api/v1/messages/${thread.id}`, {
    headers: { "Dispatch-Trees": "1" },
  });
  const answer: unknown = await response.json();
  const replies = field(answer, "replies");
  const messages =
    response.status() === 200
      ? [field(answer, "message"), ...(Array.isArray(replies) ? replies : [])].map(readMessage)
      : [];
  return {
    reader,
    root: alias(thread.id),
    admitted: row !== undefined,
    status: response.status(),
    code: response.status() === 200 ? null : text(field(answer, "code")),
    turns: messages.map(
      (message): ConversationTurn => ({
        id: alias(message.id),
        body:
          message.deletedAt === null ? renderedWords(message.tree).replace(/\s+/g, " ").trim() : "",
        deleted: message.deletedAt !== null,
        edited: message.editedAt !== null && message.deletedAt === null,
        withdrawn: withdrawnFor(message.deliveries, THREAD_SESSION.session_id),
        unread: unread.has(message.id),
      })
    ),
  };
}

/** What the Inbox pane draws for the conversation row `thread.row`, as the page's own reader. */
export async function readDrawnConversation(
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<ConversationStage["drawn"]> {
  return page.evaluate(
    async ({ row, aliases }) => {
      const whoami: unknown = await (await fetch("/auth/whoami")).json();
      const login =
        typeof whoami === "object" && whoami !== null && "login" in whoami ? whoami.login : null;
      const alias = (id: string) => aliases[id] ?? id;
      const words = (node: Element) => (node.textContent ?? "").replace(/\s+/g, " ").trim();
      const pane = document.querySelector('[data-testid="inbox-pane"]');
      const body = pane?.querySelector("[data-inbox-thread]") ?? null;
      const fold = [...(pane?.querySelectorAll("button") ?? [])].find((button) =>
        /^Show (\d+ earlier replies|fewer replies)$/.test(words(button))
      );
      const turns = [...(body?.querySelectorAll("[data-inbox-thread-turn]") ?? [])].map((node) => {
        const copy = node.cloneNode(true) as Element;
        const byline = copy.firstElementChild;
        const deleted = copy.querySelector("[data-post-deleted]") !== null;
        const withdrawn = copy.querySelector('[data-testid="agent-reply-withdrawn"]') !== null;
        const edited = byline !== null && /(^|\W)edited(\W|$)/.test(words(byline));
        byline?.remove();
        for (const note of copy.querySelectorAll(
          '[data-testid="agent-reply-withdrawn"], [data-testid="agent-reply-accepted"]'
        ))
          note.closest("p")?.remove();
        return {
          id: alias(node.getAttribute("data-inbox-thread-turn") ?? ""),
          body: deleted ? "" : words(copy),
          deleted,
          edited,
          withdrawn,
          unread: node.hasAttribute("data-inbox-thread-unread"),
        };
      });
      const pending = pane?.querySelector('[aria-busy="true"], [data-markdown-pending]') != null;
      const selected =
        document.querySelector(`[data-inbox-row="${row}"][data-inbox-selected="true"]`) !== null;
      return {
        reader: typeof login === "string" ? login : "",
        root: body === null ? null : alias(body.getAttribute("data-inbox-thread") ?? ""),
        selected,
        unavailable: selected && !pending && turns.length === 0,
        pending,
        expanded: fold === undefined || fold.getAttribute("aria-expanded") === "true",
        turns,
      };
    },
    { row: thread.row, aliases }
  );
}

/**
 * One stage of the named correction: the reader's authoritative read and the pane, read together
 * until they agree or the bound passes. The last pair is returned either way, with whether it
 * agreed, so the row writes the evidence of a stage that never agreed before it fails.
 */
export async function recordConversationStage(
  key: string,
  page: Page,
  context: BrowserContext,
  reader: string,
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<{ stage: ConversationStage; agreed: boolean }> {
  let stage: ConversationStage | undefined;
  const read = async () => {
    await expandConversation(page);
    const authoritative = await readAuthoritativeConversation(context, reader, thread, aliases);
    stage = { key, authoritative, drawn: await readDrawnConversation(page, thread, aliases) };
    return conversationStageDifferences(stage, "alice", aliases[thread.id] ?? thread.id);
  };
  const agreed = await expect
    .poll(read, { timeout: 15_000 })
    .toEqual([])
    .then(
      () => true,
      () => false
    );
  if (stage === undefined) throw new Error(`the ${key} stage was never read`);
  return { stage, agreed };
}

/**
 * One check of the candidate's page against the build its API is pinned to: that build's
 * authoritative read, the pane, and whether the pane says a release is in progress, read together
 * until they meet `reversePinDifferences` or the bound passes. The last reading is returned with
 * whether it agreed, so the row writes the evidence before it fails.
 */
export async function recordReversePinStage(
  key: string,
  page: Page,
  context: BrowserContext,
  thread: ParityThread,
  aliases: Record<string, string>,
  upstream: ReversePinStage["upstream"],
  answer: ReversePinStage["answer"]
): Promise<{ entry: ReversePinStage; agreed: boolean }> {
  let entry: ReversePinStage | undefined;
  const read = async () => {
    await expandConversation(page);
    const authoritative = await readAuthoritativeConversation(context, "alice", thread, aliases);
    const drawn = await readDrawnConversation(page, thread, aliases);
    const release = await inboxPane(page)
      .getByRole("status")
      .filter({ hasText: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
      .isVisible();
    entry = { key, upstream, answer, release, stage: { key, authoritative, drawn } };
    return reversePinDifferences(entry, aliases[thread.id] ?? thread.id);
  };
  const agreed = await expect
    .poll(read, { timeout: 15_000 })
    .toEqual([])
    .then(
      () => true,
      () => false
    );
  if (entry === undefined) throw new Error(`the ${key} check was never read`);
  return { entry, agreed };
}
