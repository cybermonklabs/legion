import { directiveNameChar, runOf, TYPED_BLOCK_ID_SHORTCUT_EXCLUDED } from "@legion/contracts";

export interface DirectiveAttribute {
  readonly name: string;
  readonly text: string;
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
        id = decodedId(value.slice(offset + 2, close));
        offset = close + 1;
      } else {
        if (name === BLOCK_ID_ATTRIBUTE || named.has(name)) return undefined;
        named.add(name);
        if (offset < value.length && value.charAt(offset) !== " ") {
          const close = value.startsWith('="', offset) ? value.indexOf('"', offset + 2) : -1;
          if (close === -1) return undefined;
          offset = close + 1;
        }
      }
    }
    if (offset < value.length && !attributeSpace(value.charAt(offset))) return undefined;
    attributes.push({ name, text: value.slice(start, offset) });
  }
  return { attributes, gaps, id };
}

const NAMED_REFERENCES: ReadonlyMap<string, string> = new Map([
  ["amp;", "&"],
  ["amp", "&"],
  ["lt;", "<"],
  ["lt", "<"],
  ["gt;", ">"],
  ["gt", ">"],
  ["quot;", '"'],
  ["quot", '"'],
  ["apos;", "'"],
  ["nbsp;", "\u00a0"],
  ["nbsp", "\u00a0"],
]);

const WINDOWS_1252 =
  "\u20ac\u0081\u201a\u0192\u201e\u2026\u2020\u2021\u02c6\u2030\u0160\u2039\u0152\u008d\u017d\u008f" +
  "\u0090\u2018\u2019\u201c\u201d\u2022\u2013\u2014\u02dc\u2122\u0161\u203a\u0153\u009d\u017e\u0178";

function decodedId(raw: string): string | undefined {
  let id = "";
  let at = 0;
  for (let amp = raw.indexOf("&"); amp !== -1; amp = raw.indexOf("&", at)) {
    id += raw.slice(at, amp);
    const s = raw.slice(amp);
    let i = 1;
    if (s.charAt(1) === "#") {
      const hex = s.charAt(2) === "x" || s.charAt(2) === "X";
      let x = 0;
      i = hex ? 3 : 2;
      while (s.length > 3 && i < s.length) {
        const c = s.charAt(i++);
        const digit = (hex ? /^[0-9A-Fa-f]$/ : /^[0-9]$/).test(c) ? Number.parseInt(c, 16) : -1;
        if (digit >= 0) {
          x = (Math.imul(x, hex ? 16 : 10) + digit) | 0;
          continue;
        }
        if (c !== ";") i--;
        break;
      }
      if (s.length <= 3 || i <= 3) {
        id += "&";
        i = 1;
      } else if (x >= 0x80 && x <= 0x9f) {
        id += WINDOWS_1252.charAt(x - 0x80);
      } else if (x <= 0 || (x >= 0xd800 && x <= 0xdfff) || x > 0x10ffff) {
        id += "\ufffd";
      } else {
        id += String.fromCodePoint(x);
      }
    } else {
      while (i < s.length && /^[A-Za-z0-9]$/.test(s.charAt(i))) i++;
      if (s.charAt(i) === ";") i++;
      const name = s.slice(1, i);
      const decoded = NAMED_REFERENCES.get(name);
      if (decoded !== undefined) id += decoded;
      else if (name.replace(/;$/, "").length > 1 && /^[A-Za-z]/.test(name)) return undefined;
      else id += s.slice(0, i);
    }
    at = amp + i;
  }
  return id + raw.slice(at);
}
