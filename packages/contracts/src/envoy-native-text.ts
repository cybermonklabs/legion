import { goBlankPattern } from "./go-blank";

/**
 * The text rules every module of Envoy's native delivery reads alike: well-formed text, its UTF-8
 * bytes and the strict reading of a wire value's bytes as text, Go's white space, the lowercase
 * hexadecimal forms of a digest and of a random id, a whole number, base64, and the reading of a
 * JSON value that every decoder of `src/envoy-native-*.ts` shares. The Go twins are in
 * packages/envoy/listenerwire/native (`json.go` and `digest.go`). `src/envoy-native.ts` does not
 * re-export this module: its names are the other modules' building blocks, not a contract.
 */

/** Whether `text` holds no lone surrogate, so that it has a UTF-8 encoding at all. */
export function isWellFormedText(text: string): boolean {
  for (const character of text) {
    const code = character.codePointAt(0) ?? 0;
    if (code >= 0xd800 && code <= 0xdfff) return false;
  }
  return true;
}

/**
 * The UTF-8 bytes of `text`, written code point by code point rather than by TextEncoder: Bun
 * 1.3's encoder writes a non-ASCII Latin-1 character of a long string as one byte (`utf8Bytes` in
 * dispatch-text-rules.ts), and a digest, an id or a key over those bytes would differ from Go's.
 * A lone surrogate has no UTF-8 encoding: an encoder would write U+FFFD for it, a different text
 * than the caller named, so a text holding one is refused.
 */
export function textBytes(text: string): Uint8Array {
  // Each UTF-16 unit takes at most three bytes, and a surrogate pair's two units four.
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

/** A decoder that throws for bytes that are not UTF-8 rather than writing U+FFFD for them, and
 *  keeps a byte order mark as the text it is. */
const STRICT_UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

/** `value`'s text: bytes decoded strictly, or a string that has a UTF-8 encoding. Anything else
 *  is refused with a TypeError, since a lenient decoder would write U+FFFD for it, a text the wire
 *  never held. */
export function wireText(value: string | Uint8Array, what: string): string {
  if (typeof value !== "string") return STRICT_UTF8.decode(value);
  if (!isWellFormedText(value)) throw new TypeError(`${what} has no UTF-8 encoding`);
  return value;
}

/** The characters Go's `unicode.IsSpace` reports, as the contents of a character class: the class
 *  `goBlankPattern` (`./go-blank.ts`) is written with, read from it so that it is written out in one
 *  place. */
export const GO_SPACE_CLASS = goSpaceClass();

function goSpaceClass(): string {
  const set = /^\^\[(.+)\]\*\$$/u.exec(goBlankPattern.source)?.[1];
  if (set === undefined) {
    throw new Error(`goBlankPattern is no longer one character class: ${goBlankPattern.source}`);
  }
  return set;
}

/** The length of a SHA-256 digest in lowercase hexadecimal, and of 128 random bits. */
export const DIGEST_HEX_LENGTH = 64;
export const RANDOM_ID_HEX_LENGTH = 32;

/** Whether `value` is exactly `length` lowercase hexadecimal characters. */
function isLowerHex(value: string, length: number): boolean {
  if (value.length !== length) return false;
  for (let i = 0; i < length; i++) {
    const code = value.charCodeAt(i);
    if ((code < 0x30 || code > 0x39) && (code < 0x61 || code > 0x66)) return false;
  }
  return true;
}

/** Whether `value` is a SHA-256 digest as 64 lowercase hexadecimal characters: the form of every
 *  native digest, copy id and context id, and of a Cipher transition's link digest. */
export function isDigestHex(value: string): boolean {
  return isLowerHex(value, DIGEST_HEX_LENGTH);
}

/** Whether `value` is 128 random bits as 32 lowercase hexadecimal characters: a catch-up request
 *  id, a retry nonce or a transfer id. */
export function isRandomId(value: string): boolean {
  return isLowerHex(value, RANDOM_ID_HEX_LENGTH);
}

/** Whether `value` is a whole number from 0 to `max`. */
export function isWholeNumber(value: unknown, max: number): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= max;
}

/** `value` as a JSON body writes a whole number from 0 to `max`, in decimal. */
export function wholeNumberText(value: bigint | number, max: number): string {
  const big = BigInt(value);
  if (big < 0n || big > BigInt(max)) {
    throw new RangeError(`${value} is not a whole number from 0 to ${max}`);
  }
  return big.toString();
}

