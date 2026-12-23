import {
  bareAddressEnd,
  CLOSE_TAG,
  characterReference,
  isAsciiPunctuation,
  isPunctuation,
  isWhiteSpace,
  labelKey,
  OPEN_TAG,
} from "./held-text-characters";

/** The words `text` shows once its inline marks are read as the renderer reads them: the text of
 *  one paragraph, heading or table cell of a held turn (`heldWords`), `links` and `notes` the keys
 *  of the link definitions and footnote notes its whole body holds. */
export function inlineWords(
  text: string,
  links: ReadonlySet<string>,
  notes: ReadonlySet<string>
): string {
  const addresses = ADDRESS.test(text);
  let start = 0;
  while (start < text.length && !isStop(text.charCodeAt(start), addresses)) start += 1;
  if (start === text.length) return text;
  return new InlineScan(text, links, notes, addresses).words(start);
}

/** A run of `*`, `_` or `~` that may open or close emphasis or a strikethrough. */
interface Delimiter {
  piece: number;
  character: string;
  /** Its marks not yet matched. */
  count: number;
  open: boolean;
  close: boolean;
  previous: Delimiter | undefined;
  next: Delimiter | undefined;
}

/** A `[` or `![` that may open a link or a picture. */
interface Bracket {
  piece: number;
  picture: boolean;
  active: boolean;
  /** The delimiter last before it. */
  bottom: Delimiter | undefined;
  /** Where its words start. */
  start: number;
}

/** The characters the inline scan stops at, by code: a mark, or where a bare address may start. */
const STOPS = new Uint8Array(128);
const MARK = 1;
const ADDRESS_START = 2;
for (const mark of "\\`<&*_~![]") STOPS[mark.charCodeAt(0)] = MARK;
for (const start of "hHwW") STOPS[start.charCodeAt(0)] = ADDRESS_START;
const ADDRESS = /:\/\/|www\./i;

/** Whether the scan stops at the character `code`: an address may start only in a text that
 *  holds one. */
function isStop(code: number, addresses: boolean): boolean {
  const stop = STOPS[code];
  return stop === MARK || (addresses && stop === ADDRESS_START);
}

