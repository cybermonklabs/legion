import { goBlankPattern } from "./go-blank";

export function isWellFormedText(text: string): boolean {
  for (const character of text) {
    const code = character.codePointAt(0) ?? 0;
    if (code >= 0xd800 && code <= 0xdfff) return false;
  }
  return true;
}

export function textBytes(text: string): Uint8Array {
  const bytes = new Uint8Array(text.length * 3);
  let at = 0;
  for (const character of text) {
    const code = character.codePointAt(0) as number;
    if (code >= 0xd800 && code <= 0xdfff) {
      throw new TypeError("a text holds a lone surrogate, which has no UTF-8 encoding");
    }
    if (code < 0x80) {
      bytes[at++] = code;
    } else if (code < 0x800) {
      bytes[at++] = 0xc0 | (code >> 6);
      bytes[at++] = 0x80 | (code & 0x3f);
    } else if (code < 0x10000) {
      bytes[at++] = 0xe0 | (code >> 12);
      bytes[at++] = 0x80 | ((code >> 6) & 0x3f);
      bytes[at++] = 0x80 | (code & 0x3f);
    } else {
      bytes[at++] = 0xf0 | (code >> 18);
      bytes[at++] = 0x80 | ((code >> 12) & 0x3f);
      bytes[at++] = 0x80 | ((code >> 6) & 0x3f);
      bytes[at++] = 0x80 | (code & 0x3f);
    }
  }
  return bytes.subarray(0, at);
}

const STRICT_UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

/**
 * The order of two texts by their UTF-8 bytes, which is Go's, and that of their code points. `<` orders them by their
 * UTF-16 units. A lone surrogate counts as the character that replaces it in UTF-8.
 */
export function compareUtf8(a: string, b: string): number {
  for (let i = 0; ; ) {
    const left = codePoint(a, i);
    const right = codePoint(b, i);
    if (left !== right || left < 0) return left - right;
    i += left > 0xffff ? 2 : 1;
  }
}

function codePoint(text: string, at: number): number {
  const code = text.codePointAt(at) ?? -1;
  return code >= 0xd800 && code <= 0xdfff ? 0xfffd : code;
}

export function wireText(value: string | Uint8Array, what: string): string {
  if (typeof value !== "string") return STRICT_UTF8.decode(value);
  if (!isWellFormedText(value)) throw new TypeError(`${what} has no UTF-8 encoding`);
  return value;
}

export const GO_SPACE_CLASS = goSpaceClass();

function goSpaceClass(): string {
  const set = /^\^\[(.+)\]\*\$$/u.exec(goBlankPattern.source)?.[1];
  if (set === undefined) {
    throw new Error(`goBlankPattern is no longer one character class: ${goBlankPattern.source}`);
  }
  return set;
}

export const DIGEST_HEX_LENGTH = 64;
export const RANDOM_ID_HEX_LENGTH = 32;

function isLowerHex(value: string, length: number): boolean {
  if (value.length !== length) return false;
  for (let i = 0; i < length; i++) {
    const code = value.charCodeAt(i);
    if ((code < 0x30 || code > 0x39) && (code < 0x61 || code > 0x66)) return false;
  }
  return true;
}

export function isDigestHex(value: string): boolean {
  return isLowerHex(value, DIGEST_HEX_LENGTH);
}

export function isRandomId(value: string): boolean {
  return isLowerHex(value, RANDOM_ID_HEX_LENGTH);
}

export function isWholeNumber(value: unknown, max: number): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= max;
}

export function wholeNumberText(value: bigint | number, max: number): string {
  const big = BigInt(value);
  if (big < 0n || big > BigInt(max)) {
    throw new RangeError(`${value} is not a whole number from 0 to ${max}`);
  }
  return big.toString();
}

/** The text of a JSON object: its fields in this order, each with the text of its value. */
export function objectText(fields: readonly (readonly [name: string, text: string])[]): string {
  return `{${fields.map(([name, text]) => `${JSON.stringify(name)}:${text}`).join(",")}}`;
}

export const BASE64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
export const BASE64URL_ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

const CHAR_CODES_PER_CALL = 0x8000;

export function base64(bytes: Uint8Array, alphabet: string, padded: boolean): string {
  const tail = bytes.length % 3;
  const length = ((bytes.length - tail) / 3) * 4 + (tail === 0 ? 0 : padded ? 4 : tail + 1);
  const codes = new Uint8Array(length);
  let at = 0;
  for (let i = 0; i < bytes.length; i += 3) {
    const word = ((bytes[i] ?? 0) << 16) | ((bytes[i + 1] ?? 0) << 8) | (bytes[i + 2] ?? 0);
    const characters = Math.min(bytes.length - i, 3) + 1;
    for (let c = 0; c < 4; c++) {
      if (c < characters) codes[at++] = alphabet.charCodeAt((word >> (18 - 6 * c)) & 63);
      else if (padded) codes[at++] = 0x3d;
    }
  }
  let text = "";
  for (let i = 0; i < codes.length; i += CHAR_CODES_PER_CALL) {
    text += String.fromCharCode(...codes.subarray(i, i + CHAR_CODES_PER_CALL));
  }
  return text;
}

