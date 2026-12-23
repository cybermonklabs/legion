import { expect, type Locator, type Page } from "@playwright/test";

import { EDITOR_SELECTOR } from "../web/src/features/doc/editor-attributes";
import type { ConversationPosts } from "./doc-links-seed";
import { connectedDot, documentEditor } from "./editor";
import { conversationTurn } from "./reference-surfaces";
import { settledState } from "./settled";

export interface Drawn {
  readonly text: string;
  readonly label: string | null;
  readonly title: string | null;
  readonly target: string | null;
  readonly href: string | null;
  readonly missing: boolean;
}

export interface DocLink {
  readonly written: string | null;
  readonly anchor: Drawn;
  readonly title: Drawn | null;
}

export interface Pointer extends Drawn {
  readonly kind: "link" | "title";
}

export interface EditorDrawing {
  readonly at: number;
  readonly links: DocLink[];
  readonly margin: Record<string, MarginCard> | null;
  readonly pointers: Pointer[];
}

export interface DrawingRecorder {
  (): Promise<EditorDrawing[]>;
  readonly clocks: {
    readonly process_before: number;
    readonly page: number;
    readonly process_after: number;
    readonly page_minus_process_ms: { readonly minimum: number; readonly maximum: number };
  };
}

export type PostKind = keyof ConversationPosts;

export const POST_KINDS: readonly PostKind[] = ["comment", "ask", "message"];

function mountedEditor(page: Page): Locator {
  return page.locator(EDITOR_SELECTOR);
}

function docLinksIn(root: Element): DocLink[] {
  const drawn = (element: Element): Drawn => {
    // This runs in the page, where `getAttribute` is the DOM's read, not Playwright's: the
    // snapshot is one instant's drawing by design, and the caller settles the page first, polls
    // it inside a bounded wait, or records a snapshot at each change.
    const linkTarget = element.getAttribute("data-dispatch-href");
    // The fallback reads the same element in the same synchronous call, so no drawing can land
    // between this read and the one above: both answer for one instant.
    const knownTarget = linkTarget ?? element.getAttribute("data-dispatch-ref");
    return {
      href: element.getAttribute("href"),
      label: element.getAttribute("aria-label"),
      missing: element.hasAttribute("data-dispatch-missing"),
      target: knownTarget ?? element.getAttribute("data-dispatch-missing"),
      text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
      title: element.getAttribute("title"),
    };
  };
  const links: DocLink[] = [];
  for (const paragraph of Array.from(root.querySelectorAll("p"))) {
    const slot = paragraph.closest('[contenteditable="false"]');
    if (slot !== null && slot !== root) continue;
    const anchor = paragraph.querySelector("[data-dispatch-href]:not(.dispatch-reference)");
    if (anchor === null) continue;
    const title = paragraph.querySelector(".dispatch-reference");
    links.push({
      anchor: drawn(anchor),
      title: title === null ? null : drawn(title),
      written: anchor.getAttribute("data-dispatch-href"),
    });
  }
  return links;
}

export function readDocLinks(page: Page): Promise<DocLink[]> {
  return mountedEditor(page).evaluate(docLinksIn);
}

function pointersIn(root: Element): Pointer[] {
  const found: Pointer[] = [];
  const selector = ".dispatch-reference, [data-dispatch-ref], [data-dispatch-missing]";
  const mark = "[data-dispatch-href]:not(.dispatch-reference)";
  for (const element of Array.from(root.querySelectorAll(selector))) {
    const paragraph = element.closest("p");
    const slot = paragraph?.closest('[contenteditable="false"]') ?? null;
    const ownText = slot === null || slot === root;
    if (paragraph !== null && ownText && paragraph.querySelector(mark) !== null) continue;
    // As in `docLinksIn`, this runs in the page and `getAttribute` is the DOM's read: each
    // pointer is one instant's drawing, which the caller settles, polls, or records at a change.
    const linkTarget = element.getAttribute("data-dispatch-href");
    // Read in the same synchronous call as the line above, so no drawing can land between the
    // two reads and the fallback answers for the same instant.
    const knownTarget = linkTarget ?? element.getAttribute("data-dispatch-ref");
    found.push({
      href: element.getAttribute("href"),
      kind: element.classList.contains("dispatch-reference") ? "title" : "link",
      label: element.getAttribute("aria-label"),
      missing: element.hasAttribute("data-dispatch-missing"),
      target: knownTarget ?? element.getAttribute("data-dispatch-missing"),
      text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
      title: element.getAttribute("title"),
    });
  }
  return found;
}

export function readPointers(page: Page): Promise<Pointer[]> {
  return mountedEditor(page).evaluate(pointersIn);
}

