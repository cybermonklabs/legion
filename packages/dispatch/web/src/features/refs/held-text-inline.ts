import { parseDispatchSpanToken } from "@legion/proof-editor/dispatch-spans";

import { autolinkEnd, constructEnd, type HTMLReader, paragraphHTMLReader } from "./code-ranges";
import {
  bareAddressEnd,
  characterReference,
  isAsciiPunctuation,
  isPunctuation,
  isWhiteSpace,
  labelKey,
} from "./held-text-characters";
import { linkDrawn, nameReferences, type ReferenceNaming } from "./markdown-engine";

export function inlineWords(
  text: string,
  links: ReadonlySet<string>,
  notes: ReadonlySet<string>,
  naming: ReferenceNaming | undefined
): string {
  const addresses = ADDRESS.test(text);
  let start = 0;
  while (start < text.length && !isStop(text.charCodeAt(start), addresses)) start += 1;
  if (start === text.length) return naming === undefined ? text : namedText(text, naming);
  return new InlineScan(text, links, notes, addresses, naming).words(start);
}

// Only an address (`://`) draws as words other than its own, so a run with none skips the read
// a page of runs would pay for each.
function namedText(text: string, naming: ReferenceNaming): string {
  if (!text.includes("://")) return text;
  return nameReferences(text, naming, { addresses: [], named: [] }).words;
}

interface Delimiter {
  piece: number;
  character: string;
  count: number;
  open: boolean;
  close: boolean;
  previous: Delimiter | undefined;
  next: Delimiter | undefined;
}

interface Bracket {
  piece: number;
  picture: boolean;
  active: boolean;
  bottom: Delimiter | undefined;
  start: number;
}

const STOPS = new Uint8Array(128);
const MARK = 1;
const ADDRESS_START = 2;
for (const mark of "\\`<&*_~![]") STOPS[mark.charCodeAt(0)] = MARK;
for (const start of "hHwW") STOPS[start.charCodeAt(0)] = ADDRESS_START;
const ADDRESS = /:\/\/|www\./i;

function isStop(code: number, addresses: boolean): boolean {
  const stop = STOPS[code];
  return stop === MARK || (addresses && stop === ADDRESS_START);
}

