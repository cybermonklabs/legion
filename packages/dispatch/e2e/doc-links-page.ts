/** What the driver of the check c-doc-links (`e2e/doc-links.e2e.ts`) reads of the issue page: how
 *  it opens the document view and the Conversation, what each link draws, and how a ledger
 *  writes it so two runs compare. This module holds no row.
 *
 *  A link is read as the reader sees it, with three facts the check names: its text (the words
 *  drawn), its title (the `aria-label` and the `title` attribute, either of which may be absent)
 *  and its target (`data-dispatch-href` in the document editor, `data-dispatch-ref` or
 *  `data-dispatch-missing` in a rendered body, and `href`).
 *
 *  In the document editor (`@legion/proof-editor`'s `reference-decorations.ts`), each seeded link
 *  is a paragraph holding one link mark, an anchor carrying its address as `data-dispatch-href`,
 *  and, once the link's read answers with a title, the title drawn beside it
 *  (`a.dispatch-reference`), which hides the anchor's words. A `#id` in an ask block's options is
 *  read wherever it is drawn: as a title the editor draws over the block's own text, and as a link
 *  of the block's card (`AskOptionList`), each found by the block ask its target names.
 *
 *  The issue margin is the review margin's column beside the page (`MarginSheet.tsx`, the
 *  complementary region `Review margin`). Its Needs you list draws one card for each open ask of
 *  the issue (`MarginAskCard` in `features/margin/CommentsTab.tsx`, each the element whose
 *  `data-margin-section` is `needs-you` and whose `data-margin-item` is the ask's id, around
 *  `AskCard`'s compact card).
 */

import { expect, type Locator, type Page } from "@playwright/test";

import { EDITOR_SELECTOR } from "../web/src/features/doc/editor-attributes";
import type { ConversationPosts } from "./doc-links-seed";
import { connectedDot, documentEditor } from "./editor";
import { conversationTurn } from "./reference-surfaces";
import { settledState } from "./settled";

/** One drawn link, as the reader sees it. */
export interface Drawn {
  readonly text: string;
  readonly label: string | null;
  readonly title: string | null;
  readonly target: string | null;
  readonly href: string | null;
  readonly missing: boolean;
}

/** One paragraph of the document that holds a link: the link mark's address, its anchor, and the
 *  title the editor draws over it, if any. */
export interface DocLink {
  readonly written: string | null;
  readonly anchor: Drawn;
  readonly title: Drawn | null;
}

/** One link drawn outside the document's own link paragraphs, as an ask block's `#id`: a title
 *  the editor draws (`title`) or a link of a rendered body (`link`). */
export interface Pointer extends Drawn {
  readonly kind: "link" | "title";
}

/** One observed drawing of the editor, timed by the page's `Date.now()`, with the review margin's
 *  cards (`marginCardsIn`) where the recorder reads them, and null where it does not. */
export interface EditorDrawing {
  readonly at: number;
  readonly links: DocLink[];
  readonly margin: Record<string, MarginCard> | null;
  readonly pointers: Pointer[];
}

/** Stops the recorder once, answering the same history on later calls, including cleanup. */
export interface DrawingRecorder {
  (): Promise<EditorDrawing[]>;
  readonly clocks: {
    readonly process_before: number;
    readonly page: number;
    readonly process_after: number;
    /** The page-minus-process offset lies between these bounds, not at a guessed midpoint. */
    readonly page_minus_process_ms: { readonly minimum: number; readonly maximum: number };
  };
}

/** The kinds of Conversation post, as `conversationTurn` names them. */
export type PostKind = keyof ConversationPosts;

export const POST_KINDS: readonly PostKind[] = ["comment", "ask", "message"];

/** The document editor, including the mounted editor hidden behind the Conversation. Both live
 *  readers use the shared `EDITOR_SELECTOR`; evaluating its locator requires exactly one match.
 *  The recorder of (4) and (6) uses the same selector and strict count, but times drawings inside
 *  the page so waiting for a driver reading cannot move a drawing's time past its deadline. */
function mountedEditor(page: Page): Locator {
  return page.locator(EDITOR_SELECTOR);
}

/** Every paragraph of the document's own text that holds a link mark, in document order. What a
 *  block's card renders into its node view's slots is no text of the document: it stands under an
 *  element the editor cannot write into (`contenteditable="false"`), and is left out, as the
 *  editor root itself is not, whatever it says. */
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

/** Every reference the document editor draws outside the link paragraphs `readDocLinks` reads: the
 *  titles it draws over the text of a block, and the links of what a block's card renders, in
 *  document order. */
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