export async function recordDrawings(
  page: Page,
  { margin = false }: { readonly margin?: boolean } = {}
): Promise<DrawingRecorder> {
  const key = "__cDocLinksDrawings_c3edb144";
  const install = (
    linksIn: typeof docLinksIn,
    refsIn: typeof pointersIn,
    cardsIn: typeof marginCardsIn | null,
    selector: string,
    name: string
  ): number => {
    const state = window as unknown as Record<string, (() => EditorDrawing[]) | undefined>;
    if (state[name] !== undefined)
      throw new Error("the editor drawing recorder is already running");
    const roots = document.querySelectorAll(selector);
    if (roots.length !== 1) {
      throw new Error(`the document editor matches ${roots.length} elements, not one`);
    }
    const root = roots.item(0);
    const everything = { attributes: true, characterData: true, childList: true, subtree: true };
    const sheet = 'aside[data-margin-sheet][aria-label="Review margin"]';
    const drawings: EditorDrawing[] = [];
    let previous = "";
    let frame: number | null = null;
    let observedSheet: Element | null = null;
    const observer = new MutationObserver(() => {
      if (frame !== null) return;
      frame = requestAnimationFrame(() => {
        frame = null;
        snapshot();
      });
    });
    const snapshot = () => {
      if (cardsIn !== null) {
        const now = document.querySelector(sheet);
        if (now !== null && now !== observedSheet) {
          observer.observe(now, everything);
          observedSheet = now;
        }
      }
      const links = linksIn(root);
      const pointers = refsIn(root);
      const cards = cardsIn === null ? null : cardsIn();
      const json = JSON.stringify({ links, margin: cards, pointers });
      if (json === previous) return;
      drawings.push({ at: Date.now(), links, margin: cards, pointers });
      previous = json;
    };
    const pageAt = Date.now();
    snapshot();
    observer.observe(root, everything);
    if (cardsIn !== null) {
      const parent = document.querySelector(sheet)?.parentElement ?? null;
      if (parent !== null) observer.observe(parent, { childList: true });
    }
    state[name] = () => {
      snapshot();
      observer.disconnect();
      if (frame !== null) cancelAnimationFrame(frame);
      Reflect.deleteProperty(state, name);
      return drawings;
    };
    return pageAt;
  };
  const processBefore = Date.now();
  const pageAt = await page.evaluate<number>(
    `(${install})(${docLinksIn}, ${pointersIn}, ${margin ? marginCardsIn : null}, ` +
      `${JSON.stringify(EDITOR_SELECTOR)}, ${JSON.stringify(key)})`
  );
  const processAfter = Date.now();
  let stopped: Promise<EditorDrawing[]> | undefined;
  const stop = () => {
    // `??=` asks only whether this recording was collected already, never what the page shows:
    // the first call takes the last snapshot, disconnects the observer and answers the history,
    // and every later call answers that same promise, so the cleanup runs once.
    stopped ??= page.evaluate((name) => {
      const state = window as unknown as Record<string, (() => EditorDrawing[]) | undefined>;
      const recorder = state[name];
      if (recorder === undefined) throw new Error("the editor drawing recorder is not running");
      return recorder();
    }, key);
    return stopped;
  };
  return Object.assign(stop, {
    clocks: {
      page: pageAt,
      page_minus_process_ms: {
        maximum: pageAt - processBefore,
        minimum: pageAt - processAfter,
      },
      process_after: processAfter,
      process_before: processBefore,
    },
  });
}

export function readPostLinks(page: Page, kind: PostKind, id: string): Promise<Drawn[]> {
  return conversationTurn(page, kind, id).evaluate((turn): Drawn[] => {
    const found: Drawn[] = [];
    const selector = "[data-dispatch-ref], [data-dispatch-missing]";
    for (const element of Array.from(turn.querySelectorAll(selector))) {
      if (element.closest("[data-markdown-preview]") !== null) continue;
      found.push({
        href: element.getAttribute("href"),
        label: element.getAttribute("aria-label"),
        missing: element.hasAttribute("data-dispatch-missing"),
        target:
          element.getAttribute("data-dispatch-ref") ??
          element.getAttribute("data-dispatch-missing"),
        text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
        title: element.getAttribute("title"),
      });
    }
    return found;
  });
}

export async function openDocument(page: Page, issue: string, links: number): Promise<void> {
  await page.goto(`/issues/${issue}/spec`);
  await expect(documentEditor(page)).toBeVisible({ timeout: 60_000 });
  await expect(connectedDot(page)).toHaveText("connected", { timeout: 60_000 });
  await expect
    .poll(async () => (await readDocLinks(page)).length, {
      message: `the document view of ${issue} draws its ${links} link paragraphs`,
      timeout: 60_000,
    })
    .toBe(links);
}

