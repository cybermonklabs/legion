// Actions on words selected outside an editor: Quote reply puts them in their text's reply
// box, and Define explains them where their text offers it (`SelectedWordsBar.tsx`). Quote reply,
// pressed on the bar or as `q`, opens the reply box of that same thread, or uses it where it is
// open, and puts the words there as a Markdown quote of the Markdown that draws them
// (`selection-markdown.ts`), at the end of what it holds, with the cursor on the empty line under
// it, as one step of the box's own undo history (`conversation/textarea-history.ts`).
import { hashKey, type MutationKey } from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { markHostEdit, replaceInTextareaByOwner } from "../conversation/textarea-edit";
import { placeInView } from "../doc/readers-place";
import { type KeyBinding, type KeymapScope, takesText, useKeymap } from "../shell/keymap";
import { selectionMarkdown } from "./selection-markdown";

/**
 * The Markdown blocks of a selection (`selectionMarkdown`) as one Markdown quote: each line of a
 * block after `> ` (a bare `>` for a line a code block leaves empty), and a bare `>` line between
 * two blocks, so each block the page draws apart stays its own where the quote is drawn. No block
 * quotes nothing (`""`).
 */
export function quoteBlocks(blocks: readonly string[]): string {
  return blocks
    .filter((block) => block.trim() !== "")
    .map((block) =>
      block
        .split("\n")
        .map((line) => (line === "" ? ">" : `> ${line}`))
        .join("\n")
    )
    .join("\n>\n");
}

/** A box's text with a quote at its end, and where the cursor goes: the empty line under it. */
export interface Quoted {
  readonly caret: number;
  readonly text: string;
}

/** The edit a quote makes of a box's text: `text` written over `[start, end)`, the white space the
 *  box's text ends with, and what the box holds after it (`quoted`). */
export interface QuoteEdit {
  readonly end: number;
  readonly quoted: Quoted;
  readonly start: number;
  readonly text: string;
}

/**
 * The edit that quotes `blocks` into a reply box holding `current`: the box then holds `current`'s
 * words, then a blank line where it holds any, then the quote and a blank line, and the cursor
 * goes on the empty line under that. The white space `current` ends with is what the edit writes
 * over. Null where the selection quotes nothing.
 */
export function quoteEdit(current: string, blocks: readonly string[]): QuoteEdit | null {
  const quote = quoteBlocks(blocks);
  if (quote === "") return null;
  const start = current.trimEnd().length;
  const text = `${start === 0 ? "" : "\n\n"}${quote}\n\n`;
  const whole = current.slice(0, start) + text;
  return { end: current.length, quoted: { caret: whole.length, text: whole }, start, text };
}

/** The lines of a box's text that are the reader's own words: every line but a quote's (`>`,
 *  after at most three spaces, as Markdown reads one). What a check of what the reader wrote
 *  reads - an empty answer, an answer shaped as a question - so a quote is never taken for it. */
export function ownWords(text: string): string {
  return text
    .split("\n")
    .filter((line) => !/^ {0,3}>/.test(line))
    .join("\n");
}

/** A Quote reply handed to a box, with the writer of the box's owner that records the text the
 *  quote leaves in it. */
interface HandedQuote {
  readonly blocks: readonly string[];
  readonly commit: (text: string) => void;
}

/**
 * The box's part of a Quote reply, for the three boxes that take one (an ask's answer box, a
 * thread's reply box, a composer). The box hands the function this answers the selection's
 * blocks and its owner's writer of the box's text (`commit`). The box's next render writes the
 * quote into the text it holds (`quoteEdit`) as one edit of the browser's own: the box takes the
 * focus and the quote is written over the white space the text ends with, so one undo takes back
 * the quote and nothing typed before or after it, as the same edit in a plain textarea would. The
 * owner's writer records the text, not the box's own change handler (`replaceInTextareaByOwner`),
 * as when the owner wrote the quote itself. A box that takes no such edit - not drawn, holding
 * other text than its owner's, refusing typing, unable to take the focus, or in a browser that
 * makes no such edit - takes the owner's write alone, noted as an edit of the box's own, which
 * its undo takes back in one step as well (`markHostEdit`), and no other element is edited.
 *
 * Once a render has committed the quoted text - `text` is the box's state as rendered - the box
 * grows to show it, takes the focus with the cursor on the empty line under the quote, and comes
 * into view with the form around it where that fits the window, so the button that sends it is
 * on screen too. A box emptied afterwards goes back to its own size.
 *
 * The quote goes into the text of the render after the hand-over, which holds every write made
 * before it, such as a reply's prefill in the same commit. The placement waits for the render
 * that holds the quote rather than for the next commit: a box the press itself opened runs its
 * effects before that render, and would measure and focus an empty box.
 *
 * A deferred box can pass `takeFocus`: false keeps the quote's text without placing its focus
 * or scrolling, so the box takes the owner's write alone, as the browser's own edit would move
 * the focus to it. See the module doc of `components/focus-place.ts`.
 */
