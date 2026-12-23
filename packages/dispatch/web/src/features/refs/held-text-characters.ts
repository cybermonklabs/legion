import { parseAttributes } from "@legion/proof-editor/dispatch-spans";
import { decodeNamedCharacterReference } from "decode-named-character-reference";
import { classifyCharacter } from "micromark-util-classify-character";

const WHITE_SPACE = 1;
const PUNCTUATION = 2;

export function isAsciiPunctuation(code: number): boolean {
  return code < 128 && classifyCharacter(code) === PUNCTUATION;
}

export function isPunctuation(character: string): boolean {
  return classifyCharacter(character.codePointAt(0) ?? null) === PUNCTUATION;
}

export function isWhiteSpace(character: string): boolean {
  return classifyCharacter(character.codePointAt(0) ?? null) === WHITE_SPACE;
}

const ENTITY = /&(?:#[xX]([0-9a-fA-F]{1,6})|#([0-9]{1,7})|([A-Za-z][A-Za-z0-9]{1,31}));/y;

export function characterReference(
  text: string,
  at: number
): readonly [character: string, end: number] | undefined {
  ENTITY.lastIndex = at;
  const entity = ENTITY.exec(text);
  const character = entity === null ? undefined : referenced(entity);
  return character === undefined ? undefined : [character, ENTITY.lastIndex];
}

const WWW = /www\./iy;
const SCHEME = /https?:\/\//iy;
const BEFORE_WWW = /[\s(*_[\]~]/;
const LETTER = /[A-Za-z]/;
const TRAILING = /[!"')*,.:;?_~]/;

function referenced(entity: RegExpExecArray): string | undefined {
  const [, hex, decimal, name] = entity;
  if (name !== undefined) return decodeNamedCharacterReference(name) || undefined;
  const point = Number.parseInt(hex ?? decimal, hex === undefined ? 10 : 16);
  const valid = point > 0 && point <= 0x10ffff && (point < 0xd800 || point > 0xdfff);
  return String.fromCodePoint(valid ? point : 0xfffd);
}

export function bareAddressEnd(text: string, at: number): number {
  const before = text[at - 1];
  let domain = at;
  if (text[at] === "w" || text[at] === "W") {
    WWW.lastIndex = at;
    if (!WWW.test(text) || at + 4 >= text.length) return -1;
    if (before !== undefined && !BEFORE_WWW.test(before)) return -1;
  } else {
    SCHEME.lastIndex = at;
    if (!SCHEME.test(text) || (before !== undefined && LETTER.test(before))) return -1;
    domain = SCHEME.lastIndex;
    const first = text[domain];
    if (first === undefined || isWhiteSpace(first) || isPunctuation(first)) return -1;
  }
  const path = domainEnd(text, domain);
  return path < 0 ? -1 : pathEnd(text, path);
}

// GFM takes no domain with an underscore in either of its last two parts.
function domainEnd(text: string, from: number): number {
  let at = from;
  let seen = false;
  let underscoreLast = false;
  let underscoreBefore = false;
  let plainUntil = 0;
  for (;;) {
    const character = text[at];
    if (character === "." || character === "_") {
      if (at >= plainUntil) {
        const stop = trailStop(text, at);
        if (stop < 0) break;
        plainUntil = stop;
      }
      if (character === "_") {
        underscoreLast = true;
      } else {
        underscoreBefore = underscoreLast;
        underscoreLast = false;
      }
    } else if (
      character === undefined ||
      isWhiteSpace(character) ||
      (character !== "-" && isPunctuation(character))
    ) {
      break;
    } else {
      seen = true;
    }
    at += 1;
  }
  return seen && !underscoreLast && !underscoreBefore ? at : -1;
}

const PATH_TRAILING = /[!"&')*,.:;<?\]_~]/;

// GFM ends a path before trailing characters, a `)` with no `(` of its own among them.
function pathEnd(text: string, from: number): number {
  let at = from;
  let opened = 0;
  let closed = 0;
  let plainUntil = 0;
  for (;;) {
    const character = text[at];
    if (character === undefined || isWhiteSpace(character)) return at;
    if (character === "(") {
      opened += 1;
    } else if (character === ")" && closed < opened) {
      closed += 1;
    } else if (PATH_TRAILING.test(character)) {
      if (at >= plainUntil) {
        const stop = trailStop(text, at);
        if (stop < 0) return at;
        plainUntil = stop;
      }
      if (character === ")") closed += 1;
    }
    at += 1;
  }
}

// The renderer also trails a character reference and a `]` with no `(`, `[` or space after it.
function trailStop(text: string, from: number): number {
  let at = from;
  for (;;) {
    const character = text[at];
    if (character === undefined || character === "<" || isWhiteSpace(character)) return -1;
    if (TRAILING.test(character)) {
      at += 1;
    } else if (character === "&") {
      let name = at + 1;
      while (LETTER.test(text[name] ?? "")) name += 1;
      if (name === at + 1 || text[name] !== ";") return at;
      at = name + 1;
    } else if (character === "]") {
      at += 1;
      const next = text[at];
      if (next === undefined || next === "(" || next === "[" || isWhiteSpace(next)) return -1;
    } else {
      return at;
    }
  }
}

// micromark's normalizeIdentifier: only ASCII white space collapses, and case folds in full.
export function labelKey(label: string): string {
  return label
    .replace(/[\t\n\r ]+/g, " ")
    .replace(/^ | $/g, "")
    .toLowerCase()
    .toUpperCase();
}

// A footnote's label as the renderer draws it: escapes and character references decoded.
export function labelText(label: string): string {
  if (!label.includes("\\") && !label.includes("&")) return label;
  let text = "";
  for (let at = 0; at < label.length; at += 1) {
    const character = label[at];
    if (character === "\\" && isAsciiPunctuation(label.charCodeAt(at + 1))) {
      text += label[at + 1];
      at += 1;
      continue;
    }
    const reference = character === "&" ? characterReference(label, at) : undefined;
    if (reference !== undefined) {
      text += reference[0];
      at = reference[1] - 1;
      continue;
    }
    text += character;
  }
  return text;
}

const SPAN_OPEN = /^<span\b([^>]*)>$/i;
const SPAN_CLOSE = /^<\/span\s*>$/i;

// The parse pairs Proof's mark spans (remarkProofMarks) and then Dispatch's, each kind apart, and
// a paired tag draws nothing.
export class MarkSpans {
  private proof = 0;
  private dispatch = 0;

  takes(html: string): boolean {
    const tag = html.trim();
    if (SPAN_CLOSE.test(tag)) {
      if (this.proof > 0) this.proof -= 1;
      else if (this.dispatch > 0) this.dispatch -= 1;
      else return false;
      return true;
    }
    const open = SPAN_OPEN.exec(tag);
    const attributes = open === null ? null : parseAttributes(open[1].trim());
    if (attributes?.["data-proof"]) this.proof += 1;
    else if (attributes?.["data-dispatch"]) this.dispatch += 1;
    else return false;
    return true;
  }
}
