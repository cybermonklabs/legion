import { PATH_KEEPS_BYTES, pathKeepsBytesOf, runOf } from "@legion/contracts";
import {
  type DirectiveAttribute,
  sameAttributeValue,
  type TypedOpener,
  typedFenceBrace,
  typedOpenerAt,
} from "../typed-block-opener";

interface HeadedOpener extends TypedOpener {
  readonly head: string;
}

function headedOpener(line: string): HeadedOpener | undefined {
  if (!line.endsWith("}")) return undefined;
  for (let at = 0; at < line.length; at += Math.max(1, runOf(line, at, ":"))) {
    const brace = typedFenceBrace(line, at);
    if (brace === -1) continue;
    const opener = typedOpenerAt(line, at);
    return opener === undefined ? undefined : { ...opener, head: line.slice(0, brace + 1) };
  }
  return undefined;
}

function attributesByName(
  attributes: readonly DirectiveAttribute[]
): ReadonlyMap<string, DirectiveAttribute> | undefined {
  const byName = new Map<string, DirectiveAttribute>();
  for (const attribute of attributes) byName.set(attribute.name, attribute);
  return byName.size === attributes.length ? byName : undefined;
}

interface AlignedOpener {
  readonly line: string;
  readonly reordered: boolean;
  readonly respelled: boolean;
}

function inStoredOrder(given: HeadedOpener, stored: HeadedOpener): AlignedOpener | undefined {
  const written = attributesByName(given.attributes);
  if (
    written === undefined ||
    attributesByName(stored.attributes) === undefined ||
    stored.attributes.length !== given.attributes.length
  ) {
    return undefined;
  }
  let line = `${given.head}${given.gaps[0] ?? ""}`;
  let reordered = false;
  let respelled = false;
  for (const [index, attribute] of stored.attributes.entries()) {
    const source = written.get(attribute.name);
    if (source === undefined) return undefined;
    reordered ||= source !== given.attributes[index];
    const text = sameAttributeValue(source, attribute) ? attribute.text : source.text;
    respelled ||= text !== source.text;
    line += `${text}${given.gaps[index + 1] ?? ""}`;
  }
  return { line: `${line}}`, reordered, respelled };
}

function acceptedOpener(
  given: HeadedOpener | undefined,
  held: string,
  stored: HeadedOpener | undefined
): AlignedOpener | undefined {
  if (given === undefined || stored === undefined) return undefined;
  const aligned = inStoredOrder(given, stored);
  return aligned?.line === held ? aligned : undefined;
}

function rebuiltLineClause(aligned: AlignedOpener | undefined): string {
  if (aligned?.respelled && aligned.reordered) {
    return ", with its attributes written and ordered as Dispatch stores them,";
  }
  if (aligned?.respelled) return ", with its attribute values written as Dispatch stores them,";
  if (aligned?.reordered) return ", with its attributes put in the order Dispatch stores,";
  return "";
}

function reorderedBlockLine(line: number, opener: HeadedOpener): string {
  const named = `${opener.name} block${opener.id === undefined ? "" : ` ${opener.id}`}`;
  const order = opener.attributes.map((attribute) => attribute.name).join(", ");
  return `This upload put the attributes of ${named} (line ${line}) in the order Dispatch stores: ${order}.`;
}

function attributeOrderNotices(given: string, stored: string): string[] | undefined {
  const written = withoutFinalLineFeed(given).split("\n");
  const holds = withoutFinalLineFeed(stored).split("\n");
  if (written.length !== holds.length) return undefined;
  const lines: string[] = [];
  for (const [index, held] of holds.entries()) {
    const wrote = written[index];
    if (wrote === held) continue;
    const opener = headedOpener(held);
    if (wrote === undefined || opener === undefined) return undefined;
    const aligned = acceptedOpener(headedOpener(wrote), held, opener);
    if (aligned === undefined) return undefined;
    if (aligned.reordered) lines.push(reorderedBlockLine(index + 1, opener));
  }
  return lines;
}

const STORED_LINE_QUOTED = 200;

function quotedStoredLine(characters: readonly string[], from: number): string {
  const shown = characters.slice(from, from + STORED_LINE_QUOTED);
  const quote = JSON.stringify(shown.join(""));
  const cutAfter = from + shown.length < characters.length;
  if (from === 0 && !cutAfter) return quote;
  const cut = from === 0 ? "after" : cutAfter ? "before and after" : "before the last";
  return `${quote} (cut ${cut} ${shown.length} of its ${characters.length} characters)`;
}

interface LineWord {
  readonly text: string;
  readonly attribute: boolean;
}

function lineWords(line: string, opener: HeadedOpener | undefined): LineWord[] {
  const plain = (text: string): LineWord[] =>
    (text.match(/\s+|\S+/g) ?? []).map((word) => ({ text: word, attribute: false }));
  if (opener === undefined) return plain(line);
  const words = plain(opener.head);
  for (const [index, gap] of opener.gaps.entries()) {
    if (gap !== "") words.push({ text: gap, attribute: false });
    const attribute = opener.attributes[index];
    if (attribute !== undefined) words.push({ text: attribute.text, attribute: true });
  }
  words.push({ text: "}", attribute: false });
  return words;
}

