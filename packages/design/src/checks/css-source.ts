/**
 * The one scanner the look tests read a style sheet or a source file through. It knows the strings
 * (`"…"` and `'…'`, with escapes) of both, the escapes (`\;`), parentheses and unquoted `url(…)` of
 * a style sheet, and the template literals (`` `…${…}…` ``) and `//` line comments of a TypeScript
 * source, so what it reports (a comment, a rule's brace, a declaration's `;`, a template
 * expression) is never text inside a string or an escape, and a brace or a `;` inside a style
 * sheet's parentheses marks nothing. A pattern such as `/\/\*[\s\S]*?\*\//g` knows none of them: a
 * `/*` inside `content: "/*"` or `"src/**\/*.ts"` starts a comment for it, and everything up to the
 * next `*\/` goes; a pattern that counts braces stops at the `}` of a string.
 */

/** A dark-scheme media prelude after whitespace is collapsed to single spaces and trimmed. */
export const DARK_SCHEME_PRELUDE = /^@media\s*\(\s*prefers-color-scheme\s*:\s*dark\s*\)$/;

type Language = "css" | "ts";

/** What `scan` reports. A comment is `start` to `end`; a template expression is its `${` to just
 *  past its `}`; a mark is the `{`, the `}` or the `;` of a style sheet at `index`. */
type ScanEvent =
  | { readonly kind: "comment"; readonly end: number; readonly start: number }
  | { readonly kind: "expression"; readonly end: number; readonly start: number }
  | { readonly kind: "mark"; readonly char: "{" | "}" | ";"; readonly index: number };

/** A `${` being read: where it starts, and how many `{` of its own are still open. */
interface Opening {
  braces: number;
  readonly start: number;
}

/** The end of the string literal that opens at `start`: just past its closing quote, or at the
 *  line break that ends it unclosed, as a CSS string and a JavaScript string both end. */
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

/** A CSS escape: a backslash and one to six hex digits, which it captures, with the one white
 *  space that may end them, or a backslash and the one character after it, which it captures,
 *  where that is no line break. */
const ESCAPE_AT = /\\(?:([0-9a-fA-F]{1,6})(?:\r\n|[ \t\n\r\f])?|([^\n\r\f]))/y;
const ESCAPES = new RegExp(ESCAPE_AT.source, "g");

/** A character of a CSS name besides an escape: a letter, a digit, `_`, `-` or one past ASCII. */
const NAME_CHARACTER = /[\w\-\u0080-\uFFFF]/;

/** The end of the CSS escape at `start`, just past it; -1 where the backslash there escapes
 *  nothing, as before a line break or at the end. */
function escapeEnd(source: string, start: number): number {
  ESCAPE_AT.lastIndex = start;
  return ESCAPE_AT.test(source) ? ESCAPE_AT.lastIndex : -1;
}

/** The end of the run of name characters and escapes that starts at `start`. */
function nameEnd(source: string, start: number): number {
  let index = start;
  while (index < source.length) {
    if (source[index] === "\\") {
      const end = escapeEnd(source, index);
      if (end === -1) {
        return index;
      }
      index = end;
    } else if (NAME_CHARACTER.test(source[index])) {
      index++;
    } else {
      return index;
    }
  }
  return index;
}

/** `name` with each escape in it read as the character it stands for, and as U+FFFD where it
 *  stands for zero, a surrogate or a code point past Unicode's last. */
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

/** The end of the CSS white space that starts at `from`. */
function spaceEnd(source: string, from: number): number {
  let index = from;
  while (index < source.length && " \t\n\r\f".includes(source[index])) {
    index++;
  }
  return index;
}

