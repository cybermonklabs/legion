import { sourceLine } from "./textarea-list-box-reading";
import type { Inline } from "./textarea-list-reading";

/**
 * A paragraph's words as micromark 4.0.2 reads them beside delimiter runs, and its pairing of those
 * runs as arithmetic over characters, with no parse: the run table of the box's reading of the
 * whole text (`paragraphRuns`), so a reference and a footnote call are what the text's definitions
 * make them, the flags of a run beside its neighbours, and the pairs its attention construct and
 * GFM's strikethrough form among a stretch of words. The newline key's split inside marks and its
 * byte rule both read characters through this module alone.
 */

/** A delimiter character of strong and emphasis, `*` or `_`, or of strikethrough, `~`. */
export type Delimiter = "*" | "_" | "~";

/** Which resolver micromark runs first over a paragraph's words: the construct first used in them
 *  (`create-tokenizer.js`, `addResult`). Inside a link's words, strikethrough first (`insideSpan`,
 *  where an extension's constructs go before the core's). */
export type FirstKind = "attention" | "strike";

/** What a cell of a scope's words is to the split: a delimiter of a mark of the box's reading, by
 *  the mark's start and whether it opens it, or a literal delimiter character, a backtick of a
 *  string no code span holds among them. */
export type Owner = { readonly mark: number; readonly open: boolean } | "literal";