function wordText(word: LineWord, from = 0, characters = Array.from(word.text)): string {
  if (word.attribute) return `the attribute ${word.text}`;
  return `${/\S/.test(word.text) ? "the word" : "the space"} ${quotedStoredLine(characters, from)}`;
}

function wordDifference(written: readonly LineWord[], holds: readonly LineWord[]): string {
  let before = 0;
  for (let index = 0; index < Math.max(written.length, holds.length); index += 1) {
    const given = written[index];
    const stored = holds[index];
    if (given !== undefined && stored !== undefined && given.text === stored.text) {
      before += Array.from(given.text).length;
      continue;
    }
    if (given === undefined && stored !== undefined) {
      return `ends after character ${before}, where Dispatch goes on with ${wordText(stored)}`;
    }
    if (given !== undefined && stored === undefined) {
      return `reads ${wordText(given)} at character ${before + 1}, where Dispatch ends the line`;
    }
    if (given !== undefined && stored !== undefined) {
      const wrote = Array.from(given.text);
      const held = Array.from(stored.text);
      let from = 0;
      if (
        !given.attribute &&
        !stored.attribute &&
        Math.max(wrote.length, held.length) > STORED_LINE_QUOTED
      ) {
        while (from < wrote.length && wrote[from] === held[from]) from += 1;
        const tail = Math.max(0, from - STORED_LINE_QUOTED);
        if (from === wrote.length) {
          return `ends ${wordText(given, tail, wrote)} after character ${before + from}, where Dispatch goes on with ${wordText(stored, from, held)}`;
        }
        if (from === held.length) {
          return `reads ${wordText(given, from, wrote)} at character ${before + from + 1}, where Dispatch ends ${wordText(stored, tail, held)}`;
        }
      }
      return `reads ${wordText(given, from, wrote)} at character ${before + from + 1}, where Dispatch stores ${wordText(stored, from, held)}`;
    }
  }
  return "differs from the line Dispatch stores";
}

function attributeDifference(
  line: number,
  given: HeadedOpener,
  stored: HeadedOpener
): string | undefined {
  const written = attributesByName(given.attributes);
  if (written === undefined) return undefined;
  for (const attribute of stored.attributes) {
    const source = written.get(attribute.name);
    if (source === undefined)
      return `Dispatch adds the attribute ${attribute.text} to line ${line}`;
    if (!sameAttributeValue(source, attribute)) {
      return `line ${line} holds the attribute ${source.text}, which Dispatch stores as ${attribute.text}`;
    }
  }
  const held = new Set(stored.attributes.map((attribute) => attribute.name));
  const dropped = given.attributes.find((attribute) => !held.has(attribute.name));
  return dropped === undefined
    ? undefined
    : `line ${line} holds the attribute ${dropped.text}, which Dispatch drops`;
}

function lineDifference(
  line: number,
  wrote: string,
  given: HeadedOpener | undefined,
  held: string,
  stored: HeadedOpener | undefined
): string {
  if (given === undefined || stored === undefined) {
    return `line ${line} ${wordDifference(lineWords(wrote, undefined), lineWords(held, undefined))}`;
  }
  const attribute = attributeDifference(line, given, stored);
  if (attribute !== undefined) return attribute;
  const aligned = inStoredOrder(given, stored);
  const source = aligned?.line ?? wrote;
  const words = lineWords(source, source === wrote ? given : headedOpener(source));
  return `line ${line}${rebuiltLineClause(aligned)} ${wordDifference(words, lineWords(held, stored))}`;
}

const ALIGNED_LINES = 256;
const LEFT_AT_WINDOW_END = 0.5;
const PAIR = 0;
const DROP = 1;
const WRITE = 2;

function lineMoves(
  written: readonly string[],
  holds: readonly string[],
  writtenGoesOn: boolean,
  holdsGoesOn: boolean
): Uint8Array {
  const width = holds.length + 1;
  const moves = new Uint8Array((written.length + 1) * width).fill(DROP);
  moves.fill(WRITE, written.length * width);
  const heldBlank = holds.map((held) => held.trim() === "");
  const heldLeft = writtenGoesOn ? LEFT_AT_WINDOW_END : 1;
  const writtenLeft = holdsGoesOn ? LEFT_AT_WINDOW_END : 1;
  let below = Array.from({ length: width }, (_, column) => (holds.length - column) * heldLeft);
  for (let row = written.length - 1; row >= 0; row -= 1) {
    const wrote = written[row] as string;
    const blank = wrote.trim() === "";
    const costs = new Array<number>(width).fill((written.length - row) * writtenLeft);
    for (let column = holds.length - 1; column >= 0; column -= 1) {
      const change =
        wrote === holds[column] ? 0 : blank === heldBlank[column] ? 1 : Number.POSITIVE_INFINITY;
      const paired = (below[column + 1] as number) + change;
      const dropped = (below[column] as number) + 1;
      const cost = Math.min(paired, dropped, (costs[column + 1] as number) + 1);
      costs[column] = cost;
      moves[row * width + column] = cost === paired ? PAIR : cost === dropped ? DROP : WRITE;
    }
    below = costs;
  }
  return moves;
}

