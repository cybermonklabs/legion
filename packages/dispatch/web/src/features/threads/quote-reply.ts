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

export interface Quoted {
  readonly caret: number;
  readonly text: string;
}

export interface QuoteEdit {
  readonly end: number;
  readonly quoted: Quoted;
  readonly start: number;
  readonly text: string;
}

export function quoteEdit(current: string, blocks: readonly string[]): QuoteEdit | null {
  const quote = quoteBlocks(blocks);
  if (quote === "") return null;
  const start = current.trimEnd().length;
  const text = `${start === 0 ? "" : "\n\n"}${quote}\n\n`;
  const whole = current.slice(0, start) + text;
  return { end: current.length, quoted: { caret: whole.length, text: whole }, start, text };
}

export function ownWords(text: string): string {
  return text
    .split("\n")
    .filter((line) => !/^ {0,3}>/.test(line))
    .join("\n");
}

interface HandedQuote {
  readonly blocks: readonly string[];
  readonly commit: (text: string) => void;
}

export function useQuotePlacement(
  field: RefObject<HTMLTextAreaElement | null>,
  text: string,
  placed?: () => void,
  takeFocus?: () => boolean
): (blocks: readonly string[], commit: (text: string) => void) => void {
  const handed = useRef<HandedQuote[]>([]);
  const [, handOver] = useState(0);
  const lands = useRef(true);
  const pending = useRef<Quoted | null>(null);
  const grew = useRef(false);
  useLayoutEffect(() => {
    const element = field.current;
    if (handed.current.length > 0) {
      const quotes = handed.current;
      handed.current = [];
      let landing: boolean | undefined;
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

export interface QuoteTarget {
  readonly quote: (blocks: readonly string[]) => void;
  readonly define?: () => (() => void) | undefined;
}

const targets = new WeakMap<Element, QuoteTarget | null>();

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

export type QuoteRef = (element: Element | null) => () => void;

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

export interface QuotableSelection {
  readonly target: QuoteTarget;
  readonly blocks: readonly string[];
  readonly define: (() => void) | undefined;
  readonly rect: DOMRect;
  readonly firstLine: DOMRect;
  readonly column: DOMRect;
  readonly words: Element;
}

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
      const blocks = selectionMarkdown(range, node);
      if (quoteBlocks(blocks) === "") return null;
      const box = node.getBoundingClientRect();
      const column = box.width > 0 ? box : (node.parentElement?.getBoundingClientRect() ?? box);
      const rect = range.getBoundingClientRect();
      const firstLine = [...range.getClientRects()].find((line) => line.width > 0) ?? rect;
      const define = target.define?.();
      return { blocks, column, define, firstLine, rect, target, words: node };
    }
    node = node.parentNode;
  }
  return null;
}

export function quoteSelection(): boolean {
  const selected = quotableSelection();
  if (selected === null) return false;
  selected.target.quote(selected.blocks);
  return true;
}

export function useSelectionBarKeys(scope: KeymapScope, { asks = true } = {}): void {
  useKeymap(scope, selectionBarKeys({ asks }));
}

export function selectionBarKeys({ asks = true } = {}): KeyBinding[] {
  const quote = quoteReplyKey("Quote selected words in a reply", quoteSelection);
  return asks ? [quote, defineSelectionKey()] : [quote];
}

export function quoteReplyKey(
  label: string,
  run: () => void,
  when: () => boolean = () => quotableSelection() !== null
): KeyBinding {
  return {
    effect: "moves the reader",
    id: "quote-reply",
    keys: "q",
    label,
    palette: false,
    run,
    when,
  };
}

export function defineSelectionKey(
  when: () => boolean = () => quotableSelection()?.define !== undefined
): KeyBinding {
  return {
    effect: "moves nothing",
    id: "define-selected-ask-words",
    keys: "d",
    label: "Define selected words of an ask",
    palette: false,
    run: () => quotableSelection()?.define?.(),
    when,
  };
}

const waiting = new Map<string, (readonly string[])[]>();
const wakers = new Map<string, Set<() => void>>();

export function quoteInto(mutationKey: MutationKey, blocks: readonly string[]): void {
  const name = hashKey(mutationKey);
  const quotes = waiting.get(name);
  if (quotes === undefined) waiting.set(name, [blocks]);
  else quotes.push(blocks);
  for (const wake of wakers.get(name) ?? []) wake();
}

export function quoteWaiting(name: string | undefined): boolean {
  return name !== undefined && waiting.has(name);
}

export function resetQuotes(): void {
  waiting.clear();
}

export function onQuote(name: string, wake: () => void): () => void {
  const set = wakers.get(name) ?? new Set();
  set.add(wake);
  wakers.set(name, set);
  return () => {
    set.delete(wake);
    if (set.size === 0 && wakers.get(name) === set) wakers.delete(name);
  };
}

export function useQuoteWake(name: string | undefined): void {
  const [, setWake] = useState(0);
  useEffect(() => {
    if (name === undefined) return undefined;
    return onQuote(name, () => setWake((count) => count + 1));
  }, [name]);
}

export function useQuoteIntake(
  name: string | undefined,
  receive: (blocks: readonly string[]) => void,
  ready?: () => boolean
): void {
  const intake = useRef({ ready, receive });
  intake.current = { ready, receive };
  useQuoteWake(name);
  useEffect(() => {
    if (name === undefined) return;
    const quotes = waiting.get(name);
    if (quotes === undefined || intake.current.ready?.() === false) return;
    waiting.delete(name);
    for (const blocks of quotes) intake.current.receive(blocks);
  });
}
