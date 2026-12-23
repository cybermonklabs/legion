type Language = "css" | "ts";

type ScanEvent =
  | { readonly kind: "comment"; readonly end: number; readonly start: number }
  | { readonly kind: "expression"; readonly end: number; readonly start: number }
  | { readonly kind: "mark"; readonly char: "{" | "}" | ";"; readonly index: number };

interface Opening {
  braces: number;
  readonly start: number;
}

export function quotedEnd(source: string, start: number): number {
  const quote = source[start];
  let index = start + 1;
  while (index < source.length) {
    const char = source[index];
    if (char === "\\") {
      index += 2;
    } else if (char === quote) {
      return index + 1;
    } else if (char === "\n") {
      return index;
    } else {
      index++;
    }
  }
  return source.length;
}

const ESCAPE_AT = /\\(?:([0-9a-fA-F]{1,6})(?:\r\n|[ \t\n\r\f])?|([^\n\r\f]))/y;
const ESCAPES = new RegExp(ESCAPE_AT.source, "g");

const NAME_CHARACTER = /[\w\-\u0080-\uFFFF]/;

function escapeEnd(source: string, start: number): number {
  ESCAPE_AT.lastIndex = start;
  return ESCAPE_AT.test(source) ? ESCAPE_AT.lastIndex : -1;
}

function nameEnd(source: string, start: number): number {
  let index = start;
  while (index < source.length) {
    if (source[index] === "\\") {
      const end = escapeEnd(source, index);
      if (end === -1) {
        return index;
      }
      index = end;
    } else if (NAME_CHARACTER.test(source.charAt(index))) {
      index++;
    } else {
      return index;
    }
  }
  return index;
}

function unescaped(name: string): string {
  return name.replace(ESCAPES, (_escape: string, hex: string | undefined, character: string) => {
    if (hex === undefined) {
      return character;
    }
    const code = Number.parseInt(hex, 16);
    return code === 0 || (code >= 0xd800 && code <= 0xdfff) || code > 0x10ffff
      ? "\uFFFD"
      : String.fromCodePoint(code);
  });
}

function spaceEnd(source: string, from: number): number {
  let index = from;
  while (index < source.length && " \t\n\r\f".includes(source.charAt(index))) {
    index++;
  }
  return index;
}

