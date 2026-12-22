import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { isStreamId, JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import { isNativeSessionId } from "./envoy-native-subjects";
import { isWellFormedText, isWholeNumber, readNativeJson, wireText } from "./envoy-native-text";

/**
 * The reading and writing every record codec of `src/envoy-native-*.ts` shares: the twin of
 * `readRecord`, `recordReader` and `encodeRecord` in packages/envoy/listenerwire/native
 * (records.go). A decoder takes a record's body as the bytes a client library holds, which it
 * decodes strictly, or as a string, which it refuses when it holds a lone surrogate, which no UTF-8
 * text holds: a lenient decoder writes U+FFFD for bytes that are not UTF-8, a text the wire never
 * held, where Go refuses them. A record is one JSON object, read as `readNativeJson` reads it; a
 * field outside the ones its record names, a missing field and a value past its bound are refused,
 * each with an Error whose message is `<what>: <why>`. `src/envoy-native.ts` does not re-export
 * this module: its names are the codecs' building blocks, not a contract.
 */

type Fields = Record<string, unknown>;

/** Go's zero time, which a Go record writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";

/** U+2028 and U+2029, which Go's encoding/json escapes in every string and JSON.stringify writes
 *  as they are. */
const LINE_SEPARATORS = /[\u2028\u2029]/g;

/** The text of `body`, the body of a record `what` names: its bytes decoded strictly, or a string
 *  that holds no lone surrogate. Anything else is refused as not UTF-8, as Go refuses it. */
export function bodyText(what: string, body: string | Uint8Array): string {
  try {
    return wireText(body, what);
  } catch {
    throw new Error(`${what}: not UTF-8`);
  }
}

/** The JSON value `body` holds (`bodyText`), read as `readNativeJson` reads it, and refused past
 *  `maxBytes` UTF-8 bytes where it is given, before any of it is read. */
export function readBody(what: string, body: string | Uint8Array, maxBytes?: number): unknown {
  if (maxBytes !== undefined) {
    const bytes = typeof body === "string" ? utf8Bytes(body) : body.length;
    if (bytes > maxBytes) throw new Error(`${what}: an encoding longer than ${maxBytes} bytes`);
  }
  const text = bodyText(what, body);
  try {
    return readNativeJson(text);
  } catch (error) {
    throw new Error(`${what}: not JSON: ${(error as Error).message}`);
  }
}

/** Whether `a` comes before `b` in the byte order of their UTF-8, the order Go compares strings
 *  in, which is the order of their code points. `<` compares UTF-16 units, which puts a character
 *  past U+FFFF before one from U+E000 to U+FFFF. */
function precedesInUtf8(a: string, b: string): boolean {
  for (let at = 0; at < a.length && at < b.length; ) {
    const x = a.codePointAt(at) as number;
    const y = b.codePointAt(at) as number;
    if (x !== y) return x < y;
    at += x > 0xffff ? 2 : 1;
  }
  return a.length < b.length;
}

/** The fields of one record, or of an object nested in it, which `what` names in each refusal. */
export class RecordReader {
  private constructor(
    readonly what: string,
    private readonly fields: Fields
  ) {}

  /** The record `body` holds (`readBody`), which is one JSON object. */
  static parse(what: string, body: string | Uint8Array, maxBytes?: number): RecordReader {
    return RecordReader.of(what, readBody(what, body, maxBytes));
  }

  /** `value`, a JSON value already read, as a JSON object. */
  static of(what: string, value: unknown): RecordReader {
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      throw new Error(`${what}: not a JSON object`);
    }
    return new RecordReader(what, value as Fields);
  }

  fail(reason: string): never {
    throw new Error(`${this.what}: ${reason}`);
  }

  /** Refuses a field outside required and optional, naming the first in byte order, as Go does,
   *  so that both refuse one body alike, and then a missing required one. */
  keys(required: readonly string[], optional: readonly string[] = []): this {
    let unknown: string | undefined;
    for (const key of Object.keys(this.fields)) {
      if (required.includes(key) || optional.includes(key)) continue;
      if (unknown === undefined || precedesInUtf8(key, unknown)) unknown = key;
    }
    if (unknown !== undefined) this.fail(`unknown field ${unknown}`);
    for (const key of required) {
      if (!(key in this.fields)) this.fail(`missing field ${key}`);
    }
    return this;
  }

  has(key: string): boolean {
    return key in this.fields;
  }

  isNull(key: string): boolean {
    return this.fields[key] === null;
  }

  /** Refuses a record whose `protocol` is not `version`. */
  protocol(version: number): void {
    const value = this.fields["protocol"];
    if (value !== version) this.fail(`unknown protocol version ${JSON.stringify(value)}`);
  }

  /** Refuses a record in the context records' JSON rules whose `v` is not `version`. */
  version(version: number): void {
    const value = this.fields["v"];
    if (value !== version) this.fail(`unknown version ${JSON.stringify(value)}`);
  }

  string(key: string): string {
    const value = this.fields[key];
    if (typeof value !== "string") this.fail(`${key} is not a string`);
    return value;
  }

  /** A text field: well-formed, with no control character, of at most max bytes. */
  text(key: string, max: number, nonEmpty = false): string {
    const value = this.string(key);
    if (!isWellFormedText(value) || hasControlCharacter(value)) {
      this.fail(`${key} holds a control character or no UTF-8 encoding`);
    }
    if (utf8Bytes(value) > max) this.fail(`${key} is longer than ${max} bytes`);
    if (nonEmpty && value === "") this.fail(`${key} is empty`);
    return value;
  }

  matching(key: string, valid: (value: string) => boolean, what: string): string {
    const value = this.fields[key];
    if (typeof value !== "string" || !valid(value)) this.fail(`${key} is not ${what}`);
    return value;
  }

  /** One word of `values`. */
  oneOf<T extends string>(key: string, values: readonly T[]): T {
    const value = this.fields[key];
    if (!(values as readonly unknown[]).includes(value)) {
      this.fail(`${key} ${JSON.stringify(value)} is none of ${values.join(", ")}`);
    }
    return value as T;
  }

  streamIdentity(key: string): string {
    return this.matching(key, isStreamId, "a stream identity");
  }

  /** A session id of the native path. */
  session(key: string): string {
    return this.matching(key, isNativeSessionId, "a session id of the native path");
  }

  /** A whole number from least to max. */
  integer(key: string, max = JSON_SEQUENCE_MAX, least = 0): number {
    const value = this.fields[key];
    if (!isWholeNumber(value, max) || value < least) {
      this.fail(`${key} is not a whole number from ${least} to ${max}`);
    }
    return value;
  }

  boolean(key: string): boolean {
    const value = this.fields[key];
    if (typeof value !== "boolean") this.fail(`${key} is not true or false`);
    return value;
  }

  /** A time's canonical text (`parseCanonicalTime`) other than Go's zero time. */
  time(key: string): string {
    return this.matching(
      key,
      (value) => value !== GO_ZERO_TIME && parseCanonicalTime(value) !== undefined,
      "a canonical RFC 3339 time in UTC"
    );
  }

  array(key: string): readonly unknown[] {
    const value = this.fields[key];
    if (!Array.isArray(value)) this.fail(`${key} is not a list`);
    return value;
  }

  /** The object `key` holds, named `<what> <key>` in a refusal. */
  object(key: string): RecordReader {
    return RecordReader.of(`${this.what} ${key}`, this.fields[key]);
  }
}

/**
 * `wire`, a record's fields in its Go wire struct's order, as Go's `encodeRecord` writes it:
 * encoding/json with HTML escaping off and no trailing newline. JSON.stringify writes the same text
 * for every value a record holds (the fields in the order they were set, an undefined one left out,
 * whole numbers in decimal, and each string with `\"`, `\\`, `\b`, `\f`, `\n`, `\r`, `\t`, every
 * other code point below U+0020 as `\u00xx` in lowercase hexadecimal, and `<`, `>` and `&` as they
 * are), but for U+2028 and U+2029, which only a string can hold and Go escapes. A lone surrogate,
 * which has no UTF-8 encoding and which Go refuses, comes out as its escape, which every decoder
 * here refuses.
 */
export function encodeRecord(wire: Fields): string {
  return JSON.stringify(wire).replace(LINE_SEPARATORS, (separator) =>
    separator === "\u2028" ? "\\u2028" : "\\u2029"
  );
}