/** The alphabets of standard base64 and of base64url. */
export const BASE64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
export const BASE64URL_ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/** How many character codes one `String.fromCharCode` call takes, below every engine's limit on
 *  the arguments of a call. */
const CHAR_CODES_PER_CALL = 0x8000;

/** `bytes` in base64 of `alphabet`, with `=` padding when `padded`. The characters are written
 *  into one buffer of the output's length, which is ASCII, and read out in chunks. */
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

/** The most objects and arrays Go's encoding/json reads open at once, the outermost counted: its
 *  scanner refuses a text that opens one more (`maxNestingDepth`). */
const JSON_MAX_NESTING_DEPTH = 10000;

const QUOTE = 0x22;
const BACKSLASH = 0x5c;
const OPEN_BRACE = 0x7b;
const CLOSE_BRACE = 0x7d;
const OPEN_BRACKET = 0x5b;
const CLOSE_BRACKET = 0x5d;

/**
 * Whether `text` opens more than JSON_MAX_NESTING_DEPTH objects and arrays at once. It is one loop
 * over the text, with no recursion and no stack, so a text nested past any stack's depth is
 * measured rather than overflowing it; the contents of a string are skipped, so a bracket in one
 * opens nothing. Text that is not one JSON value is measured as it stands, and JSON.parse then
 * refuses it.
 */
export function nestsPastGoDepth(text: string): boolean {
  let depth = 0;
  for (let at = 0; at < text.length; at++) {
    const code = text.charCodeAt(at);
    if (code === QUOTE) {
      for (at++; at < text.length && text.charCodeAt(at) !== QUOTE; at++) {
        if (text.charCodeAt(at) === BACKSLASH) at++;
      }
    } else if (code === OPEN_BRACE || code === OPEN_BRACKET) {
      if (++depth > JSON_MAX_NESTING_DEPTH) return true;
    } else if (code === CLOSE_BRACE || code === CLOSE_BRACKET) {
      depth--;
    }
  }
  return false;
}

/**
 * The value JSON `text` holds, read as the Go decoders of this package read it. `JSON.parse` reads
 * `1.0`, `1e3` and `-0` as whole numbers, where Go reads a whole number with `strconv.ParseUint`,
 * which refuses each; and it reads an escaped lone surrogate (`"\ud800"`) as itself, where Go
 * reads U+FFFD. So here a number token holding anything but digits (a sign, a fraction or an
 * exponent) reads as NaN, which no whole-number check takes, and a string holding a lone
 * surrogate, as a key or a value, refuses the whole text, as the Go twin refuses it before it
 * reads a field. Every number a native record or answer holds is a whole number from 0, and a
 * number in a field a decoder does not read stays unread in both languages. Go's encoding/json
 * also refuses a text that opens more than 10000 objects and arrays at once, the outermost
 * counted, wherever they stand, a member no decoder reads among them, where `JSON.parse` reads
 * deeper. So such a text is refused here too, by a scan that keeps no stack (`nestsPastGoDepth`)
 * and runs before `JSON.parse`, so that neither the parse nor the walk below meets a text nested
 * deeper. Throws a SyntaxError for text that is not one JSON value or that nests past that depth.
 */
export function readNativeJson(text: string): unknown {
  if (nestsPastGoDepth(text)) {
    throw new SyntaxError(
      `JSON nested more than ${JSON_MAX_NESTING_DEPTH} levels deep, which encoding/json refuses`
    );
  }
  // JSON.parse refuses text that is not one JSON value, so the walk below reads valid JSON alone.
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
    // A string with no escape is its own content; the parse above proved every token valid.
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
        at++;
        const object: Record<string, unknown> = {};
        skipBlank();
        if (text[at] === "}") {
          at++;
          return object;
        }
        for (;;) {
          skipBlank();
          const key = readString();
          skipBlank();
          at++;
          // As JSON.parse does: an own property even for `__proto__`, the last of a repeated key.
          Object.defineProperty(object, key, {
            value: readValue(),
            writable: true,
            enumerable: true,
            configurable: true,
          });
          skipBlank();
          if (text[at++] === "}") return object;
        }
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
