import { directiveNameChar, runOf, TYPED_BLOCK_ID_SHORTCUT_EXCLUDED } from "@legion/contracts";
import { decodeHTML, replaceCodePoint } from "entities/decode";

export interface DirectiveAttribute {
  readonly name: string;
  readonly text: string;
  readonly quoted?: string;
}

export function sameAttributeValue(given: DirectiveAttribute, stored: DirectiveAttribute): boolean {
  return (
    given.text === stored.text ||
    (given.quoted !== undefined &&
      stored.quoted !== undefined &&
      decodeDirectiveAttribute(given.quoted) === decodeDirectiveAttribute(stored.quoted))
  );
}

interface DirectiveAttributes {
  readonly attributes: readonly DirectiveAttribute[];
  readonly gaps: readonly string[];
  readonly id: string | undefined;
}

export interface TypedOpener extends DirectiveAttributes {
  readonly name: string;
  readonly colons: number;
}

export function typedFenceBrace(text: string, at: number): number {
  const nameStart = at + runOf(text, at, ":");
  if (nameStart - at < 3) return -1;
  let brace = nameStart;
  while (directiveNameChar(text.charAt(brace))) brace++;
  return brace > nameStart && text.charAt(brace) === "{" ? brace : -1;
}

export function typedOpenerAt(text: string, at: number): TypedOpener | undefined {
  const brace = typedFenceBrace(text, at);
  if (brace === -1) return undefined;
  let end = text.length;
  while (end > brace + 1 && (text.charAt(end - 1) === " " || text.charAt(end - 1) === "\t")) end--;
  if (text.charAt(end - 1) !== "}") return undefined;
  const attributes = directiveAttributes(text.slice(brace + 1, end - 1));
  if (attributes === undefined) return undefined;
  const colons = runOf(text, at, ":");
  return { ...attributes, name: text.slice(at + colons, brace), colons };
}

function attributeSpace(char: string): boolean {
  return char === " " || (char >= "\t" && char <= "\r");
}

const BLOCK_ID_ATTRIBUTE = "blockId";

function directiveAttributes(value: string): DirectiveAttributes | undefined {
  const attributes: DirectiveAttribute[] = [];
  const gaps: string[] = [];
  const named = new Set<string>();
  let hasId = false;
  let id: string | undefined;
  let offset = 0;
  for (;;) {
    const gap = offset;
    while (offset < value.length && attributeSpace(value.charAt(offset))) offset++;
    gaps.push(value.slice(gap, offset));
    if (offset === value.length) break;
    const start = offset;
    const sigil = value.charAt(start);
    let name: string;
    let quoted: string | undefined;
    if (sigil === "#") {
      offset = start + 1;
      while (
        offset < value.length &&
        !TYPED_BLOCK_ID_SHORTCUT_EXCLUDED.includes(value.charAt(offset))
      )
        offset++;
      if (offset === start + 1 || hasId) return undefined;
      hasId = true;
      id = value.slice(start + 1, offset);
      name = "id";
    } else if (sigil === ".") {
      offset = start + 1;
      while (offset < value.length && directiveNameChar(value.charAt(offset))) offset++;
      if (offset === start + 1) return undefined;
      named.add("class");
      name = "class";
    } else {
      while (offset < value.length && directiveNameChar(value.charAt(offset))) offset++;
      name = value.slice(start, offset);
      if (name === "") return undefined;
      if (name === "id") {
        const close = value.startsWith('="', offset) ? value.indexOf('"', offset + 2) : -1;
        if (close === -1 || close === offset + 2 || hasId) return undefined;
        hasId = true;
        quoted = value.slice(offset + 2, close);
        id = decodeDirectiveAttribute(quoted);
        offset = close + 1;
      } else {
        if (name === BLOCK_ID_ATTRIBUTE || named.has(name)) return undefined;
        named.add(name);
        if (offset < value.length && value.charAt(offset) !== " ") {
          const close = value.startsWith('="', offset) ? value.indexOf('"', offset + 2) : -1;
          if (close === -1) return undefined;
          quoted = value.slice(offset + 2, close);
          offset = close + 1;
        }
      }
    }
    if (offset < value.length && !attributeSpace(value.charAt(offset))) return undefined;
    const text = value.slice(start, offset);
    attributes.push(quoted === undefined ? { name, text } : { name, text, quoted });
  }
  return { attributes, gaps, id };
}

function decodeDirectiveAttribute(raw: string): string {
  let amp = raw.indexOf("&");
  if (amp === -1) return raw;
  let decoded = "";
  let at = 0;
  for (; amp !== -1; amp = raw.indexOf("&", at)) {
    decoded += raw.slice(at, amp);
    let i = 1;
    if (raw.charAt(amp + 1) === "#") {
      // Go wraps the accumulator at 32 bits and leaves one-digit decimal references without a
      // semicolon as text. The library follows the HTML standard instead.
      const hex = raw.charAt(amp + 2) === "x" || raw.charAt(amp + 2) === "X";
      let x = 0;
      i = hex ? 3 : 2;
      while (raw.length - amp > 3 && amp + i < raw.length) {
        const c = raw.charAt(amp + i++);
        const digit = (hex ? /^[0-9A-Fa-f]$/ : /^[0-9]$/).test(c) ? Number.parseInt(c, 16) : -1;
        if (digit >= 0) {
          x = (Math.imul(x, hex ? 16 : 10) + digit) | 0;
          continue;
        }
        if (c !== ";") i--;
        break;
      }
      if (raw.length - amp <= 3 || i <= 3) {
        decoded += "&";
        i = 1;
      } else {
        decoded += String.fromCodePoint(x < 0 ? 0xfffd : replaceCodePoint(x));
      }
    } else {
      while (/^[A-Za-z0-9]$/.test(raw.charAt(amp + i))) i++;
      if (raw.charAt(amp + i) === ";") i++;
      const reference = raw.slice(amp, amp + i);
      // Go leaves nLt and nGt as text:
      // https://github.com/golang/go/blob/go1.27.3/src/html/entity.go
      decoded += reference === "&nLt;" || reference === "&nGt;" ? reference : decodeHTML(reference);
    }
    at = amp + i;
  }
  return decoded + raw.slice(at);
}