export function useQuotePlacement(
  field: RefObject<HTMLTextAreaElement | null>,
  text: string,
  placed?: () => void,
  takeFocus?: () => boolean
): (blocks: readonly string[], commit: (text: string) => void) => void {
  const handed = useRef<HandedQuote[]>([]);
  const [, handOver] = useState(0);
  // Whether the newest quote handed over may place the focus (`takeFocus`), asked once for it.
  const lands = useRef(true);
  const pending = useRef<Quoted | null>(null);
  const grew = useRef(false);
  useLayoutEffect(() => {
    const element = field.current;
    if (handed.current.length > 0) {
      const quotes = handed.current;
      handed.current = [];
      let landing: boolean | undefined;
      // Each quote goes at the end of the text the one before it left.
      let current = text;
      for (const { blocks, commit } of quotes) {
        const edit = quoteEdit(current, blocks);
        if (edit === null) continue;
        landing ??= takeFocus?.() !== false;
        const write = () => commit(edit.quoted.text);
        if (
          element === null ||
          !landing ||
          element.value !== current ||
          replaceInTextareaByOwner(element, edit.start, edit.end, edit.text, write) !== "made"
        ) {
          markHostEdit(element, () => edit.quoted.text);
          write();
        }
        pending.current = edit.quoted;
        current = edit.quoted.text;
      }
      if (landing !== undefined) lands.current = landing;
    }
    if (element === null) return;
    if (text === "" && grew.current) {
      element.style.height = "";
      grew.current = false;
    }
    const quoted = pending.current;
    if (quoted === null || quoted.text !== text) return;
    pending.current = null;
    if (!lands.current) return;
    grew.current = true;
    const frame = element.offsetHeight - element.clientHeight;
    element.style.height = "auto";
    element.style.height = `${Math.min(element.scrollHeight + frame, Math.round(window.innerHeight / 2))}px`;
    element.focus({ preventScroll: true });
    element.setSelectionRange(quoted.caret, quoted.caret);
    const form = element.form;
    const whole =
      form !== null && form.getBoundingClientRect().height <= window.innerHeight ? form : element;
    placeInView(whole, { block: "nearest" });
    placeInView(element, { block: "nearest" });
    placed?.();
  });
  return useCallback((blocks, commit) => {
    handed.current.push({ blocks, commit });
    handOver((count) => count + 1);
  }, []);
}

/** The textarea a field draws behind its handle (`MentionField`'s `textarea`), as the ref
 *  `useQuotePlacement` reads: a box that reaches its field through a handle places a quote in the
 *  textarea the handle holds at the moment it places it. */
export function useFieldTextarea(
  handle: RefObject<{ readonly textarea: () => HTMLTextAreaElement | null } | null>
): RefObject<HTMLTextAreaElement | null> {
  return useMemo(
    () => ({
      get current() {
        return handle.current?.textarea() ?? null;
      },
    }),
    [handle]
  );
}

// ---------------------------------------------------------------------------------------------
// The texts a reader may quote
// ---------------------------------------------------------------------------------------------

/** The actions one text offers on a selection of its words. */
export interface QuoteTarget {
  /** Present where the text has a reply box of its own: quotes the selection's Markdown blocks
   *  into it, opens it if needed, and gives it the focus. */
  readonly quote?: (blocks: readonly string[]) => void;
  /** Present where the text offers Define (an ask's words or a document drawn for reading):
   *  returns the runner that opens it on the selection, or undefined when Define does not take
   *  that selection (for example an anchored ask's quote). */
  readonly define?: () => (() => void) | undefined;
}

/** Each text's actions; `null` where it offers neither, which no text around it answers for
 *  either. */