const WHOLE_NUMBER_TOKEN = /^[0-9]+$/;

const JSON_MAX_NESTING_DEPTH = 10000;

const QUOTE = 0x22;
const BACKSLASH = 0x5c;
const OPEN_BRACE = 0x7b;
const CLOSE_BRACE = 0x7d;
const OPEN_BRACKET = 0x5b;
const CLOSE_BRACKET = 0x5d;

/** Refuses JSON nested deeper than encoding/json reads, whatever else is wrong with it. */
export function checkGoDepth(text: string): void {
  let depth = 0;
  for (let at = 0; at < text.length; at++) {
    const code = text.charCodeAt(at);
    if (code === QUOTE) {
      for (at++; at < text.length && text.charCodeAt(at) !== QUOTE; at++) {
        if (text.charCodeAt(at) === BACKSLASH) at++;
      }
    } else if (code === OPEN_BRACE || code === OPEN_BRACKET) {
      if (++depth > JSON_MAX_NESTING_DEPTH) {
        throw new SyntaxError(
          `JSON nested more than ${JSON_MAX_NESTING_DEPTH} levels deep, which encoding/json refuses`
        );
      }
    } else if (code === CLOSE_BRACE || code === CLOSE_BRACKET) {
      depth--;
    }
  }
}

/** What the value of a JSON object does not show: its text, and whether it names a member twice. */
export interface NativeJsonSource {
  readonly text: string;
  readonly doubled: boolean;
}

/** The value of the JSON `text` as Go reads it: of a member that an object names twice it keeps the
 *  last, as encoding/json does. It gives `sources` the source of each object. */
export function readNativeJson(text: string, sources?: WeakMap<object, NativeJsonSource>): unknown {
  checkGoDepth(text);
  JSON.parse(text);
  let at = 0;
  const skipBlank = () => {
    while (at < text.length && " \t\n\r".includes(text[at] as string)) at++;
  };
  const readString = (): string => {
    const start = at;
    let escaped = false;
    at++;
    while (text[at] !== '"') {
      if (text[at] === "\\") {
        escaped = true;
        at += 2;
      } else {
        at++;
      }
    }
    at++;
    const value = escaped
      ? (JSON.parse(text.slice(start, at)) as string)
      : text.slice(start + 1, at - 1);
    if (!isWellFormedText(value)) throw new SyntaxError("a JSON string holds a lone surrogate");
    return value;
  };
  const readValue = (): unknown => {
    skipBlank();
    switch (text[at]) {
      case "{": {
        const start = at++;
        const object: Record<string, unknown> = {};
        let doubled = false;
        skipBlank();
        let open = text[at] !== "}";
        if (!open) at++;
        while (open) {
          skipBlank();
          const key = readString();
          skipBlank();
          at++;
          doubled ||= Object.hasOwn(object, key);
          Object.defineProperty(object, key, {
            value: readValue(),
            writable: true,
            enumerable: true,
            configurable: true,
          });
          skipBlank();
          open = text[at++] !== "}";
        }
        sources?.set(object, { text: text.slice(start, at), doubled });
        return object;
      }
      case "[": {
        at++;
        const array: unknown[] = [];
        skipBlank();
        if (text[at] === "]") {
          at++;
          return array;
        }
        for (;;) {
          array.push(readValue());
          skipBlank();
          if (text[at++] === "]") return array;
        }
      }
      case '"':
        return readString();
      default: {
        const start = at;
        while (at < text.length && !",]} \t\n\r".includes(text[at] as string)) at++;
        const token = text.slice(start, at);
        if (token === "true") return true;
        if (token === "false") return false;
        if (token === "null") return null;
        return WHOLE_NUMBER_TOKEN.test(token) ? Number(token) : Number.NaN;
      }
    }
  };
  return readValue();
}

export function pageTake(
  itemBytes: readonly number[],
  overhead: number,
  budget: number,
  maxItems = itemBytes.length
): number {
  let used = overhead;
  let taken = 0;
  for (const bytes of itemBytes) {
    if (taken === maxItems) break;
    const next = used + bytes + (taken === 0 ? 0 : 1);
    if (next > budget) break;
    used = next;
    taken += 1;
  }
  return taken;
}

export const JSON_SEQUENCE_MAX = 2 ** 53 - 1;
export const quoted = (value: string): string => JSON.stringify(value);
export const number = (value: bigint | number): string => wholeNumberText(value, JSON_SEQUENCE_MAX);

export function checked(text: string, decode: (body: string) => unknown): string {
  decode(text);
  return text;
}