/** Records the editor from before its step's cause: its drawing at installation, then each changed
 *  drawing in the first frame after a mutation, and its drawing when it stops. With `margin`, each
 *  drawing holds the review margin's cards too (`marginCardsIn`), and the margin and its parent
 *  are observed beside the editor, as is each margin drawn in place of the one observed before.
 *  The readers go by their own source through Playwright, not through `eval` or `new Function` in
 *  the page, which would send CSP reports. */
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
    // Use mountedEditor's selector, and refuse 0 or several matches just as its strict lookup
    // does. The load has settled, so there is no editor still to wait for here.
    const roots = document.querySelectorAll(selector);
    if (roots.length !== 1) {
      throw new Error(`the document editor matches ${roots.length} elements, not one`);
    }
    const root = roots.item(0);
    const everything = { attributes: true, characterData: true, childList: true, subtree: true };
    // The region `marginCardsIn` reads.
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
        // A margin drawn in place of the one observed so far is observed from now on too.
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
    // This first snapshot also holds any title already drawn before observation starts, and
    // observes the margin where the recorder reads it.
    snapshot();
    observer.observe(root, everything);
    if (cardsIn !== null) {
      // A margin drawn anew in place of this one changes its parent's children.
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

/** Every reference a Conversation post draws in its own body, its one-line previews left out. */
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

/** Opens `issue`'s document view and waits until its editor is connected and draws `links` link
 *  paragraphs: the document is drawn, whatever its links' reads have answered. */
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

/** Holds that none of the Conversation's three posts is mounted. The same locators find each
 *  post once `openConversation` has drawn them, which is where they are seen to match. */
export async function expectPostsUnmounted(page: Page, posts: ConversationPosts): Promise<void> {
  for (const kind of POST_KINDS) {
    await expect(conversationTurn(page, kind, posts[kind]), `the ${kind} post`).toHaveCount(0);
  }
}

/** Opens the Conversation from the issue page's tab, expands the comment's thread, whose expanded
 *  card draws the comment's own body with live links rather than its one-line preview
 *  (`expandedComment`, `e2e/reference-kinds.e2e.ts`), and brings each of the three posts on
 *  screen in turn. */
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

/** Whether the review margin is open at this width: its column draws the control that hides it,
 *  and the rail it collapses to draws the one that shows it (`Margin.tsx`). Read once the page
 *  shows one of the two, since the margin's code arrives after the first paint
 *  (`MarginColumn.tsx`). */
export function marginState(page: Page): Promise<"open" | "shut"> {
  return settledState("the review margin", [
    ["open", page.getByRole("button", { exact: true, name: "Hide margin" })],
    ["shut", page.getByRole("button", { exact: true, name: "Show margin" })],
  ]);
}

/** One open-ask card of the margin's Needs you list, as the reader sees it: its question (the
 *  card's `[data-ask-question]`), the words of each option row (each `label` around an input
 *  named `ask-<id>`, as `AskChoiceRow` draws them, Other among them), the references each option
 *  draws in its words (`[data-dispatch-ref]` and `[data-dispatch-missing]`, as a rendered body
 *  draws a reference), and the words of each reply its thread draws (each `li[data-reply]` of the
 *  section `thread-<id>`, `AskThread`), the reply's own body alone, with no byline or time.
 *  `thread` is null where the card draws no thread at all. */
export interface MarginCard {
  readonly question: string;
  readonly options: readonly string[];
  readonly optionTitles: readonly (readonly Drawn[])[];
  readonly thread: readonly string[] | null;
}

/** Every card of the margin's Needs you list, by the id of the ask it holds, in the order the
 *  list draws them; none where the page draws no review margin (`aside[data-margin-sheet]` named
 *  `Review margin`), which the caller's own check of the margin's state reports, so the read
 *  never waits on a region that is not there. */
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

/** Sets the page's `document.visibilityState`, as a tab put behind another and brought back,
 *  and tells the page as the browser does: `visibilitychange` on `document`, which bubbles to
 *  `window`, where TanStack's `focusManager` listens (`setHidden` of
 *  `e2e/question-map-load.e2e.ts`). */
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

/** What a ledger writes in place of `value`, so two runs on two builds compare: every id of
 *  `tokens` (each run's own) written as its token, the longest first, so a whole id is replaced
 *  before the shortened id it starts with. Nothing else is replaced: an id the seed did not mint
 *  stays as it is, so it matches no other run's drawing, and `unknownIds` names it. Keys are
 *  written so too. The tokens are fixed when the normalizer is made, so each string it has written
 *  is kept and written again from that, since a bounded wait reads the same drawings each turn. */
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

/** Every UUID `written`, a value a ledger wrote (`normalizerOf`), still holds: an id the seed did
 *  not mint, which no drawing of another run can hold too. */
export function unknownIds(written: unknown): string[] {
  return [...new Set(JSON.stringify(written).match(ANY_UUID) ?? [])];
}

/** Whether two values a ledger holds are the same. */
export function same(left: unknown, right: unknown): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}