const targets = new WeakMap<Element, QuoteTarget | null>();

/** Records `target` for the text drawn under `ref`, again on every commit so it reaches that
 *  render's state: `null` while the text offers neither action. A selection is the innermost
 *  recorded text's that holds it. */
export function useQuoteTarget(ref: RefObject<Element | null>, target: QuoteTarget | null): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (element === null) return undefined;
    targets.set(element, target);
    return () => {
      if (targets.get(element) === target) targets.delete(element);
    };
  });
}

/** The callback ref `useQuoteTargetRef` hands out: it records the element it is given, and the
 *  function it answers lets the element go. */
export type QuoteRef = (element: Element | null) => () => void;

/** `useQuoteTarget` for a text drawn in more than one element - an answered ask's record and the
 *  thread under it, each another component's - as the callback ref each of them takes. */
export function useQuoteTargetRef(target: QuoteTarget | null): QuoteRef {
  const elements = useRef(new Set<Element>());
  const current = useRef(target);
  current.current = target;
  useLayoutEffect(() => {
    for (const element of elements.current) targets.set(element, target);
  });
  return useCallback((element: Element | null) => {
    const held = elements.current;
    if (element !== null) {
      held.add(element);
      targets.set(element, current.current);
    }
    return () => {
      if (element === null) return;
      held.delete(element);
      targets.delete(element);
    };
  }, []);
}

/** Selected words and the actions their text offers on them: their Markdown blocks, Quote
 *  reply where the text has a reply box, Define where it takes the selection, and where they
 *  stand on screen: the whole selection's box, its first line's, and the text's own column. */
export interface QuotableSelection {
  readonly blocks: readonly string[];
  readonly quote: (() => void) | undefined;
  readonly define: (() => void) | undefined;
  readonly rect: DOMRect;
  readonly firstLine: DOMRect;
  readonly column: DOMRect;
}

/** The selection, where it lies inside one text offering Quote reply or Define and no field has
 *  the focus. A field's words are the reader's own. An editor's text stays out (`.ProseMirror`
 *  or content-editable): it draws its own bar, including over its decision blocks. A document
 *  drawn without an editor can offer Define here. */
export function quotableSelection(): QuotableSelection | null {
  const active = document.activeElement;
  if ((active !== null && takesText(active)) || active instanceof HTMLSelectElement) {
    return null;
  }
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0 || selection.isCollapsed) return null;
  const range = selection.getRangeAt(0);
  for (let node: Node | null = range.commonAncestorContainer; node !== null; ) {
    if (
      node instanceof HTMLElement &&
      (node.isContentEditable || node.classList.contains("ProseMirror"))
    ) {
      return null;
    }
    if (node instanceof Element && targets.has(node)) {
      const target = targets.get(node);
      if (target == null) return null;
      const define = target.define?.();
      const quote = target.quote;
      if (quote === undefined && define === undefined) return null;
      const blocks = selectionMarkdown(range, node);
      if (quoteBlocks(blocks) === "") return null;
      // A text drawn without a box of its own (`QuotableText`) stands in its parent's column.
      const box = node.getBoundingClientRect();
      const column = box.width > 0 ? box : (node.parentElement?.getBoundingClientRect() ?? box);
      const rect = range.getBoundingClientRect();
      const firstLine = [...range.getClientRects()].find((line) => line.width > 0) ?? rect;
      return {
        blocks,
        column,
        define,
        firstLine,
        quote: quote === undefined ? undefined : () => quote(blocks),
        rect,
      };
    }
    node = node.parentNode;
  }
  return null;
}

/** Quotes the selection into its thread's reply box, and says whether there was one to quote. */
export function quoteSelection(): boolean {
  const selected = quotableSelection();
  if (selected?.quote === undefined) return false;
  selected.quote();
  return true;
}

/** The selection bar's keys, in `scope`'s section of the shortcut help: `q` quotes words into
 *  their text's reply box, and `d` opens Define on an ask's words or a document drawn for reading,
 *  wherever the focus is. An ask card's own `d` acts only while the focus is inside the card,
 *  and a mouse selection can leave it outside. A page with no Define (`asks: false`) registers
 *  `q` alone, so its help lists no `d` that never applies there. */