/** Where an unquoted `url(…)` opens: `url(`, spaces, and a first character that is no quote. */
const UNQUOTED_URL = /url\(\s*[^\s"']/iy;

/** The end of the unquoted `url(…)` that opens at `start`, just past its `)`: a CSS token whose
 *  whole text, `/*`, `;` and an escaped `\)` too, is the address. -1 where none opens there; a
 *  quoted `url("…")` is a string inside parentheses and the string scan reads it. */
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

/** The end of the block comment that opens at `start`, just past its `*\/`. */
function commentEnd(source: string, start: number): number {
  const close = source.indexOf("*/", start + 2);
  return close === -1 ? source.length : close + 2;
}

/** The end of the part of the template literal that starts at `from`, inside its backticks: just
 *  past the closing backtick, or just past a `${`, which `openings` then holds with no `{` of its
 *  own open yet. */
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

/**
 * Walks `source` once and reports, in the order they close, its comments, and then by `language`:
 * the `{`, `}` and `;` of a `"css"` source that stand outside every string, comment, escape,
 * parenthesis and unquoted `url(…)`, or the template expressions of a `"ts"` source, each balanced
 * against the braces inside it, a nested template's too.
 */
function* scan(source: string, language: Language): Generator<ScanEvent> {
  const typescript = language === "ts";
  const openings: Opening[] = [];
  /** How many `(` of a style sheet are open. */
  let parens = 0;
  /** Where the last escape of a style sheet ends: a name it is part of goes on there. */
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
    } else if (typescript && openings.length > 0 && (char === "{" || char === "}")) {
      const opening = openings[openings.length - 1];
      if (char === "{") {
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
      // A `u` that goes on a name, after a name's character or an escape, opens no `url(…)`.
      const inName = index === escaped || (index > 0 && NAME_CHARACTER.test(source[index - 1]));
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

/**
 * The style sheet `source` with its comments taken out: each comment becomes the line breaks it
 * held, or one space where it held none, so no two tokens run together and every line keeps its
 * number. What a string or an unquoted `url(…)` holds is never a comment, and an escaped `/` opens
 * none.
 */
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

/**
 * The template expressions of a TypeScript `source` (`${…}` inside backticks), each from its `${`
 * to just past its `}`, in the order written. An expression holds the braces and the templates
 * written inside it, and a `${` in a string or a comment is none.
 */
export function templateExpressions(source: string): { start: number; end: number }[] {
  const expressions: { start: number; end: number }[] = [];
  for (const event of scan(source, "ts")) {
    if (event.kind === "expression") {
      expressions.push({ end: event.end, start: event.start });
    }
  }
  return expressions.sort((a, b) => a.start - b.start);
}

/** One block of a style sheet: the selector or at-rule before its `{`, and what is inside. */
export interface CssBlock {
  readonly body: string;
  readonly prelude: string;
}

/**
 * The blocks of `css` that stand at its top level, in the order written: each with its prelude,
 * trimmed and with its comments out, and its body as written. A `{` or a `}` inside a string, an
 * unquoted `url(…)` or parentheses, or escaped, opens and closes nothing. A body is a style sheet
 * too, so `topLevelBlocks` reads the blocks of an `@media` inside it.
 */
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

/** The complete, unescaped class names in qualified rule selectors, including nested rules. */
export function classSelectorNames(css: string): ReadonlySet<string> {
  const names = new Set<string>();
  const readSelector = (selector: string): void => {
    let brackets = 0;
    let index = 0;
    while (index < selector.length) {
      const char = selector[index];
      if (char === '"' || char === "'") {
        index = quotedEnd(selector, index);
      } else if (char === "\\") {
        const end = escapeEnd(selector, index);
        index = end === -1 ? index + 1 : end;
      } else if (char === "[") {
        brackets++;
        index++;
      } else if (char === "]") {
        brackets--;
        index++;
      } else if (char === "." && brackets === 0) {
        const start = index + 1;
        const end = nameEnd(selector, start);
        const name = selector.slice(start, end);
        if (IDENTIFIER_OPENING.test(name)) names.add(unescaped(name));
        index = end;
      } else {
        index++;
      }
    }
  };
  const visit = (sheet: string, inRule: boolean): void => {
    for (const { prelude, body } of topLevelBlocks(sheet)) {
      // A custom property's block value is not a nested style rule.
      if (
        inRule &&
        prelude.startsWith("--") &&
        prelude[spaceEnd(prelude, nameEnd(prelude, 0))] === ":"
      )
        continue;
      const atRule = prelude.startsWith("@");
      if (!atRule) readSelector(prelude);
      visit(body, inRule || !atRule);
    }
  };
  visit(css, false);
  return names;
}

/** One declaration of a style sheet: its property, the line it starts on, its value with the
 *  comments taken out, and the text of the comment that ends it, `undefined` where none does. */
export interface CssDeclaration {
  readonly comment: string | undefined;
  /** The 1-based line of the text read that its property starts on, past the comments ahead of
   *  it, whose line breaks count. */
  readonly line: number;
  /** The property with its escapes read (`\63 olor` is `color`), in lower case unless it is a
   *  custom property (`--…`), whose case is part of its name. */
  readonly property: string;
  readonly value: string;
}

/** How a CSS identifier opens, its escapes as written: `--` and one more character, or an
 *  optional `-` and a letter, a `_`, a character past ASCII or an escape. */
const IDENTIFIER_OPENING = /^(?:--.|-?[a-zA-Z_\u0080-\uFFFF\\])/;

/** The declarations of `css`, which is a rule's inside where `inside` is 1 and a whole style sheet
 *  where it is 0, whose declarations are those of its rules. */
function declarationsAt(css: string, inside: number): CssDeclaration[] {
  const declarations: CssDeclaration[] = [];
  /** How many rules are open. */
  let depth = inside;
  /** Where the declaration or the selector being read began. */
  let start = 0;
  /** The line of `css` that `counted` is on. Declarations are read in the order written, so the
   *  count only goes forward. */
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

/**
 * Each declaration of the style sheet `css`, in the order written and at any depth of rule: its
 * property, the line it starts on, its value and the comment that ends it, which is the comment
 * that follows its `;` on its own line. A comment of any other place ends no declaration and is
 * part of none: a colour named in a comment between two rules, or ahead of a declaration, or
 * inside its value, is no declaration's. A `;`, a `{`, a `}` or a `/*` inside a string or an
 * unquoted `url(…)`, or escaped, ends nothing and starts nothing, nor does a `;`, a `{` or a `}`
 * inside parentheses. A declaration the last of its rule with no `;` has no comment.
 */
export function declarationsWithTrailingComment(css: string): CssDeclaration[] {
  return declarationsAt(css, 0);
}

/** `declarationsWithTrailingComment` for what is inside one rule, a `CssBlock`'s `body`. */
export function ruleDeclarations(body: string): CssDeclaration[] {
  return declarationsAt(body, 1);
}

/** A statement or a block whose first word is `@import`, in any case. */
const IMPORT_RULE = /^@import(?![\w\-\u0080-\uFFFF\\])/i;

/** An `@import` statement with its comments out: its address, a string or a `url(…)` with the
 *  address quoted or bare, and whatever conditions follow it up to its `;` (a `layer` or
 *  `layer(…)`, a `supports(…)`, a media query list, Tailwind's `source(…)`), which no reader
 *  needs. */
const IMPORT_STATEMENT =
  /^@import\s*(?:"([^"\\\n]+)"|'([^'\\\n]+)'|url\(\s*(?:"([^"\\\n]+)"|'([^'\\\n]+)'|([^\s"'()\\]+))\s*\))[\s\S]*;$/i;

