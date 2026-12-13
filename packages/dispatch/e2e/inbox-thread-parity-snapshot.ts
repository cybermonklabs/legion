import { writeFile } from "node:fs/promises";
import type { Locator, Page, TestInfo } from "@playwright/test";
import type {
  Json,
  ParityRecord,
  ParitySnapshot,
  Surface,
} from "./acceptance/inbox-thread-parity-compare";
import { inboxPane, selectRow } from "./inbox-pane";
import type { ParitySeed, ParityThread } from "./inbox-thread-parity-seed";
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