export async function expectPostsUnmounted(page: Page, posts: ConversationPosts): Promise<void> {
  for (const kind of POST_KINDS) {
    await expect(conversationTurn(page, kind, posts[kind]), `the ${kind} post`).toHaveCount(0);
  }
}

export async function openConversation(page: Page, posts: ConversationPosts): Promise<void> {
  await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
  const card = conversationTurn(page, "comment", posts.comment);
  const collapse = card.getByRole("button", { name: "Collapse thread" });
  const expand = card.getByRole("button", { name: "Expand thread" });
  const thread = await settledState("the Conversation comment's card", [
    ["open", collapse],
    ["shut", expand],
  ]);
  if (thread === "shut") await expand.click();
  await expect(collapse).toBeVisible();
  for (const kind of POST_KINDS) {
    const turn = conversationTurn(page, kind, posts[kind]);
    await expect(turn, `the ${kind} post`).toHaveCount(1);
    await turn.scrollIntoViewIfNeeded();
    await expect(turn, `the ${kind} post on screen`).toBeInViewport();
  }
}

export function marginState(page: Page): Promise<"open" | "shut"> {
  return settledState("the review margin", [
    ["open", page.getByRole("button", { exact: true, name: "Hide margin" })],
    ["shut", page.getByRole("button", { exact: true, name: "Show margin" })],
  ]);
}

export interface MarginCard {
  readonly question: string;
  readonly options: readonly string[];
  readonly optionTitles: readonly (readonly Drawn[])[];
  readonly thread: readonly string[] | null;
}

function marginCardsIn(): Record<string, MarginCard> {
  const margin = document.querySelector('aside[data-margin-sheet][aria-label="Review margin"]');
  if (margin === null) return {};
  const words = (element: Element | null | undefined) =>
    (element?.textContent ?? "").replace(/\s+/g, " ").trim();
  const drawn = (element: Element): Drawn => {
    // This runs in the page, where `getAttribute` is the DOM's read, not Playwright's, and the
    // fallback below reads the same element in the same synchronous call. The card is one
    // instant's drawing by design; the caller settles the page, polls, or records each change.
    const knownTarget = element.getAttribute("data-dispatch-ref");
    return {
      href: element.getAttribute("href"),
      label: element.getAttribute("aria-label"),
      missing: element.hasAttribute("data-dispatch-missing"),
      target: knownTarget ?? element.getAttribute("data-dispatch-missing"),
      text: words(element),
      title: element.getAttribute("title"),
    };
  };
  const cards: Record<string, MarginCard> = {};
  for (const card of Array.from(margin.querySelectorAll('[data-margin-section="needs-you"]'))) {
    const id = card.getAttribute("data-margin-item") ?? "";
    const rows = Array.from(card.querySelectorAll(`input[name="ask-${id}"]`)).flatMap((input) => {
      const row = input.closest("label");
      return row === null ? [] : [row];
    });
    const thread = card.querySelector(`[data-testid="thread-${id}"]`);
    const references = "[data-dispatch-ref], [data-dispatch-missing]";
    cards[id] = {
      optionTitles: rows.map((row) => Array.from(row.querySelectorAll(references)).map(drawn)),
      options: rows.map((row) => words(row)),
      question: words(card.querySelector("[data-ask-question]")),
      thread:
        thread === null
          ? null
          : Array.from(thread.querySelectorAll("li[data-reply]")).map((reply) =>
              words(reply.firstElementChild)
            ),
    };
  }
  return cards;
}

export function readMarginCards(page: Page): Promise<Record<string, MarginCard>> {
  return page.evaluate(marginCardsIn);
}

export async function setHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hide) => {
    if (hide) {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    } else {
      Reflect.deleteProperty(document, "visibilityState");
    }
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

const ANY_UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g;

export function normalizerOf(
  tokens: Readonly<Record<string, string>>
): (value: unknown) => unknown {
  const ids = Object.keys(tokens).sort((a, b) => b.length - a.length);
  const written = new Map<string, string>();
  const text = (value: string): string => {
    const kept = written.get(value);
    if (kept !== undefined) return kept;
    let replaced = value;
    for (const id of ids) replaced = replaced.split(id).join(tokens[id] ?? id);
    written.set(value, replaced);
    return replaced;
  };
  const walk = (value: unknown): unknown => {
    if (typeof value === "string") return text(value);
    if (Array.isArray(value)) return value.map(walk);
    if (typeof value === "object" && value !== null) {
      return Object.fromEntries(Object.entries(value).map(([key, one]) => [text(key), walk(one)]));
    }
    return value;
  };
  return walk;
}

export function unknownIds(written: unknown): string[] {
  return [...new Set(JSON.stringify(written).match(ANY_UUID) ?? [])];
}

export function same(left: unknown, right: unknown): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}