const UNQUOTED_URL = /url\(\s*[^\s"']/iy;

function unquotedUrlEnd(source: string, start: number): number {
  UNQUOTED_URL.lastIndex = start;
  if (!UNQUOTED_URL.test(source)) {
    return -1;
  }
  let index = start + "url(".length;
  while (index < source.length && source[index] !== ")") {
    index += source[index] === "\\" ? 2 : 1;
  }
  return Math.min(index + 1, source.length);
}

function commentEnd(source: string, start: number): number {
  const close = source.indexOf("*/", start + 2);
  return close === -1 ? source.length : close + 2;
}

function templatePartEnd(source: string, from: number, openings: Opening[]): number {
  let index = from;
  while (index < source.length) {
    const char = source[index];
    if (char === "\\") {
      index += 2;
    } else if (char === "`") {
      return index + 1;
    } else if (char === "$" && source[index + 1] === "{") {
      openings.push({ braces: 0, start: index });
      return index + 2;
    } else {
      index++;
    }
  }
  return source.length;
}

function* scan(source: string, language: Language): Generator<ScanEvent> {
  const typescript = language === "ts";
  const openings: Opening[] = [];
  let parens = 0;
  let escaped = -1;
  let index = 0;
  while (index < source.length) {
    const char = source[index];
    if (char === '"' || char === "'") {
      index = quotedEnd(source, index);
    } else if (!typescript && char === "\\") {
      escaped = escapeEnd(source, index);
      index = escaped === -1 ? index + 1 : escaped;
    } else if (typescript && char === "`") {
      index = templatePartEnd(source, index + 1, openings);
    } else if (typescript && (char === "{" || char === "}")) {
      const opening = openings[openings.length - 1];
      if (opening === undefined) {
        index++;
      } else if (char === "{") {
        opening.braces++;
        index++;
      } else if (opening.braces > 0) {
        opening.braces--;
        index++;
      } else {
        openings.pop();
        yield { end: index + 1, kind: "expression", start: opening.start };
        index = templatePartEnd(source, index + 1, openings);
      }
    } else if (char === "/" && source[index + 1] === "*") {
      const end = commentEnd(source, index);
      yield { end, kind: "comment", start: index };
      index = end;
    } else if (typescript && char === "/" && source[index + 1] === "/") {
      const lineBreak = source.indexOf("\n", index);
      const end = lineBreak === -1 ? source.length : lineBreak;
      yield { end, kind: "comment", start: index };
      index = end;
    } else if (!typescript && (char === "u" || char === "U")) {
      const inName =
        index === escaped || (index > 0 && NAME_CHARACTER.test(source.charAt(index - 1)));
      const end = inName ? -1 : unquotedUrlEnd(source, index);
      index = end === -1 ? index + 1 : end;
    } else if (!typescript && (char === "(" || char === ")")) {
      parens = char === "(" ? parens + 1 : Math.max(0, parens - 1);
      index++;
    } else if (!typescript && parens === 0 && (char === "{" || char === "}" || char === ";")) {
      yield { char, index, kind: "mark" };
      index++;
    } else {
      index++;
    }
  }
}

export function withoutComments(source: string): string {
  let kept = "";
  let from = 0;
  for (const event of scan(source, "css")) {
    if (event.kind === "comment") {
      const lineBreaks = source.slice(event.start, event.end).replace(/[^\n]/g, "");
      kept += source.slice(from, event.start) + (lineBreaks || " ");
      from = event.end;
    }
  }
  return kept + source.slice(from);
}

export function templateExpressions(source: string): { start: number; end: number }[] {
  const expressions: { start: number; end: number }[] = [];
  for (const event of scan(source, "ts")) {
    if (event.kind === "expression") {
      expressions.push({ end: event.end, start: event.start });
    }
  }
  return expressions.sort((a, b) => a.start - b.start);
}

export interface CssBlock {
  readonly body: string;
  readonly prelude: string;
}

export function topLevelBlocks(css: string): CssBlock[] {
  const blocks: CssBlock[] = [];
  let depth = 0;
  let preludeStart = 0;
  let bodyStart = 0;
  let prelude = "";
  for (const event of scan(css, "css")) {
    if (event.kind !== "mark") {
      continue;
    }
    if (event.char === "{") {
      if (depth === 0) {
        prelude = withoutComments(css.slice(preludeStart, event.index)).trim();
        bodyStart = event.index + 1;
      }
      depth++;
    } else if (depth === 0) {
      preludeStart = event.index + 1;
    } else if (event.char === "}") {
      depth--;
      if (depth === 0) {
        blocks.push({ body: css.slice(bodyStart, event.index), prelude });
        preludeStart = event.index + 1;
      }
    }
  }
  return blocks;
}

export interface CssDeclaration {
  readonly comment: string | undefined;
  readonly line: number;
  readonly property: string;
  readonly value: string;
}

const IDENTIFIER_OPENING = /^(?:--.|-?[a-zA-Z_\u0080-\uFFFF\\])/;

function declarationsAt(css: string, inside: number): CssDeclaration[] {
  const declarations: CssDeclaration[] = [];
  let depth = inside;
  let start = 0;
  let line = 1;
  let counted = 0;
  const declare = (end: number, comment: string | undefined): void => {
    if (depth === 0) {
      return;
    }
    const text = withoutComments(css.slice(start, end));
    const nameStart = spaceEnd(text, 0);
    const nameStop = nameEnd(text, nameStart);
    const name = text.slice(nameStart, nameStop);
    const colon = spaceEnd(text, nameStop);
    if (text[colon] !== ":" || !IDENTIFIER_OPENING.test(name)) {
      return;
    }
    let first = spaceEnd(css, start);
    while (css.startsWith("/*", first)) {
      first = spaceEnd(css, commentEnd(css, first));
    }
    for (; counted < first; counted++) {
      if (css[counted] === "\n") {
        line++;
      }
    }
    const property = unescaped(name);
    declarations.push({
      comment,
      line,
      property: property.startsWith("--") ? property : property.toLowerCase(),
      value: text.slice(colon + 1).trim(),
    });
  };
  for (const event of scan(css, "css")) {
    if (event.kind !== "mark") {
      continue;
    }
    if (event.char === "{") {
      depth++;
      start = event.index + 1;
    } else if (event.char === "}") {
      declare(event.index, undefined);
      depth = Math.max(0, depth - 1);
      start = event.index + 1;
    } else {
      let after = event.index + 1;
      while (css[after] === " " || css[after] === "\t") {
        after++;
      }
      const close = css.startsWith("/*", after) ? css.indexOf("*/", after + 2) : -1;
      declare(event.index, close === -1 ? undefined : css.slice(after + 2, close).trim());
      start = close === -1 ? event.index + 1 : close + 2;
    }
  }
  declare(css.length, undefined);
  return declarations;
}

export function declarationsWithTrailingComment(css: string): CssDeclaration[] {
  return declarationsAt(css, 0);
}

export function ruleDeclarations(body: string): CssDeclaration[] {
  return declarationsAt(body, 1);
}