interface LinePair {
  readonly givenLine: number;
  readonly given: string | undefined;
  readonly storedLine: number;
  readonly stored: string | undefined;
}

function differingLines(givenText: string, storedText: string): LinePair[] {
  const written = withoutFinalLineFeed(givenText).split("\n");
  const holds = withoutFinalLineFeed(storedText).split("\n");
  const pairs: LinePair[] = [];
  let row = 0;
  let column = 0;
  while (row < written.length || column < holds.length) {
    if (written[row] === holds[column]) {
      row += 1;
      column += 1;
      continue;
    }
    const top = row;
    const left = column;
    const window = holds.slice(left, left + ALIGNED_LINES);
    const moves = lineMoves(
      written.slice(top, top + ALIGNED_LINES),
      window,
      top + ALIGNED_LINES < written.length,
      left + ALIGNED_LINES < holds.length
    );
    while (
      (row < written.length || column < holds.length) &&
      Math.max(row - top, column - left) < ALIGNED_LINES / 2
    ) {
      const move = moves[(row - top) * (window.length + 1) + column - left];
      const given = move === WRITE ? undefined : written[row];
      const stored = move === DROP ? undefined : holds[column];
      const accepted =
        given === stored ||
        (given !== undefined &&
          stored !== undefined &&
          acceptedOpener(headedOpener(given), stored, headedOpener(stored)) !== undefined);
      if (!accepted) pairs.push({ givenLine: row + 1, given, storedLine: column + 1, stored });
      if (move !== WRITE) row += 1;
      if (move !== DROP) column += 1;
    }
  }
  return pairs;
}

function pairDifference({ givenLine, given, storedLine, stored }: LinePair): string {
  if (stored === undefined) {
    return `the store drops line ${givenLine}, ${quotedStoredLine(Array.from(given ?? ""), 0)}`;
  }
  if (given === undefined) {
    return `the store writes a line ${storedLine}, ${quotedStoredLine(Array.from(stored), 0)}`;
  }
  return lineDifference(givenLine, given, headedOpener(given), stored, headedOpener(stored));
}

function bothForms({ givenLine, given, storedLine, stored }: LinePair): string {
  const wrote = Array.from(given ?? "");
  const held = Array.from(stored ?? "");
  let same = 0;
  if (Math.max(wrote.length, held.length) > STORED_LINE_QUOTED) {
    while (same < wrote.length && wrote[same] === held[same]) same += 1;
  }
  const from = Math.max(0, same - STORED_LINE_QUOTED / 2);
  return [
    given === undefined
      ? "given: no line"
      : `given line ${givenLine}: ${quotedStoredLine(wrote, from)}`,
    stored === undefined
      ? "stored: no line"
      : `stored line ${storedLine}: ${quotedStoredLine(held, from)}`,
  ].join("\n");
}

const STORED_TEXT_PRINTED = 2000;

function storedTextPrinted(stored: string): { readonly text: string; readonly cut: string } {
  if (stored.length <= STORED_TEXT_PRINTED) return { text: stored, cut: "" };
  const head = stored.slice(0, STORED_TEXT_PRINTED);
  const lastLineFeed = head.lastIndexOf("\n");
  const text = lastLineFeed === -1 ? head : head.slice(0, lastLineFeed + 1);
  return {
    text,
    cut: `\nThe text below is cut after ${text.length} of its ${stored.length} characters: change the lines named above and send the text again.`,
  };
}

function storedTextProblem(given: string, stored: string, name: string): string {
  const asBytes = pathKeepsBytesOf(name)
    ? ` To keep the text as you wrote it, send it as a file with ${PATH_KEEPS_BYTES}.`
    : "";
  const printed = storedTextPrinted(stored);
  const differences = differingLines(given, stored);
  return [
    `Dispatch stores this text under another spelling: ${pairDifference(differences[0] as LinePair)}.`,
    ` Send the text Dispatch stores, which is between the two marker lines below.${asBytes}`,
    "\nEach line that differs, as given and as Dispatch stores it:\n",
    differences.map(bothForms).join("\n"),
    `${printed.cut}\n--- the text Dispatch stores ---\n${printed.text}`,
    "--- end of the text Dispatch stores ---",
  ].join("");
}

function withoutFinalLineFeed(text: string): string {
  return text.endsWith("\n") ? text.slice(0, -1) : text;
}

export function storedUpload(
  given: string,
  stored: string,
  name: string
): { readonly sent: string; readonly reordered: readonly string[] } | { readonly refusal: string } {
  if (withoutFinalLineFeed(stored) === withoutFinalLineFeed(given)) {
    return { sent: given, reordered: [] };
  }
  const reordered = attributeOrderNotices(given, stored);
  return reordered === undefined
    ? { refusal: storedTextProblem(given, stored, name) }
    : { sent: stored, reordered };
}
