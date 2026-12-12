/**
 * The text rules every module of Envoy's native delivery reads alike: well-formed text, a control
 * character, the lowercase hexadecimal forms of a digest and of a random id, a whole number,
 * base64, and the reading of a JSON value that every decoder of `src/envoy-native-*.ts` shares.
 * The Go twins are in packages/envoy/listenerwire/native (`json.go` and `digest.go`).
 * `src/index.ts` does not re-export this module: its names are the other modules' building
 * blocks, not a contract.
 */

/** Whether `text` holds no lone surrogate, so that it has a UTF-8 encoding at all. */
export function isWellFormedText(text: string): boolean {
  for (const character of text) {
    const code = character.codePointAt(0) ?? 0;
    if (code >= 0xd800 && code <= 0xdfff) return false;
  }
  return true;
}

/** A control character as Go's `unicode.IsControl` reads one, the category Cc: C0, DEL and C1. */
export const CONTROL_CHARACTER = /\p{Cc}/u;

/** Whether `value` is exactly `length` lowercase hexadecimal characters. */
export function isLowerHex(value: string, length: number): boolean {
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
  return isLowerHex(value, 64);
}

/** Whether `value` is 128 random bits as 32 lowercase hexadecimal characters: a catch-up request
 *  id, a retry nonce or a transfer id. */
export function isRandomId(value: string): boolean {
  return isLowerHex(value, 32);
}

/** Whether `value` is a whole number from 0 to `max`. */
export function isWholeNumber(value: unknown, max: number): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= max;
}

/** The alphabets of standard base64 and of base64url. */
export const BASE64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
export const BASE64URL_ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/** `bytes` in base64 of `alphabet`, with `=` padding when `padded`. */
export function base64(bytes: Uint8Array, alphabet: string, padded: boolean): string {
  let text = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const word = ((bytes[i] ?? 0) << 16) | ((bytes[i + 1] ?? 0) << 8) | (bytes[i + 2] ?? 0);
    const characters = Math.min(bytes.length - i, 3) + 1;
    for (let c = 0; c < 4; c++) {
      if (c < characters) text += alphabet[(word >> (18 - 6 * c)) & 63];
      else if (padded) text += "=";
    }
  }
  return text;
}

const WHOLE_NUMBER_TOKEN = /^[0-9]+$/;

/**
 * The value JSON `text` holds, read as the Go decoders of this package read it. `JSON.parse` reads
 * `1.0`, `1e3` and `-0` as whole numbers, where Go reads a whole number with `strconv.ParseUint`,
 * which refuses each; and it reads an escaped lone surrogate (`"\ud800"`) as itself, where Go
 * reads U+FFFD. So here a number token holding anything but digits (a sign, a fraction or an
 * exponent) reads as NaN, which no whole-number check takes, and a string holding a lone
 * surrogate, as a key or a value, refuses the whole text, as the Go twin refuses it before it
 * reads a field. Every number a native record or answer holds is a whole number from 0, and a
 * number in a field a decoder does not read stays unread in both languages. Throws a SyntaxError
 * for text that is not one JSON value.
 */
export function readNativeJson(text: string): unknown {
  // JSON.parse refuses text that is not one JSON value, so the walk below reads valid JSON alone.
  JSON.parse(text);
  let at = 0;
  const skipBlank = () => {
    while (at < text.length && " \t\n\r".includes(text[at] as string)) at++;
  };
  const readString = (): string => {
    const start = at;
    at++;
    while (text[at] !== '"') at += text[at] === "\\" ? 2 : 1;
    at++;
    const value = JSON.parse(text.slice(start, at)) as string;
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