const RUN_MARKS = "*_~";
const NOTE_CALL = /\[\^((?:[^\][\\\s]|\\.)+)\]/y;
const LABEL = /\[((?:[^\\[\]]|\\.){0,999})\]/y;
// The renderer reads link words with markup of their own as the author's words, not as the
// address or the mention they spell.
const FORMATTED = /[\\`*~&<[\]\n]|(?:^|[^\p{L}\p{N}])_|_(?:[^\p{L}\p{N}]|$)/u;

// CommonMark binds code spans, autolinks and raw HTML tightest, then links, then emphasis.
class InlineScan {
  private readonly pieces: string[] = [];
  private readonly delimiters: Delimiter[] = [];
  private readonly brackets: Bracket[] = [];
  private top: Delimiter | undefined;
  private from = 0;
  private unclosedTicks: Set<number> | undefined;
  private html: HTMLReader | undefined;
  private marks = 0;
  private readonly fixed = new Set<number>();

  constructor(
    private readonly text: string,
    private readonly links: ReadonlySet<string>,
    private readonly notes: ReadonlySet<string>,
    private readonly addresses: boolean,
    private readonly naming: ReferenceNaming | undefined
  ) {}

  words(start: number): string {
    const { naming, pieces, text } = this;
    let at = start;
    while (at < text.length) {
      at = isStop(text.charCodeAt(at), this.addresses) ? this.at(at) : at + 1;
    }
    this.keepTo(text.length);
    this.emphasis(undefined);
    for (const delimiter of this.delimiters) {
      if (delimiter.piece >= 0) {
        pieces[delimiter.piece] = delimiter.character.repeat(delimiter.count);
      }
    }
    if (naming === undefined) return pieces.join("");
    let words = "";
    let run = "";
    for (let piece = 0; piece < pieces.length; piece += 1) {
      if (this.fixed.has(piece)) {
        words += namedText(run, naming) + pieces[piece];
        run = "";
      } else {
        run += pieces[piece];
      }
    }
    return words + namedText(run, naming);
  }

  private keepTo(to: number): void {
    if (to > this.from) this.pieces.push(this.text.slice(this.from, to));
    this.from = to;
  }

  private replace(at: number, end: number, words: string, fixed = false): number {
    this.keepTo(at);
    if (words !== "") {
      if (fixed) this.fixed.add(this.pieces.length);
      this.pieces.push(words);
    }
    this.from = end;
    return end;
  }

  private at(at: number): number {
    const { text } = this;
    switch (text[at]) {
      case "\\": {
        const next = text[at + 1];
        if (next === "\n") return this.replace(at, at + 1, "");
        if (next !== undefined && isAsciiPunctuation(next.charCodeAt(0))) {
          return this.replace(at, at + 2, next);
        }
        return at + 1;
      }
      case "`":
        return this.codeSpan(at);
      case "<":
        return this.angle(at);
      case "&": {
        const reference = characterReference(text, at);
        return reference === undefined ? at + 1 : this.replace(at, reference[1], reference[0]);
      }
      case "*":
      case "_":
      case "~":
        return this.delimiterRun(at);
      case "!":
        if (text[at + 1] !== "[") return at + 1;
        return this.openBracket(at, true);
      case "[":
        return this.noteCall(at) ?? this.openBracket(at, false);
      case "]":
        return this.closeBracket(at);
      case "h":
      case "H":
      case "w":
      case "W":
        return this.bareAddress(at);
      default:
        return at + 1;
    }
  }

  // No bare address after a bracket still open, whose link words it may stand in.
  private bareAddress(at: number): number {
    if (this.brackets.length > 0) return at + 1;
    const end = bareAddressEnd(this.text, at);
    return end < 0 ? at + 1 : end;
  }

  private codeSpan(at: number): number {
    const { text } = this;
    let end = at;
    while (text[end] === "`") end += 1;
    const length = end - at;
    if (this.unclosedTicks?.has(length)) return end;
    for (let tick = text.indexOf("`", end); tick >= 0; tick = text.indexOf("`", tick)) {
      let close = tick;
      while (text[close] === "`") close += 1;
      if (close - tick === length) {
        let code = text.slice(end, tick).replaceAll("\n", " ");
        if (code.length > 1 && code.startsWith(" ") && code.endsWith(" ") && code.trim() !== "") {
          code = code.slice(1, -1);
        }
        return this.replace(at, close, code, true);
      }
      tick = close;
    }
    this.unclosedTicks ??= new Set();
    this.unclosedTicks.add(length);
    return end;
  }

  private angle(at: number): number {
    const { text } = this;
    const autolink = autolinkEnd(text, at, text.length);
    if (autolink >= 0) {
      const address = text.slice(at + 1, autolink - 1);
      return this.replace(at, autolink, this.linkName(address, address) ?? address, true);
    }
    this.html ??= paragraphHTMLReader(text);
    const end = constructEnd(this.html, at, text.length);
    if (end < 0) return at + 1;
    if (text.startsWith("<!--", at)) return this.replace(at, end, "");
    const token = parseDispatchSpanToken(text.slice(at, end));
    if (token?.type === "open" || (token?.type === "close" && this.marks > 0)) {
      this.marks += token.type === "open" ? 1 : -1;
      return this.replace(at, end, "");
    }
    return this.replace(at, end, text.slice(at, end), true);
  }

  private delimiterRun(at: number): number {
    const { text } = this;
    const character = text[at];
    let end = at;
    while (text[end] === character) end += 1;
    const length = end - at;
    if (character === "~" && length > 2) return end;
    const before = text[at - 1] ?? "\n";
    const after = text[end] ?? "\n";
    const beforeSpace = isWhiteSpace(before);
    const afterSpace = isWhiteSpace(after);
    const beforePunctuation = isPunctuation(before);
    const afterPunctuation = isPunctuation(after);
    const left = !afterSpace && (!afterPunctuation || beforeSpace || beforePunctuation);
    const right = !beforeSpace && (!beforePunctuation || afterSpace || afterPunctuation);
    // The renderer's parser also lets an emphasis run open before another run's mark and close
    // after one, which CommonMark does not: `\**b**` stays as written there.
    const tilde = character === "~";
    const opens = left || (!tilde && RUN_MARKS.includes(after));
    const closes = right || (!tilde && RUN_MARKS.includes(before));
    const open = character === "_" ? opens && (beforeSpace || beforePunctuation || !closes) : opens;
    const close = character === "_" ? closes && (afterSpace || afterPunctuation || !opens) : closes;
    if (!open && !close) return end;
    this.keepTo(at);
    const delimiter: Delimiter = {
      piece: this.pieces.length,
      character,
      count: length,
      open,
      close,
      previous: this.top,
      next: undefined,
    };
    this.pieces.push(text.slice(at, end));
    if (this.top !== undefined) this.top.next = delimiter;
    this.top = delimiter;
    this.delimiters.push(delimiter);
    this.from = end;
    return end;
  }

  private openBracket(at: number, picture: boolean): number {
    const width = picture ? 2 : 1;
    this.keepTo(at);
    this.brackets.push({
      piece: this.pieces.length,
      picture,
      active: true,
      bottom: this.top,
      start: at + width,
    });
    this.pieces.push(this.text.slice(at, at + width));
    this.from = at + width;
    return this.from;
  }

  private noteCall(at: number): number | undefined {
    if (this.text[at + 1] !== "^") return undefined;
    NOTE_CALL.lastIndex = at;
    const call = NOTE_CALL.exec(this.text);
    if (call === null || !this.notes.has(labelKey(call[1]))) return undefined;
    return this.replace(at, NOTE_CALL.lastIndex, call[1], true);
  }

  private closeBracket(at: number): number {
    const { text } = this;
    const opener = this.brackets.at(-1);
    if (opener === undefined) return at + 1;
    if (!opener.active) {
      this.brackets.pop();
      return at + 1;
    }
    const defined = this.links.size > 0 && this.links.has(labelKey(text.slice(opener.start, at)));
    let end = -1;
    let address: string | undefined;
    if (text[at + 1] === "(") {
      const inline = inlineLink(text, at + 2);
      if (inline !== undefined) [end, address] = inline;
      else if (defined) end = at + 1;
    } else if (text[at + 1] === "[") {
      LABEL.lastIndex = at + 1;
      const label = LABEL.exec(text);
      if (label !== null && (label[1] === "" ? defined : this.links.has(labelKey(label[1])))) {
        end = LABEL.lastIndex;
      }
    } else if (defined) {
      end = at + 1;
    }
    this.brackets.pop();
    if (end < 0) return at + 1;
    this.keepTo(at);
    if (opener.picture) {
      for (let inside = this.delimiters.length - 1; inside >= 0; inside -= 1) {
        const delimiter = this.delimiters[inside];
        if (delimiter.piece >= 0 && delimiter.piece <= opener.piece) break;
        delimiter.piece = -1;
      }
      this.top = opener.bottom;
      if (this.top !== undefined) this.top.next = undefined;
      this.pieces.length = opener.piece;
    } else {
      this.emphasis(opener.bottom);
      this.pieces[opener.piece] = "";
      for (const outer of this.brackets) {
        if (!outer.picture) outer.active = false;
      }
      const words = text.slice(opener.start, at);
      const drawn =
        address === undefined || this.naming === undefined || FORMATTED.test(words)
          ? undefined
          : this.linkName(address, words);
      if (drawn !== undefined) {
        this.pieces.length = opener.piece + 1;
        this.pieces[opener.piece] = drawn;
      }
      for (let piece = opener.piece; piece < this.pieces.length; piece += 1) {
        this.fixed.add(piece);
      }
    }
    this.from = end;
    return end;
  }

  private linkName(address: string, words: string): string | undefined {
    if (this.naming === undefined) return undefined;
    return linkDrawn(address, words, "plain", this.naming, { addresses: [], named: [] });
  }

  private remove(delimiter: Delimiter): void {
    if (delimiter.previous !== undefined) delimiter.previous.next = delimiter.next;
    if (delimiter.next !== undefined) delimiter.next.previous = delimiter.previous;
    if (delimiter === this.top) this.top = delimiter.previous;
  }

  // The renderer's parser weighs the rule of three on what is left of each run, not on the run as
  // written as CommonMark's reference does.
  private emphasis(bottom: Delimiter | undefined): void {
    if (this.top === bottom) return;
    let closer = this.top;
    while (closer !== undefined && closer.previous !== bottom) closer = closer.previous;
    while (closer !== undefined) {
      if (!closer.close) {
        closer = closer.next;
        continue;
      }
      const tilde = closer.character === "~";
      let opener = closer.previous;
      while (opener !== undefined && opener !== bottom) {
        const odd =
          (closer.open || opener.close) &&
          closer.count % 3 !== 0 &&
          (opener.count + closer.count) % 3 === 0;
        if (
          opener.character === closer.character &&
          opener.open &&
          (tilde ? opener.count === closer.count : !odd)
        ) {
          break;
        }
        opener = opener.previous;
      }
      if (opener === undefined || opener === bottom) {
        const unmatched = closer;
        closer = closer.next;
        if (!unmatched.open) this.remove(unmatched);
        continue;
      }
      const used = tilde ? closer.count : closer.count >= 2 && opener.count >= 2 ? 2 : 1;
      opener.count -= used;
      closer.count -= used;
      opener.next = closer;
      closer.previous = opener;
      if (opener.count === 0) this.remove(opener);
      if (closer.count === 0) {
        const next = closer.next;
        this.remove(closer);
        closer = next;
      }
    }
    while (this.top !== undefined && this.top !== bottom) this.remove(this.top);
  }
}

