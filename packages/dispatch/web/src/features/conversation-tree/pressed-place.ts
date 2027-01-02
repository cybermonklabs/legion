import { flushSync } from "react-dom";

import { storedRoot } from "../decision-card/stored-reading";

const WORD = /[\p{L}\p{N}\p{M}_]+/gu;
const AROUND = 3;
const WRITTEN = /\\[!-/:-@[-`{-~]|&(?:#[xX][\da-fA-F]{1,6}|#\d{1,7}|[A-Za-z][\dA-Za-z]{0,31});/gu;
const DRAWN_AS_WRITTEN: ReadonlySet<string> = new Set(["code", "html", "inlineCode", "yaml"]);
const FINGER = 6;
const SPACE = 0.3;

type Stored = ReturnType<typeof storedRoot>;

interface Word {
  readonly text: string;
  readonly start: number;
  readonly end: number;
}

interface Point {
  readonly clientX: number;
  readonly clientY: number;
}

export interface Pressed {
  readonly drawn: string;
  readonly at: number;
}

function wordsIn(text: string): readonly Word[] {
  return [...text.matchAll(WORD)].map((found) => ({
    end: found.index + found[0].length,
    start: found.index,
    text: found[0],
  }));
}

function likeness(
  drawn: readonly Word[],
  at: number,
  source: readonly Word[],
  place: number
): number {
  let like = 0;
  for (const way of [-1, 1]) {
    for (let step = 1; step <= AROUND; step += 1) {
      const word = drawn[at + way * step]?.text;
      if (word !== source[place + way * step]?.text) break;
      like += 1;
    }
  }
  return like;
}

function sameWord(drawn: readonly Word[], at: number, source: readonly Word[]): Word | undefined {
  const text = drawn[at]?.text;
  const places = [...source.keys()].filter((place) => source[place]?.text === text);
  const like = places.map((place) => likeness(drawn, at, source, place));
  const best = Math.max(...like);
  const alike = places.filter((_, index) => like[index] === best);
  const before = drawn.filter((word, index) => index < at && word.text === text).length;
  const place = alike.find((one) => places.indexOf(one) >= before) ?? alike.at(-1);
  return place === undefined ? undefined : source[place];
}

function asWritten(
  node: Stored | Stored["children"][number],
  spans: [number, number][] = []
): readonly [number, number][] {
  if (DRAWN_AS_WRITTEN.has(node.type)) {
    spans.push([node.position?.start.offset ?? 0, node.position?.end.offset ?? 0]);
  } else if ("children" in node) {
    for (const child of node.children) asWritten(child, spans);
  }
  return spans;
}

function referenced(reference: string): string {
  const [paragraph] = storedRoot(`.${reference}.`).children;
  const [text] = paragraph?.type === "paragraph" ? paragraph.children : [];
  return text?.type === "text" ? text.value.slice(1, -1) : reference;
}

function asRead(source: string): { readonly read: string; readonly places: readonly number[] } {
  const spans = asWritten(storedRoot(source));
  const places: number[] = [];
  let read = "";
  let from = 0;
  const copy = (to: number) => {
    for (let at = from; at < to; at += 1) places.push(at);
    read += source.slice(from, to);
  };
  for (const { 0: written, index } of source.matchAll(WRITTEN)) {
    if (spans.some(([start, end]) => index >= start && index < end)) continue;
    const character = written.startsWith("\\") ? written.slice(1) : referenced(written);
    if (character === written) continue;
    copy(index);
    for (let unit = 0; unit < character.length; unit += 1) places.push(index);
    read += character;
    from = index + written.length;
  }
  copy(source.length);
  places.push(source.length);
  return { places, read };
}

function placeIn(source: string, drawn: string, at: number): number {
  if (source === drawn) return at;
  const words = wordsIn(drawn);
  const sources = wordsIn(source);
  for (let index = words.length - 1; index >= 0; index -= 1) {
    const word = words[index];
    if (word === undefined || word.start > at) continue;
    const found = sameWord(words, index, sources);
    if (found === undefined) continue;
    let place = found.start + Math.min(at, word.end) - word.start;
    for (let next = word.end; next < at && source[place] === drawn[next]; next += 1) place += 1;
    return place;
  }
  return words.length === 0 ? source.length : 0;
}

export function sourcePlace(source: string, drawn: string, at: number): number {
  if (source === drawn) return at;
  const { places, read } = asRead(source);
  return places[placeIn(read, drawn, at)] ?? source.length;
}

function caretAt({
  clientX,
  clientY,
}: Point): { readonly node: Node; readonly offset: number } | undefined {
  const position = document.caretPositionFromPoint?.(clientX, clientY);
  if (position != null) return { node: position.offsetNode, offset: position.offset };
  const selection = window.getSelection();
  return selection?.focusNode == null
    ? undefined
    : { node: selection.focusNode, offset: selection.focusOffset };
}

export function pressedIn(words: Element, point: Point): Pressed | undefined {
  const caret = caretAt(point);
  if (caret === undefined || !words.contains(caret.node)) return undefined;
  const quote = words.querySelector(":scope > [data-tree-quote]");
  const press = document.createRange();
  press.setStart(caret.node, caret.offset);
  const texts = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
  let drawn = "";
  let at = 0;
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (quote?.contains(text) === true) continue;
    const value = text.nodeValue ?? "";
    if (drawn !== "") drawn += "\n";
    if (text === caret.node) at = drawn.length + caret.offset;
    else if (press.comparePoint(text, 0) < 0) at = drawn.length + value.length;
    drawn += value;
  }
  return { at, drawn };
}

export function pressedWords(press: {
  readonly target: EventTarget;
  readonly altKey: boolean;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly shiftKey: boolean;
}): Element | null {
  const held = press.altKey || press.ctrlKey || press.metaKey || press.shiftKey;
  const selecting = window.getSelection()?.isCollapsed === false;
  if (held || selecting || !(press.target instanceof Element)) return null;
  return press.target.closest("[data-tree-words]");
}

export function pressedOnText(words: Element, point: Point, touch: boolean): boolean {
  const around = touch ? FINGER : 0;
  let laidOut = false;
  const among = (boxes: DOMRectList, of: Element) => {
    const { fontSize, lineHeight } = getComputedStyle(of);
    for (const box of boxes) {
      if (box.height === 0) continue;
      laidOut = true;
      const above = Math.max(0, ((Number.parseFloat(lineHeight) || 0) - box.height) / 2) + around;
      const past = box.width === 0 ? SPACE * Number.parseFloat(fontSize) : 0;
      if (
        point.clientX >= box.left - around &&
        point.clientX <= box.right + past + around &&
        point.clientY >= box.top - above &&
        point.clientY <= box.bottom + above
      ) {
        return true;
      }
    }
    return false;
  };
  const range = document.createRange();
  const nodes = document.createTreeWalker(words, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  for (let node = nodes.nextNode(); node !== null; node = nodes.nextNode()) {
    if (node instanceof Element) {
      const { display } = getComputedStyle(node);
      if (display.startsWith("inline") && among(node.getClientRects(), node)) return true;
      continue;
    }
    const parent = node.parentElement ?? words;
    range.selectNodeContents(node);
    if (among(range.getClientRects(), parent)) return true;
    for (const { index } of (node.nodeValue ?? "").matchAll(/\s/gu)) {
      range.setStart(node, index);
      range.setEnd(node, index + 1);
      if (among(range.getClientRects(), parent)) return true;
    }
  }
  return !laidOut;
}

export function openAtPress(words: Element, point: Point, open: () => void): void {
  const pressed = pressedIn(words, point);
  flushSync(open);
  const field = document.activeElement;
  if (pressed === undefined || !(field instanceof HTMLTextAreaElement) || !words.contains(field)) {
    return;
  }
  const place = sourcePlace(field.value, pressed.drawn, pressed.at);
  field.setSelectionRange(place, place);
}