/** An ASCII punctuation character, which a backslash escapes. */
export const ASCII_PUNCTUATION = /^[!-/:-@[-`{-~]$/;

/** How micromark classes a character beside a delimiter run: a word character, Unicode
 *  whitespace, a line's start or end included, or Unicode punctuation or a symbol
 *  (`classifyCharacter`). */
export function classOf(char: string | undefined): "word" | "space" | "mark" {
  if (char === undefined || char === "" || /^\s/u.test(char)) return "space";
  return /^[\p{P}\p{S}]/u.test(char) ? "mark" : "word";
}

/** Whether a run of `char` between the characters `before` and `after` can open (`open`) or close
 *  (`close`) a mark, as micromark reads delimiters (`attention.js:216-219`, `syntax.js:137-138`):
 *  a line's start or end is whitespace, and for `*` and `_`, another delimiter character beside
 *  the run lets it open or close on that side, where the flanking rules alone would not; `_`
 *  opens inside a word only after punctuation and closes inside one only before it. */
export function runFlags(char: Delimiter, before: string | undefined, after: string | undefined) {
  const b = classOf(before);
  const a = classOf(after);
  const open = a === "word" || (a === "mark" && b !== "word");
  const close = b === "word" || (b === "mark" && a !== "word");
  if (char === "~") return { close, open };
  const opens = open || /^[*_~]/.test(after ?? "");
  const closes = close || /^[*_~]/.test(before ?? "");
  if (char === "*") return { close: closes, open: opens };
  return { close: closes && (a !== "word" || !opens), open: opens && (b !== "word" || !closes) };
}

/** A run of delimiters as micromark tokenizes it among cells (`pairCells`): its character, its
 *  first cell (`first`) and how many it has (`length`), the first of the characters it has left
 *  (`start`) and how many (`len`), whether it can open and close, whether it is still a sequence
 *  (`alive`), whether it is tried as a closer when reached (`closes`), and whether a pair that
 *  closes past the cells took it out (`fenced`). */
export interface Sequence {
  readonly char: Delimiter;
  readonly first: number;
  readonly length: number;
  start: number;
  len: number;
  readonly open: boolean;
  readonly close: boolean;
  alive: boolean;
  readonly closes: boolean;
  fenced: boolean;
}

/** Two runs micromark pairs (`pairCells`): the cells of the opening delimiters and of the closing
 *  ones, each from its first cell to past its last. */
export interface CellPair {
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
}

const NO_CELLS: ReadonlySet<number> = new Set();

/** Whether `cells[at]` is the character an escape stands before: ASCII punctuation after an odd
 *  run of backslashes, which pair two by two from the run's start. */
function escapedAt(cells: readonly string[], at: number): boolean {
  if (!ASCII_PUNCTUATION.test(cells[at] ?? "")) return false;
  let slashes = 0;
  while (cells[at - 1 - slashes] === "\\") slashes++;
  return slashes % 2 === 1;
}

/** The runs of delimiters among `cells` as micromark tokenizes them (`Sequence`): runs of `*` or
 *  `_` of any length and of one or two `~` (three or more never strike, and a `~` right after an
 *  unescaped `~` starts none), a backslash escaping the punctuation after it, and no run whose
 *  first cell `noClose` holds tried as a closer; from the cell `from`, where a run or a cell no
 *  escape takes starts, to the cell `to`, where none goes on. */
function sequencesOf(
  cells: readonly string[],
  noClose: ReadonlySet<number>,
  from = 0,
  to = cells.length
): Sequence[] {
  const list: Sequence[] = [];
  let previous: string | undefined = cells[from - 1];
  let escaped = from > 0 && escapedAt(cells, from - 1);
  for (let at = from; at < to; ) {
    const char = cells[at];
    if (char === "\\" && ASCII_PUNCTUATION.test(cells[at + 1] ?? "")) {
      previous = cells[at + 1];
      escaped = true;
      at += 2;
      continue;
    }
    if (char === "*" || char === "_" || char === "~") {
      let past = at;
      while (cells[past] === char) past++;
      const length = past - at;
      const startsNone = char === "~" && previous === "~" && !escaped;
      if (char === "~" && (startsNone || length > 2)) {
        previous = "~";
        escaped = false;
        at = startsNone ? at + 1 : past;
        continue;
      }
      const { close, open } = runFlags(char, previous, cells[past]);
      list.push({
        alive: true,
        char,
        close,
        closes: close && !noClose.has(at),
        fenced: false,
        first: at,
        len: length,
        length,
        open,
        start: at,
      });
      previous = char;
      escaped = false;
      at = past;
      continue;
    }
    previous = char;
    escaped = false;
    at++;
  }
  return list;
}

/** What the resolvers leave of each run of a pairing (`pairRuns`), by its place: the first of the
 *  characters it has left (`start`) and how many (`len`), whether it is still a sequence
 *  (`alive`), and whether a pair that closes past the cells took it out (`fenced`). */
interface Paired {
  readonly pairs: CellPair[];
  readonly start: Int32Array;
  readonly len: Int32Array;
  readonly alive: Uint8Array;
  readonly fenced: Uint8Array;
}

/** What micromark pairs among the runs `list` (`pairCells`), which it reads only: its pairs, and
 *  each run's state after them (`Paired`). Where `takes` counts, before each cell, the cells another
 *  pairing of the same cells takes as delimiters, undefined as soon as this one takes a cell that
 *  one leaves, or leaves for good a cell it takes: a run's characters left once it is no longer a
 *  sequence, or at the end. */
function pairRuns(
  list: readonly Sequence[],
  first: FirstKind,
  fences: readonly number[],
  takes?: Int32Array
): Paired | undefined {
  const pairs: CellPair[] = [];
  const count = list.length;
  const start = new Int32Array(count);
  const len = new Int32Array(count);
  const alive = new Uint8Array(count).fill(1);
  const fenced = new Uint8Array(count);
  // The nearest run still a sequence at or after each run (`after`), and for each character the
  // nearest run at or before each run that is still a sequence that can open with it (`before`,
  // each entry one past its run's, past the run before the first), so a scan passes no run that
  // could not pair, and `end` links a run that is no longer a sequence past it: a scan halves the
  // links it follows. Only such runs are tried as openers, and only sequences as closers.
  const after = new Int32Array(count + 1);
  for (let index = 0; index <= count; index++) after[index] = index;
  const before = new Map<string, Int32Array>();
  for (const char of ["*", "_", "~"]) {
    const links = after.slice();
    for (let index = 0; index < count; index++) {
      if (!list[index].open || list[index].char !== char) links[index + 1] = index;
    }
    before.set(char, links);
  }
  for (let index = 0; index < count; index++) {
    start[index] = list[index].first;
    len[index] = list[index].length;
  }
  const nextAlive = (index: number) => {
    let at = index;
    while (after[at] !== at) {
      after[at] = after[after[at]];
      at = after[at];
    }
    return at;
  };
  const previousOpener = (links: Int32Array, index: number) => {
    let at = index + 1;
    while (links[at] !== at) {
      links[at] = links[links[at]];
      at = links[at];
    }
    return at - 1;
  };
  // Whether `takes` counts the cells from `from` to `to` taken, each or none.
  let departed = false;
  const holds = (from: number, to: number, each: boolean) =>
    takes === undefined || takes[to] - takes[from] === (each ? to - from : 0);
  const end = (index: number) => {
    alive[index] = 0;
    after[index] = index + 1;
    const links = before.get(list[index].char);
    if (links !== undefined) links[index + 1] = index;
    if (!holds(start[index], start[index] + len[index], false)) departed = true;
  };
  const resolve = (from: number, to: number, kind: FirstKind) => {
    for (let index = nextAlive(from); index < to && !departed; ) {
      const closer = list[index];
      const strike = closer.char === "~";
      const links = before.get(closer.char);
      let again = false;
      if (closer.closes && strike === (kind === "strike") && links !== undefined) {
        for (
          let open = previousOpener(links, index - 1);
          open >= from;
          open = previousOpener(links, open - 1)
        ) {
          const opener = list[open];
          if (strike) {
            if (len[open] !== len[index]) continue;
          } else if (
            (opener.close || closer.open) &&
            len[index] % 3 !== 0 &&
            (len[open] + len[index]) % 3 === 0
          ) {
            continue;
          }
          const use = strike ? len[index] : len[open] > 1 && len[index] > 1 ? 2 : 1;
          const openEnd = start[open] + len[open];
          const pair: CellPair = {
            close: [start[index], start[index] + use],
            open: [openEnd - use, openEnd],
          };
          pairs.push(pair);
          if (!holds(...pair.open, true) || !holds(...pair.close, true)) departed = true;
          inside(open + 1, index);
          len[open] -= use;
          len[index] -= use;
          start[index] += use;
          if (len[open] === 0) end(open);
          if (len[index] === 0) end(index);
          else again = true;
          break;
        }
      }
      if (!again) index = nextAlive(index + 1);
    }
  };
  const inside = (from: number, to: number) => {
    resolve(from, to, "strike");
    resolve(from, to, "attention");
    for (let index = nextAlive(from); index < to; index = nextAlive(index + 1)) end(index);
  };
  resolve(0, count, first);
  const fencedRuns = [
    ...new Set(
      fences.map((cell) =>
        list.findIndex((run) => run.first <= cell && cell < run.first + run.length)
      )
    ),
  ]
    .filter((index) => index !== -1)
    .sort((a, b) => b - a);
  for (const fence of fencedRuns) {
    resolve(fence + 1, count, "strike");
    resolve(fence + 1, count, "attention");
    for (let index = nextAlive(fence + 1); index < count; index = nextAlive(index + 1)) {
      fenced[index] = 1;
      end(index);
    }
  }
  resolve(0, count, first === "strike" ? "attention" : "strike");
  for (let index = nextAlive(0); index < count; index = nextAlive(index + 1)) {
    if (!holds(start[index], start[index] + len[index], false)) departed = true;
  }
  return departed ? undefined : { alive, fenced, len, pairs, start };
}

/** What micromark pairs among `cells`, characters of one scope's words, with the resolver
 *  `first` runs first, as its attention construct and GFM's strikethrough pair them
 *  (`attention.js`, `syntax.js`): runs read as `sequencesOf` reads them, a closer pairing with
 *  the nearest opener of its character that the rule of three on the runs' remaining lengths does
 *  not skip (strikethrough: of its length), two characters where both have two or more left, and
 *  every run between becoming words once a pair forms, after strikethrough then attention pair
 *  among them. A run whose first cell `noClose` holds is not tried as a closer, as one whose turn
 *  came before. A run whose first cell `fences` holds opens a mark that closes past the cells:
 *  once the resolver `first` names has run over them, the runs after it pair among themselves and
 *  become words, the last fence first, as they do when that mark's pair forms. Returns the pairs
 *  and every run (`Sequence`). */
export function pairCells(
  cells: readonly string[],
  first: FirstKind,
  noClose: ReadonlySet<number> = NO_CELLS,
  fences: readonly number[] = []
): { readonly pairs: CellPair[]; readonly sequences: readonly Sequence[] } {
  const list = sequencesOf(cells, noClose);
  const paired = pairRuns(list, first, fences);
  if (paired === undefined) throw new Error("A pairing with nothing to keep to departed from it");
  for (const [index, run] of list.entries()) {
    run.start = paired.start[index];
    run.len = paired.len[index];
    run.alive = paired.alive[index] === 1;
    run.fenced = paired.fenced[index] === 1;
  }
  return { pairs: paired.pairs, sequences: list };
}

/** For each of `variants`, cells of `cells` that hold `*` or `_` and are written with the other,
 *  the pairs micromark makes of the cells so written (`pairCells`) where they take the same cells
 *  as delimiters as the pairs of `cells`, `then`; undefined where they take others, told as soon as
 *  they take a cell `then` leaves or leave for good one it takes (`pairRuns`). The runs of `cells`
 *  are read once: a variant reads again only the runs its cells stand in or touch. */
export function* flippedPairings(
  cells: readonly string[],
  first: FirstKind,
  then: readonly CellPair[],
  variants: Iterable<readonly number[]>
): Generator<readonly CellPair[] | undefined> {
  const list = sequencesOf(cells, NO_CELLS);
  const takes = new Int32Array(cells.length + 1);
  const taken = new Uint8Array(cells.length);
  for (const { close, open } of then) {
    taken.fill(1, ...open);
    taken.fill(1, ...close);
  }
  for (let cell = 0; cell < cells.length; cell++) takes[cell + 1] = takes[cell] + taken[cell];
  // The run that holds `cell`, a cell a pair of `then` takes: the last that starts at or before it.
  const runAt = (cell: number) => {
    let low = 0;
    for (let high = list.length; low < high; ) {
      const middle = (low + high) >> 1;
      if (list[middle].first <= cell) low = middle + 1;
      else high = middle;
    }
    return low - 1;
  };
  const touches = (left: number, right: number) =>
    list[left].first + list[left].length === list[right].first;
  const flipped = [...cells];
  for (const changed of variants) {
    // A cell `then` leaves stays a character, now another one.
    if (changed.some((cell) => taken[cell] === 0)) {
      yield undefined;
      continue;
    }
    const spans: [number, number][] = [];
    for (const run of changed.map(runAt).sort((a, b) => a - b)) {
      let [low, high] = [run, run];
      while (low > 0 && touches(low - 1, low)) low--;
      while (high + 1 < list.length && touches(high, high + 1)) high++;
      const last = spans.at(-1);
      if (last !== undefined && low <= last[1] + 1) last[1] = Math.max(last[1], high);
      else spans.push([low, high]);
    }
    for (const cell of changed) flipped[cell] = cells[cell] === "*" ? "_" : "*";
    let runs: Sequence[] = [];
    let next = 0;
    for (const [low, high] of spans) {
      const end = list[high].first + list[high].length;
      runs = runs.concat(
        list.slice(next, low),
        sequencesOf(flipped, NO_CELLS, list[low].first, end)
      );
      next = high + 1;
    }
    runs = runs.concat(list.slice(next));
    for (const cell of changed) flipped[cell] = cells[cell];
    yield pairRuns(runs, first, [], takes)?.pairs;
  }
}

/** The resolver micromark runs first over the characters `cells` (`FirstKind`): the kind of their
 *  first run (`sequencesOf`); undefined where they hold none. */
export function firstKind(cells: readonly string[]): FirstKind | undefined {
  const run = sequencesOf(cells, NO_CELLS)[0];
  if (run === undefined) return undefined;
  return run.char === "~" ? "strike" : "attention";
}

/** A strong, emphasis or strikethrough mark of the box's reading: where it starts and ends, how
 *  many delimiter characters each side holds (`width`), its character, the scope its delimiters
 *  stand in, and the mark of the same kind it stands right inside, where it does (`sameKindParent`). */
export interface RunMark {
  readonly start: number;
  readonly end: number;
  readonly width: number;
  readonly char: Delimiter;
  readonly scope: number;
  readonly sameKindParent: number | undefined;
}

/** The words of one scope, the paragraph's or a link's, as cells in source order: each one character
 *  as micromark reads it beside a delimiter run (`chars`), its offset in the text (`offsets`), and
 *  its owner where it is a delimiter character (`owners`). A line ending with the next line's
 *  containers and blanks is one space, as micromark's previous code there is the line ending; an
 *  escape keeps its backslash and character; a code span, an HTML tag, a picture, an autolink, a
 *  footnote call, a collapsed or shortcut reference, and a link, whose words are a scope of their
 *  own, is its first character, a word character and its last character. */
export interface ScopeCells {
  readonly chars: readonly string[];
  readonly offsets: readonly number[];
  readonly owners: readonly (Owner | undefined)[];
}

/** A paragraph's run table (`paragraphRuns`): its scopes, the first the paragraph's own words, a
 *  link's scope by the link's start (`linkScopes`), and its marks by their start. */
export interface ParagraphRuns {
  readonly scopes: readonly ScopeCells[];
  readonly linkScopes: ReadonlyMap<number, number>;
  readonly marks: ReadonlyMap<number, RunMark>;
}

/** The placeholder of a character inside a construct the split keeps whole: a delimiter character
 *  pairs with nothing there, and a backslash, which keeps its class, escapes nothing past it. */
function inert(char: string): string {
  return char === "*" || char === "_" || char === "~" || char === "\\" ? "." : char;
}

/** The run table of the words `nodes` of `text` (`ParagraphRuns`), in one walk. */
export function paragraphRuns(text: string, nodes: readonly Inline[]): ParagraphRuns {
  const scopes: { chars: string[]; offsets: number[]; owners: (Owner | undefined)[] }[] = [];
  const linkScopes = new Map<number, number>();
  const marks = new Map<number, RunMark>();
  const scopeOf = () => {
    scopes.push({ chars: [], offsets: [], owners: [] });
    return scopes.length - 1;
  };
  const visit = (
    level: readonly Inline[],
    scope: number,
    parent: { readonly type: string; readonly start: number } | undefined
  ) => {
    const cells = scopes[scope];
    const push = (char: string, offset: number, owner?: Owner) => {
      cells.chars.push(char);
      cells.offsets.push(offset);
      cells.owners.push(owner);
    };
    const atom = (start: number, end: number) => {
      push(inert(text[start] ?? "a"), start);
      push("a", start + 1);
      push(inert(text[end - 1] ?? "a"), end - 1);
    };
    for (const node of level) {
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (start === undefined || end === undefined) continue;
      if (node.type === "text") {
        let at = start;
        while (at < end) {
          const char = text[at];
          if (char === "\\" && ASCII_PUNCTUATION.test(text[at + 1] ?? "") && at + 1 < end) {
            push("\\", at);
            push(text[at + 1], at + 1);
            at += 2;
          } else if (char === "\r" || char === "\n") {
            push(" ", at);
            const next = text.indexOf("\n", at) + 1;
            at = next === 0 ? end : sourceLine(text, next).contentStart;
            while (text[at] === " " || text[at] === "\t") at++;
          } else if (char === "*" || char === "_" || char === "~" || char === "`") {
            push(char, at, "literal");
            at++;
          } else {
            const code = text.codePointAt(at) ?? 0;
            const width = code > 0xffff ? 2 : 1;
            push(text.slice(at, at + width), at);
            at += width;
          }
        }
      } else if (node.type === "emphasis" || node.type === "strong" || node.type === "delete") {
        const char = text[start] as Delimiter;
        const width =
          node.type === "emphasis"
            ? 1
            : node.type === "strong"
              ? 2
              : (/^~*/.exec(text.slice(start))?.[0].length ?? 1);
        marks.set(start, {
          char,
          end,
          sameKindParent: parent?.type === node.type ? parent.start : undefined,
          scope,
          start,
          width,
        });
        for (let at = start; at < start + width; at++)
          push(text[at], at, { mark: start, open: true });
        visit(node.children, scope, { start, type: node.type });
        for (let at = end - width; at < end; at++) push(text[at], at, { mark: start, open: false });
      } else if (
        (node.type === "link" && text[start] === "[") ||
        (node.type === "linkReference" && node.referenceType === "full")
      ) {
        atom(start, end);
        const inner = scopeOf();
        linkScopes.set(start, inner);
        visit(node.children, inner, undefined);
      } else if (node.type === "break") {
        if (text[start] === "\\") push("\\", start);
        push(" ", text[start] === "\\" ? start + 1 : start);
      } else {
        atom(start, end);
      }
    }
  };
  visit(nodes, scopeOf(), undefined);
  return { linkScopes, marks, scopes };
}

/** Lengths beyond four in the classes micromark's pairing tells apart: 4, 5 and 6 by their rest
 *  modulo 3. A run that long walks through every rest a pairing can block at, and a remainder of
 *  1 or 2 is all that tells a strong's step from an emphasis' (`attention.js:69`, `:74`). */
export function lengthClass(length: number): number {
  return length <= 4 ? length : 4 + ((length - 4) % 3);
}