export function useSelectionBarKeys(scope: KeymapScope, { asks = true } = {}): void {
  useKeymap(scope, selectionBarKeys({ asks }));
}

/** The bindings `useSelectionBarKeys` registers: `q`, and `d` unless `asks` is false. An open
 *  dialog, which masks the page's keys, registers them in its own scope for the words selected
 *  inside it (`useDialog`). */
export function selectionBarKeys({ asks = true } = {}): KeyBinding[] {
  const quote = quoteReplyKey("Quote selected words in a reply", quoteSelection);
  return asks ? [quote, defineSelectionKey()] : [quote];
}

/** The binding `q` is, for a host that decides when it applies and what it quotes. */
export function quoteReplyKey(
  label: string,
  run: () => void,
  when: () => boolean = () => quotableSelection()?.quote !== undefined
): KeyBinding {
  return {
    effect: "moves the reader",
    id: "quote-reply",
    keys: "q",
    label,
    // The palette's own field takes the selection, so a row of it would quote nothing.
    palette: false,
    run,
    when,
  };
}

/** The binding `d` is, for a host that decides when it applies: Define on the selected words,
 *  where the text holding them offers it and takes them (an ask's words or a document drawn for
 *  reading, `QuotableSelection.define`). */
export function defineSelectionKey(
  when: () => boolean = () => quotableSelection()?.define !== undefined
): KeyBinding {
  return {
    effect: "moves nothing",
    id: "define-selected-words",
    keys: "d",
    label: "Define selected words",
    // The palette's own field takes the selection, so a row of it would define nothing.
    palette: false,
    run: () => quotableSelection()?.define?.(),
    when,
  };
}

// ---------------------------------------------------------------------------------------------
// A composer's quote, on its way
// ---------------------------------------------------------------------------------------------

/** The selection each composer is to quote, by its send's name, until the composer takes it: one
 *  that is mounted at once, one the press opens as it mounts. */
const waiting = new Map<string, readonly string[]>();
const wakers = new Map<string, Set<() => void>>();

/** Hands `blocks` to the composer whose send is named `mutationKey`, mounted or about to be. */
export function quoteInto(mutationKey: MutationKey, blocks: readonly string[]): void {
  const name = hashKey(mutationKey);
  waiting.set(name, blocks);
  for (const wake of wakers.get(name) ?? []) wake();
}

/** The selection waiting for the composer named `name`, taken; undefined where none waits. */
export function takeQuote(name: string | undefined): readonly string[] | undefined {
  if (name === undefined) return undefined;
  const blocks = waiting.get(name);
  waiting.delete(name);
  return blocks;
}

/** Whether a selection waits for the composer named `name`, left where it is. */
export function quoteWaiting(name: string | undefined): boolean {
  return name !== undefined && waiting.has(name);
}

/** Lets go of every selection no composer took: the unit-test preload, after each test. A quote
 *  waits by the name of its composer's send, which tests share (a thread's send is named by the
 *  thread's id), so a quote one test handed to a box that never mounted would land in the next
 *  test's box of that name as it mounts. */
export function resetQuotes(): void {
  waiting.clear();
}

/** Calls `wake` whenever a selection is handed to the composer named `name`: the composer itself,
 *  and a control that opens it (`AskThreadDisclosure`'s Write a reply). */
export function onQuote(name: string, wake: () => void): () => void {
  const set = wakers.get(name) ?? new Set();
  set.add(wake);
  wakers.set(name, set);
  return () => {
    set.delete(wake);
    if (set.size === 0 && wakers.get(name) === set) wakers.delete(name);
  };
}

/**
 * Takes every Quote reply handed to the composer named `name` (`quoteInto`): one waiting when
 * the composer mounts, and every later one while it stays mounted. Calls `receive` through a ref
 * after commit, so a composer whose own effect prefills a new reply runs that prefill before the
 * quote lands at its end.
 */
export function useQuoteIntake(
  name: string | undefined,
  receive: (blocks: readonly string[]) => void
): void {
  const intake = useRef(receive);
  intake.current = receive;
  const [, setWake] = useState(0);
  useEffect(() => {
    if (name === undefined) return undefined;
    return onQuote(name, () => setWake((count) => count + 1));
  }, [name]);
  useEffect(() => {
    if (name === undefined) return;
    const blocks = takeQuote(name);
    if (blocks !== undefined) intake.current(blocks);
  });
}
