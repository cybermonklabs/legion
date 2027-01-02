import {
  type DirectiveAttribute,
  PATH_KEEPS_BYTES,
  pathKeepsBytesOf,
  runOf,
  typedFenceBrace,
} from "@legion/contracts";
import { cutText } from "@legion/contracts/text-cut";
import { sameAttributeValue, type TypedOpener, typedOpenerAt } from "../typed-block-opener";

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
  const named = `${opener.type} block${opener.id === undefined ? "" : ` ${opener.id}`}`;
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

interface TextLine {
  readonly text: string;
  readonly blank: boolean;
  readonly underline: boolean;
  readonly words: ReadonlySet<string>;
  readonly phrase: string;
}

function textLines(text: string): TextLine[] {
  return withoutFinalLineFeed(text)
    .split(/(?<=\r)(?!\n)|\n/)
    .map((line, index, lines) => {
      const words = line.replace(/&#?\w+;/g, " ").match(/[\p{L}\p{N}]+/gu) ?? [];
      return {
        text: line,
        blank: line.trim() === "",
        underline: /^\s*(?:-+|=+)\s*$/.test(line) && (lines[index - 1] ?? "").trim() !== "",
        words: new Set(words),
        phrase: ` ${words.join(" ")} `,
      };
    });
}

const ALIGNED_LINES = 256;
const LEFT_AT_WINDOW_END = 0.5;
const PAIR = 0;
const DROP = 1;
const WRITE = 2;
const JOIN = 3;

function aloneCost(line: TextLine): number {
  return line.blank ? 0.1 : 1;
}

function pairCost(wrote: TextLine, held: TextLine, shared: number): number {
  const sameRole = wrote.underline === held.underline;
  if (wrote.text === held.text) return sameRole ? 0 : 1;
  if (wrote.blank !== held.blank) return Number.POSITIVE_INFINITY;
  if (wrote.blank) return aloneCost(wrote);
  const fewer = Math.min(wrote.words.size, held.words.size);
  if (fewer === 0) return sameRole && wrote.words.size === held.words.size ? 1 : 1.95;
  if (shared < fewer) return 1.95 - (0.9 * shared) / fewer;
  const begins = held.phrase.startsWith(wrote.phrase) || wrote.phrase.startsWith(held.phrase);
  return begins ? 1 : 1.05;
}

function joinCost(wrote: TextLine, held: TextLine, shared: number): number {
  const { size } = wrote.words;
  const kept =
    size === 0 ? !wrote.blank && held.text.includes(wrote.text.trim()) : shared * 2 > size;
  if (!kept) return Number.POSITIVE_INFINITY;
  return held.phrase.includes(wrote.phrase) ? 0.55 : 1.1 - shared / Math.max(1, size) / 2;
}

function lineMoves(
  written: readonly TextLine[],
  before: TextLine | undefined,
  holds: readonly TextLine[],
  writtenGoesOn: boolean,
  holdsGoesOn: boolean
): Uint8Array {
  const width = holds.length + 1;
  const moves = new Uint8Array((written.length + 1) * width);
  moves.fill(WRITE, written.length * width);
  const columnsAfter = new Map<string, number[]>();
  const joinable = [before, ...holds];
  for (const [column, held] of joinable.entries()) {
    for (const word of held?.words ?? []) {
      const columns = columnsAfter.get(word);
      if (columns === undefined) columnsAfter.set(word, [column]);
      else columns.push(column);
    }
  }
  const heldLeft = writtenGoesOn ? LEFT_AT_WINDOW_END : 1;
  const writtenLeft = holdsGoesOn ? LEFT_AT_WINDOW_END : 1;
  let below = new Array<number>(width).fill(0);
  for (let column = holds.length - 1; column >= 0; column -= 1) {
    below[column] = (below[column + 1] as number) + aloneCost(holds[column] as TextLine) * heldLeft;
  }
  for (let row = written.length - 1; row >= 0; row -= 1) {
    const wrote = written[row] as TextLine;
    const shared = new Uint32Array(width);
    for (const word of wrote.words) {
      for (const column of columnsAfter.get(word) ?? []) {
        shared[column] = (shared[column] as number) + 1;
      }
    }
    const costs = new Array<number>(width);
    for (let column = holds.length; column >= 0; column -= 1) {
      const held = holds[column];
      const previous = joinable[column];
      const paired =
        held === undefined
          ? Number.POSITIVE_INFINITY
          : (below[column + 1] as number) + pairCost(wrote, held, shared[column + 1] as number);
      const joined =
        previous === undefined
          ? Number.POSITIVE_INFINITY
          : (below[column] as number) + joinCost(wrote, previous, shared[column] as number);
      const dropped =
        (below[column] as number) + aloneCost(wrote) * (held === undefined ? writtenLeft : 1);
      const added =
        held === undefined
          ? Number.POSITIVE_INFINITY
          : (costs[column + 1] as number) + aloneCost(held);
      const cost = Math.min(paired, joined, dropped, added);
      costs[column] = cost;
      moves[row * width + column] =
        cost === joined ? JOIN : cost === paired ? PAIR : cost === dropped ? DROP : WRITE;
    }
    below = costs;
  }
  return moves;
}

interface NumberedLine {
  readonly line: number;
  readonly text: string;
}

interface LinePair {
  readonly given: readonly NumberedLine[];
  readonly stored: NumberedLine | undefined;
}

function differingLines(givenText: string, storedText: string): LinePair[] {
  const written = textLines(givenText);
  const holds = textLines(storedText);
  const pairs: Array<LinePair & { readonly given: NumberedLine[] }> = [];
  let row = 0;
  let column = 0;
  while (row < written.length || column < holds.length) {
    if (written[row]?.text === holds[column]?.text) {
      row += 1;
      column += 1;
      continue;
    }
    const top = row;
    const left = column;
    const window = holds.slice(left, left + ALIGNED_LINES);
    const moves = lineMoves(
      written.slice(top, top + ALIGNED_LINES),
      holds[left - 1],
      window,
      top + ALIGNED_LINES < written.length,
      left + ALIGNED_LINES < holds.length
    );
    while (
      (row < written.length || column < holds.length) &&
      Math.max(row - top, column - left) < ALIGNED_LINES / 2
    ) {
      const move = moves[(row - top) * (window.length + 1) + column - left];
      const given = move === WRITE ? undefined : written[row]?.text;
      const stored = move === PAIR || move === WRITE ? holds[column]?.text : undefined;
      const accepted =
        given === stored ||
        (given !== undefined &&
          stored !== undefined &&
          acceptedOpener(headedOpener(given), stored, headedOpener(stored)) !== undefined);
      const givenLines = given === undefined ? [] : [{ line: row + 1, text: given }];
      const last = pairs.at(-1);
      if (move === JOIN && last?.stored?.line === column) last.given.push(...givenLines);
      else if (!accepted) {
        pairs.push({
          given: givenLines,
          stored: stored === undefined ? undefined : { line: column + 1, text: stored },
        });
      }
      if (move !== WRITE) row += 1;
      if (move === PAIR || move === WRITE) column += 1;
    }
  }
  return pairs;
}

function pairDifference({ given: [given], stored }: LinePair): string {
  if (stored === undefined) {
    return `the store drops line ${given?.line}, ${quotedStoredLine(Array.from(given?.text ?? ""), 0)}`;
  }
  if (given === undefined) {
    return `the store writes a line ${stored.line}, ${quotedStoredLine(Array.from(stored.text), 0)}`;
  }
  return lineDifference(
    given.line,
    given.text,
    headedOpener(given.text),
    stored.text,
    headedOpener(stored.text)
  );
}

interface Span {
  readonly from: number;
  readonly to: number;
}

interface PartedSpans {
  readonly given: Span;
  readonly stored: Span;
}

const MEETING_LENGTH = 8;
const MEETING_REACH = 1000;

function nextMeeting(
  wrote: readonly string[],
  row: number,
  held: readonly string[],
  column: number
): readonly [number, number] {
  const writtenLeft = wrote.length - row;
  const heldLeft = held.length - column;
  const reach = Math.min(MEETING_REACH, writtenLeft + heldLeft);
  for (let distance = 1; distance <= reach; distance += 1) {
    const most = Math.min(distance, writtenLeft);
    for (let skipped = Math.max(0, distance - heldLeft); skipped <= most; skipped += 1) {
      const added = distance - skipped;
      let same = 0;
      while (same < MEETING_LENGTH && wrote[row + skipped + same] === held[column + added + same]) {
        same += 1;
      }
      if (same === MEETING_LENGTH) return [skipped, added];
    }
  }
  return [Math.min(MEETING_REACH, writtenLeft), Math.min(MEETING_REACH, heldLeft)];
}

function partedSpans(wrote: readonly string[], held: readonly string[]): PartedSpans[] {
  if (Math.max(wrote.length, held.length) <= STORED_LINE_QUOTED) {
    return [{ given: { from: 0, to: wrote.length }, stored: { from: 0, to: held.length } }];
  }
  const around = STORED_LINE_QUOTED / 2;
  const spans: PartedSpans[] = [];
  let row = 0;
  let column = 0;
  while (row < wrote.length || column < held.length) {
    if (wrote[row] === held[column]) {
      row += 1;
      column += 1;
      continue;
    }
    const last = spans.at(-1);
    const joins = last !== undefined && last.given.to >= row - around;
    if (joins) spans.pop();
    const given = joins ? last.given.from : Math.max(0, row - around);
    const stored = joins ? last.stored.from : Math.max(0, column - around);
    const [skipped, added] = nextMeeting(wrote, row, held, column);
    row += skipped;
    column += added;
    spans.push({
      given: { from: given, to: Math.min(wrote.length, row + around) },
      stored: { from: stored, to: Math.min(held.length, column + around) },
    });
  }
  return spans;
}

function quotedPart(name: string, characters: readonly string[], { from, to }: Span): string[] {
  const whole = from <= 0 && to >= characters.length;
  const first = Math.max(0, from);
  const end = Math.min(characters.length, to);
  if (!whole && first >= end) return [];
  const quote = JSON.stringify(characters.slice(first, end).join(""));
  const place = whole ? "" : ` (characters ${first + 1} to ${end} of ${characters.length})`;
  return [`${name}: ${quote}${place}`];
}

function bothForms({ given, stored }: LinePair): string {
  const lines = given.map(({ line, text }) => ({ line, characters: Array.from(text) }));
  if (stored === undefined) {
    return [
      ...lines.map(
        ({ line, characters }) => `given line ${line}: ${quotedStoredLine(characters, 0)}`
      ),
      "stored: no line",
    ].join("\n");
  }
  const wrote = Array.from(given.map(({ text }) => text).join("\n"));
  const held = Array.from(stored.text);
  return partedSpans(wrote, held)
    .flatMap((spans) => {
      let start = 0;
      const parts = lines.flatMap(({ line, characters }) => {
        const { from, to } = spans.given;
        const span = { from: from - start, to: to - start };
        start += characters.length + 1;
        return quotedPart(`given line ${line}`, characters, span);
      });
      return [
        ...(lines.length === 0 ? ["given: no line"] : parts),
        ...quotedPart(`stored line ${stored.line}`, held, spans.stored),
      ];
    })
    .join("\n");
}

const STORED_TEXT_PRINTED = 2000;

function storedTextPrinted(stored: string): { readonly text: string; readonly cut: string } {
  if (stored.length <= STORED_TEXT_PRINTED) return { text: stored, cut: "" };
  const head = cutText(stored, STORED_TEXT_PRINTED);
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
  const [first] = differences;
  const difference =
    first === undefined
      ? "each line reads the same, but the characters that end the lines differ"
      : pairDifference(first);
  return [
    `Dispatch stores this text under another spelling: ${difference}.`,
    ` Send the text Dispatch stores, which is between the two marker lines below.${asBytes}`,
    first === undefined ? "" : "\nEach line that differs, as given and as Dispatch stores it:\n",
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