/** The error for an `@import` of `css` from `start` to `end` that is no statement this reader
 *  reads, naming it and where it stands. */
function unreadImport(css: string, start: number, end: number): Error {
  const line = css.slice(0, start).split("\n").length;
  const statement = withoutComments(css.slice(start, end)).trim();
  return new Error(
    `Stylesheet @import at offset ${start} (line ${line}) does not parse: ${statement}`
  );
}

/** One top-level import statement of a stylesheet: the offsets that delimit it and its address. */
export interface StylesheetImport {
  start: number;
  end: number;
  specifier: string;
}

/**
 * The top-level import statements of a stylesheet, with the offsets that delimit each one and the
 * address each imports, whatever conditions follow it. A top-level statement or block that begins
 * with `@import` and is no such statement throws, naming it and its offset: one whose address this
 * does not read, and one with no `;` before a block or the end of the sheet. So no reader of the
 * imports misses a sheet.
 */
export function stylesheetImports(css: string): StylesheetImport[] {
  const imports: StylesheetImport[] = [];
  let depth = 0;
  let from = 0;
  /** Where the statement or block that starts after `from` begins: past spaces and comments. */
  const opening = (): number => {
    let start = spaceEnd(css, from);
    while (css.startsWith("/*", start)) {
      start = spaceEnd(css, commentEnd(css, start));
    }
    return start;
  };
  for (const event of scan(css, "css")) {
    if (event.kind !== "mark") continue;
    if (event.char === "{") {
      if (depth === 0) {
        const start = opening();
        if (IMPORT_RULE.test(css.slice(start, event.index))) {
          throw unreadImport(css, start, event.index + 1);
        }
      }
      depth++;
    } else if (event.char === "}") {
      depth--;
      if (depth === 0) from = event.index + 1;
    } else if (depth === 0) {
      const start = opening();
      const statement = withoutComments(css.slice(start, event.index + 1));
      if (IMPORT_RULE.test(statement)) {
        const match = IMPORT_STATEMENT.exec(statement);
        if (match === null) throw unreadImport(css, start, event.index + 1);
        const specifier = match[1] ?? match[2] ?? match[3] ?? match[4] ?? match[5];
        imports.push({ end: event.index + 1, specifier, start });
      }
      from = event.index + 1;
    }
  }
  if (depth === 0) {
    const start = opening();
    if (IMPORT_RULE.test(css.slice(start))) throw unreadImport(css, start, css.length);
  }
  return imports;
}
