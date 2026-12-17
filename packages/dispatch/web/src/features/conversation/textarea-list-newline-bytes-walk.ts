import { otherDelimiter } from "./textarea-list-inline";
import { boxSpelledAt, opensWithBlockOpener } from "./textarea-list-marker";

/** The ways the bytes of a paragraph's words a split cuts stand in a form (`bytesAtStart`), as the
 *  byte rule reads them (`textarea-list-newline-bytes.ts`). */

/** A byte of a block's words in its text, by its offset, the line of the block it stands on, from
 *  0, its place in that line's words, and the columns of blanks before those words past the
 *  line's containers, none on the block's first line (`wordBytes`). */
export interface WordByte {
  readonly at: number;
  readonly char: string;
  readonly line: number;
  readonly column: number;
  readonly indent: number;
}

/** The offset past the last of `bytes`, 0 where there are none. */
export function pastBytes(bytes: readonly WordByte[]): number {
  return (bytes.at(-1)?.at ?? -1) + 1;
}

/** Whether the backslash `bytes[index]` escapes what the key's escape pass escapes at the start of
 *  a line of words that a split moves or writes on a new marker line: what can open block syntax
 *  right at the line's first byte (`opensWithBlockOpener`), but a `>` four or more columns past
 *  the line's containers, where neither reading opens a quote, a task's box at the block's first
 *  byte, the one place GFM reads a task, or the `.` or `)` after the digits that open the line. */
export function lineEscape(bytes: readonly WordByte[], index: number): boolean {
  const { column, indent, line } = bytes[index];
  if (indent > 3 && bytes[index + 1]?.char === ">") return false;
  let end = index + 1;
  while (end < bytes.length && bytes[end].char !== "\n") end++;
  const after = bytes
    .slice(index + 1, end)
    .map((byte) => byte.char)
    .join("");
  if (column === 0) {
    return (line === 0 && boxSpelledAt(after, 0)) || opensWithBlockOpener(after, { digits: false });
  }
  const digits = index >= column ? bytes.slice(index - column, index) : [];
  return /^\d{1,9}$/.test(digits.map((byte) => byte.char).join("")) && /^[.)]/.test(after);
}

/** What a split may change of the bytes of the words it cuts (`bytesAtStart`): the offsets of the
 *  characters that may take a backslash before them (`escapes`), the delimiters that may take the
 *  other emphasis character, by the mark each is a delimiter of (`respells`), the offsets of the
 *  bytes it may leave out (`drops`) and of the line breaks inside a code span it may write as one
 *  space (`joins`), and, by their place among the paragraph's marks, the emphases and strongs among
 *  those it may leave out, which it may leave out only where it needs to (`nested`, `marksKept`),
 *  with the offsets of their delimiters (`choices`); and the run of ASCII punctuation the person
 *  wrote as words that each such character stands in (`literals`, `literalRuns`). */
export interface ByteChanges {
  readonly escapes: ReadonlySet<number>;
  readonly respells: ReadonlyMap<number, number>;
  readonly drops: ReadonlySet<number>;
  readonly joins: ReadonlySet<number>;
  readonly nested: readonly number[];
  readonly choices: ReadonlySet<number>;
  readonly literals: ReadonlyMap<number, readonly [number, number]>;
}

/** A delimiter a form writes with the other emphasis character: where it stands in the form, and
 *  the mark it is a delimiter of, by its place among the paragraph's marks. */
export interface RespelledByte {
  readonly at: number;
  readonly mark: number;
}

/** A backslash a form puts before a byte of a paragraph's words: where it stands in the form
 *  (`slash`) and among its bytes (`index`), and the offset of the byte it escapes (`byte`). */
export interface EscapedByte {
  readonly slash: number;
  readonly index: number;
  readonly byte: number;
}

/** How bytes of a paragraph's words stand in a form (`bytesAtStart`): how many written bytes they
 *  take (`taken`), the delimiters written with the other emphasis character (`respelled`), each
 *  backslash put before one of them (`escaped`), and the bytes left out (`dropped`), each by where
 *  it stands, or would stand, in the form, as a strong's or emphasis' delimiter does (`places`). */
export interface BytesHeld {
  readonly taken: number;
  readonly respelled: readonly RespelledByte[];
  readonly escaped: readonly EscapedByte[];
  readonly dropped: ReadonlySet<number>;
  readonly places: ReadonlyMap<number, number>;
}

/** One change a reading of bytes makes (`bytesAtStart`), after the changes before it on its way
 *  (`before`): where a delimiter stands, or would stand, in the form (`place`), a byte left out,
 *  which stands there too (`drop`), a backslash put before one (`escape`), or a delimiter written
 *  with the other emphasis character (`respell`). The ways that part at a choice share the changes
 *  before it. */
type HeldStep = { readonly before: HeldStep | undefined } & (
  | { readonly kind: "place" | "drop"; readonly byte: number; readonly stands: number }
  | { readonly kind: "escape"; readonly escaped: EscapedByte }
  | { readonly kind: "respell"; readonly respelled: RespelledByte }
);

/** What the changes up to `last` hold, in their order, with `taken` (`BytesHeld`). */
function heldBy(last: HeldStep | undefined, taken: number): BytesHeld {
  const steps: HeldStep[] = [];
  for (let step = last; step !== undefined; step = step.before) steps.push(step);
  const dropped = new Set<number>();
  const escaped: EscapedByte[] = [];
  const places = new Map<number, number>();
  const respelled: RespelledByte[] = [];
  for (const step of steps.reverse()) {
    if (step.kind === "escape") escaped.push(step.escaped);
    else if (step.kind === "respell") respelled.push(step.respelled);
    else {
      if (step.kind === "drop") dropped.add(step.byte);
      places.set(step.byte, step.stands);
    }
  }
  return { dropped, escaped, places, respelled, taken };
}