/** The marks of emphasis and strikethrough runs. */
const RUN_MARKS = "*_~";
const AUTOLINK = /<([A-Za-z][A-Za-z0-9+.-]{1,31}:[^\s<>]*)>/y;
const EMAIL =
  /<([A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*)>/y;
const TAG = new RegExp(`${OPEN_TAG}|${CLOSE_TAG}`, "y");
const NOTE_CALL = /\[\^((?:[^\][\\\s]|\\.)+)\]/y;
const LABEL = /\[((?:[^\\[\]]|\\.){0,999})\]/y;

/** One paragraph's, heading's or cell's text read for the words its inline marks leave: code
 *  spans, autolinks and raw HTML first, as they bind tightest; then links, pictures and footnote
 *  calls by their brackets; then emphasis and strikethrough by CommonMark's delimiter runs. */
class InlineScan {
  private readonly pieces: string[] = [];
  private readonly delimiters: Delimiter[] = [];
  private readonly brackets: Bracket[] = [];
  private top: Delimiter | undefined;
  /** The start of the text not yet kept as a piece. */
  private from = 0;
  /** The backtick runs with no closer of their length past where they were looked for. */
  private unclosedTicks: Set<number> | undefined;
  private commentsClosed = true;

  constructor(
    private readonly text: string,
    private readonly links: ReadonlySet<string>,
    private readonly notes: ReadonlySet<string>,
    private readonly addresses: boolean
  ) {}

  /** The text's words, read from `start`, its first stop. */
  words(start: number): string {
    const { text } = this;
    let at = start;
    while (at < text.length) {
      at = isStop(text.charCodeAt(at), this.addresses) ? this.at(at) : at + 1;
    }
    this.keepTo(text.length);
    this.emphasis(undefined);
    for (const delimiter of this.delimiters) {
      if (delimiter.piece >= 0) {
        this.pieces[delimiter.piece] = delimiter.character.repeat(delimiter.count);
      }
    }
    return this.pieces.join("");
  }

  private keepTo(to: number): void {
    if (to > this.from) this.pieces.push(this.text.slice(this.from, to));
    this.from = to;
  }

  /** Keeps `words` as a piece of its own in place of the text from `at` to `end`. */
  private replace(at: number, end: number, words: string): number {
    this.keepTo(at);
    if (words !== "") this.pieces.push(words);
    this.from = end;
    return end;
  }

  /** Reads the mark at `at`, and answers where the scan goes on. */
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

  /** Past the bare address that starts at `at`, whose characters are all its own, or past `at`
   *  where none starts there: none after a bracket still open, whose words it may stand in. */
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
        return this.replace(at, close, code);
      }
      tick = close;
    }
    this.unclosedTicks ??= new Set();
    this.unclosedTicks.add(length);
    return end;
  }

  /** A `<`: an autolink, a comment, or a tag, each drawn as its characters but the comment. */
  private angle(at: number): number {
    const { text } = this;
    if (text.startsWith("<!--", at)) {
      const open = at + 4;
      let close = -1;
      if (text[open] === ">") close = open + 1;
      else if (text.startsWith("->", open)) close = open + 2;
      else if (this.commentsClosed) {
        const end = text.indexOf("-->", open);
        if (end < 0) this.commentsClosed = false;
        else close = end + 3;
      }
      return close < 0 ? at + 1 : this.replace(at, close, "");
    }
    for (const link of [AUTOLINK, EMAIL]) {
      link.lastIndex = at;
      const address = link.exec(text);
      if (address !== null) return this.replace(at, link.lastIndex, address[1]);
    }
    TAG.lastIndex = at;
    if (TAG.test(text)) return this.replace(at, TAG.lastIndex, text.slice(at, TAG.lastIndex));
    return at + 1;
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

  /** A footnote's call at `at`, drawn as its label, where the text holds its note. */
  private noteCall(at: number): number | undefined {
    if (this.text[at + 1] !== "^") return undefined;
    NOTE_CALL.lastIndex = at;
    const call = NOTE_CALL.exec(this.text);
    if (call === null || !this.notes.has(labelKey(call[1]))) return undefined;
    return this.replace(at, NOTE_CALL.lastIndex, call[1]);
  }

  /** A `]`: the end of the link or picture its bracket opens, or the character itself. */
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
    if (text[at + 1] === "(") {
      end = inlineLinkEnd(text, at + 2);
      if (end < 0 && defined) end = at + 1;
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
    }
    this.from = end;
    return end;
  }

  private remove(delimiter: Delimiter): void {
    if (delimiter.previous !== undefined) delimiter.previous.next = delimiter.next;
    if (delimiter.next !== undefined) delimiter.next.previous = delimiter.previous;
    if (delimiter === this.top) this.top = delimiter.previous;
  }

  /** Matches the delimiter runs above `bottom` as the renderer's parser does, GFM's
   *  strikethrough among them, and leaves the rest as the characters they are. Its rule of three
   *  weighs what is left of each run, not the run as written as CommonMark's reference does. */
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

/** Past the `)` of the address and title of an inline link whose `(` ends before `from`, or -1
 *  where none is written there. */
function inlineLinkEnd(text: string, from: number): number {
  let at = skipSpace(text, from);
  if (text[at] === "<") {
    at += 1;
    while (at < text.length && text[at] !== ">") {
      if (text[at] === "\n" || text[at] === "<") return -1;
      at += text[at] === "\\" ? 2 : 1;
    }
    if (at >= text.length) return -1;
    at += 1;
  } else {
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
    if (depth !== 0) return -1;
  }
  const beforeTitle = at;
  at = skipSpace(text, at);
  const quote = text[at];
  if (at > beforeTitle && (quote === '"' || quote === "'" || quote === "(")) {
    const close = quote === "(" ? ")" : quote;
    at += 1;
    while (at < text.length && text[at] !== close) {
      if (quote === "(" && text[at] === "(") return -1;
      at += text[at] === "\\" ? 2 : 1;
    }
    if (at >= text.length) return -1;
    at = skipSpace(text, at + 1);
  }
  return text[at] === ")" ? at + 1 : -1;
}

function skipSpace(text: string, from: number): number {
  let at = from;
  while (at < text.length && isWhiteSpace(text[at])) at += 1;
  return at;
}
