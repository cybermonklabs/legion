/**
 * What the held text's passes (`held-text.ts`, `held-text-inline.ts`) read a character as, by the
 * rules of the renderer's parser: white space and punctuation as CommonMark classes them, the
 * character a reference names, where a bare address ends as GFM reads it, a tag, and the key of a
 * reference's label.
 */
export function isAsciiPunctuation(code: number): boolean {
  return (
    (code >= 33 && code <= 47) ||
    (code >= 58 && code <= 64) ||
    (code >= 91 && code <= 96) ||
    (code >= 123 && code <= 126)
  );
}

const PUNCTUATION = /[\p{P}\p{S}]/u;
const WHITE_SPACE = /\s/u;

/** CommonMark's punctuation: ASCII's, and Unicode's punctuation and symbols. */
export function isPunctuation(character: string): boolean {
  const code = character.charCodeAt(0);
  return code < 128 ? isAsciiPunctuation(code) : PUNCTUATION.test(character);
}

export function isWhiteSpace(character: string): boolean {
  const code = character.charCodeAt(0);
  return code === 32 || (code >= 9 && code <= 13) || (code >= 128 && WHITE_SPACE.test(character));
}

/** The named character references a body is likeliest to hold, with their characters. The
 *  renderer knows every HTML name; any other here stays as written. */
const NAMED_REFERENCES: Record<string, string> = {
  amp: "&",
  apos: "'",
  bull: "•",
  copy: "©",
  deg: "°",
  divide: "÷",
  euro: "€",
  ge: "≥",
  gt: ">",
  hellip: "…",
  larr: "←",
  laquo: "«",
  ldquo: "“",
  le: "≤",
  lsquo: "‘",
  lt: "<",
  mdash: "—",
  middot: "·",
  minus: "−",
  nbsp: "\u00a0",
  ndash: "–",
  ne: "≠",
  para: "¶",
  plusmn: "±",
  pound: "£",
  quot: '"',
  raquo: "»",
  rarr: "→",
  rdquo: "”",
  reg: "®",
  rsquo: "’",
  sect: "§",
  times: "×",
  trade: "™",
};

const ENTITY = /&(?:#[xX]([0-9a-fA-F]{1,6})|#([0-9]{1,7})|([A-Za-z][A-Za-z0-9]{1,31}));/y;

/** The character the reference at `at` in `text` names and where the reference ends, or
 *  undefined where none that this reader knows stands there. */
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
/** What may stand before a bare address: before `www.`, and (any but a letter) before `http`. */
const BEFORE_WWW = /[\s(*_[\]~]/;
const LETTER = /[A-Za-z]/;
/** The characters a bare address's path or domain may end on, when nothing but such characters
 *  stands between them and the address's end. */
const TRAILING = /[!"')*,.:;?_~]/;

/** The character a character reference names, or undefined for a name not known here. */
function referenced(entity: RegExpExecArray): string | undefined {
  const [, hex, decimal, name] = entity;
  if (name !== undefined) {
    return Object.hasOwn(NAMED_REFERENCES, name) ? NAMED_REFERENCES[name] : undefined;
  }
  const point = Number.parseInt(hex ?? decimal, hex === undefined ? 10 : 16);
  const valid = point > 0 && point <= 0x10ffff && (point < 0xd800 || point > 0xdfff);
  return String.fromCodePoint(valid ? point : 0xfffd);
}

/** Where the bare address that starts at `at` in `text` ends, or -1 where none starts there:
 *  `www.` after a space or one of `(*_[]~`, or `http://` or `https://` after no letter, then a
 *  domain and its path. */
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

/** Where a bare address's domain from `from` in `text` ends, or -1 where it is no domain: none,
 *  or one with an underscore in either of its last two parts. */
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

/** Where a bare address's path from `from` in `text` ends: at a space, or where only trailing
 *  characters stand before one (`trailStop`), a `)` with no `(` of its own among them. */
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

/** -1 where nothing but trailing characters stand from `from` in `text` to a space, a `<` or the
 *  end, so a bare address ends at `from`; else where the first other character stands. A
 *  character reference and a `]` with no `(`, `[` or space after it are trailing too. */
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

const ATTRIBUTE = `(?:\\s+[A-Za-z_:][A-Za-z0-9_.:-]*(?:\\s*=\\s*(?:[^\\s"'=<>\`]+|'[^']*'|"[^"]*"))?)`;
export const OPEN_TAG = `<[A-Za-z][A-Za-z0-9-]*${ATTRIBUTE}*\\s*/?>`;
export const CLOSE_TAG = "</[A-Za-z][A-Za-z0-9-]*\\s*>";

/** A label as a reference names it: case and runs of white space do not count. */
export function labelKey(label: string): string {
  return label.trim().replace(/\s+/gu, " ").toLowerCase();
}