/** Each way `source`, bytes of a paragraph's words, stand in `written` from its byte `from` on
 *  (`BytesHeld`): each byte as it was, or with a backslash before it where `changes` allows one or
 *  the key's escape pass escapes a line's start (`lineEscape`), or after the empty link `[]()` that
 *  pass puts before an HTML tag that opens a line, as a backslash would turn the tag into text, or
 *  as the other emphasis character where `changes` allows it, or a line break as one space where
 *  it allows that, or left out where it allows that, before any other reading where `dropFirst`,
 *  as a delimiter left out can stand where the split writes one of the same character. A
 *  delimiter of `changes`' `choices` is read both ways, kept first and then left out, since only
 *  some of them may need to go. None where a byte stands otherwise. */
export function* bytesAtStart(
  source: readonly WordByte[],
  written: readonly WordByte[],
  from: number,
  { choices, drops, escapes, joins, respells }: ByteChanges,
  dropFirst: boolean
): Generator<BytesHeld> {
  type Read = { readonly at: number; readonly held: HeldStep | undefined } | undefined;
  // Where `at` goes on past `byte` read as it stands in the form, with what it changes after
  // `held`; undefined where it stands there in none of those readings.
  const read = (byte: WordByte, at: number, held: HeldStep | undefined): Read => {
    const { char } = byte;
    const here = written[at]?.char;
    const next = written[at + 1]?.char;
    const mark = respells.get(byte.at);
    const escaped = (): Read => ({
      at: at + 2,
      held: {
        before: held,
        escaped: { byte: byte.at, index: at, slash: written[at].at },
        kind: "escape",
      },
    });
    if (char === "\\" && here === "\\" && next === "\\" && escapes.has(byte.at)) return escaped();
    if (here === char) return { at: at + 1, held };
    // A run of `*`, `_`, `~` or backticks escaped at its first character, as at a line's start, may
    // be escaped whole: a run left half-escaped can pair or fence where the whole one would not.
    const runGoesOn =
      /^[*_~`]$/.test(char) && written[at - 1]?.char === char && written[at - 2]?.char === "\\";
    if (
      here === "\\" &&
      next === char &&
      (escapes.has(byte.at) || lineEscape(written, at) || runGoesOn)
    ) {
      return escaped();
    }
    const tag =
      char === "<" &&
      written[at]?.column === 0 &&
      written
        .slice(at, at + 5)
        .map((each) => each.char)
        .join("") === "[]()<";
    if (tag) return { at: at + 5, held };
    if (mark !== undefined && here === otherDelimiter(char)) {
      return {
        at: at + 1,
        held: { before: held, kind: "respell", respelled: { at: written[at].at, mark } },
      };
    }
    if (char !== "\n" || here !== " " || !joins.has(byte.at)) return undefined;
    let past = at + 1;
    while (written[past]?.char === " " || written[past]?.char === "\t") past++;
    return { at: past, held };
  };
  // A way on from the byte `place` of `source` and the byte `at` of `written` reads the same
  // whatever came before it, so one that came to no end once is not walked again (`dead`). Each
  // way walked is a visit, open while it or a way it parted into is.
  interface Visit {
    readonly key: number;
    readonly parent: Visit | undefined;
    open: number;
    ended: boolean;
  }
  interface Way {
    readonly place: number;
    readonly at: number;
    readonly held: HeldStep | undefined;
    readonly parent: Visit | undefined;
  }
  const dead = new Set<number>();
  const close = (visit: Visit | undefined) => {
    for (let each = visit; each !== undefined; each = each.parent) {
      each.open--;
      if (each.open > 0) return;
      if (!each.ended) dead.add(each.key);
    }
  };
  const ways: Way[] = [{ at: from, held: undefined, parent: undefined, place: 0 }];
  for (let way = ways.pop(); way !== undefined; way = ways.pop()) {
    const key = way.place * (written.length + 1) + way.at;
    if (dead.has(key)) {
      close(way.parent);
      continue;
    }
    const visit: Visit = { ended: false, key, open: 1, parent: way.parent };
    let { at, held } = way;
    let ends = true;
    for (let place = way.place; place < source.length; place++) {
      const byte = source[place];
      const stands = written[at]?.at ?? pastBytes(written);
      if (respells.has(byte.at)) held = { before: held, byte: byte.at, kind: "place", stands };
      if (choices.has(byte.at)) {
        // The way that keeps the byte goes first: it is taken off the stack first.
        const dropped: HeldStep = { before: held, byte: byte.at, kind: "drop", stands };
        ways.push({ at, held: dropped, parent: visit, place: place + 1 });
        const kept = read(byte, at, held);
        if (kept !== undefined) ways.push({ ...kept, parent: visit, place: place + 1 });
        visit.open += kept === undefined ? 1 : 2;
        ends = false;
        break;
      }
      const kept = dropFirst && drops.has(byte.at) ? undefined : read(byte, at, held);
      if (kept !== undefined) ({ at, held } = kept);
      else if (drops.has(byte.at)) held = { before: held, byte: byte.at, kind: "drop", stands };
      else {
        ends = false;
        break;
      }
    }
    if (ends) {
      for (let each: Visit | undefined = visit; each !== undefined && !each.ended; ) {
        each.ended = true;
        each = each.parent;
      }
      yield heldBy(held, at - from);
    }
    close(visit);
  }
}