function inlineLink(
  text: string,
  from: number
): readonly [end: number, address: string] | undefined {
  let at = skipSpace(text, from);
  let address: string;
  if (text[at] === "<") {
    const start = at + 1;
    at = start;
    while (at < text.length && text[at] !== ">") {
      if (text[at] === "\n" || text[at] === "<") return undefined;
      at += text[at] === "\\" ? 2 : 1;
    }
    if (at >= text.length) return undefined;
    address = text.slice(start, at);
    at += 1;
  } else {
    const start = at;
    let depth = 0;
    while (at < text.length && !isWhiteSpace(text[at])) {
      const character = text[at];
      if (character === "(") depth += 1;
      else if (character === ")") {
        if (depth === 0) break;
        depth -= 1;
      }
      at += character === "\\" ? 2 : 1;
    }
    if (depth !== 0) return undefined;
    address = text.slice(start, at);
  }
  const beforeTitle = at;
  at = skipSpace(text, at);
  const quote = text[at];
  if (at > beforeTitle && (quote === '"' || quote === "'" || quote === "(")) {
    const close = quote === "(" ? ")" : quote;
    at += 1;
    while (at < text.length && text[at] !== close) {
      if (quote === "(" && text[at] === "(") return undefined;
      at += text[at] === "\\" ? 2 : 1;
    }
    if (at >= text.length) return undefined;
    at = skipSpace(text, at + 1);
  }
  return text[at] === ")" ? [at + 1, address] : undefined;
}

function skipSpace(text: string, from: number): number {
  let at = from;
  while (at < text.length && isWhiteSpace(text[at])) at += 1;
  return at;
}
