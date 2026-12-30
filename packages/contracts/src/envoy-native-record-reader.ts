import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { isStreamId, JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import { isNativeSessionId } from "./envoy-native-subjects";
import {
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  type NativeJsonSource,
  readNativeJson,
  wireText,
} from "./envoy-native-text";

type Fields = Record<string, unknown>;

const GO_ZERO_TIME = "0001-01-01T00:00:00Z";

const LINE_SEPARATORS = /[\u2028\u2029]/g;

export function bodyText(what: string, body: string | Uint8Array): string {
  try {
    return wireText(body, what);
  } catch {
    throw new Error(`${what}: not UTF-8`);
  }
}

export function readBody(
  what: string,
  body: string | Uint8Array,
  maxBytes?: number,
  sources?: WeakMap<object, NativeJsonSource>
): unknown {
  if (maxBytes !== undefined) {
    const bytes = typeof body === "string" ? utf8Bytes(body) : body.length;
    if (bytes > maxBytes) throw new Error(`${what}: an encoding longer than ${maxBytes} bytes`);
  }
  const text = bodyText(what, body);
  try {
    return readNativeJson(text, sources);
  } catch (error) {
    throw new Error(`${what}: not JSON: ${(error as Error).message}`);
  }
}

function precedesInUtf8(a: string, b: string): boolean {
  for (let at = 0; at < a.length && at < b.length; ) {
    const x = a.codePointAt(at) as number;
    const y = b.codePointAt(at) as number;
    if (x !== y) return x < y;
    at += x > 0xffff ? 2 : 1;
  }
  return a.length < b.length;
}

export class RecordReader {
  private constructor(
    readonly what: string,
    private readonly fields: Fields
  ) {}

  static parse(
    what: string,
    body: string | Uint8Array,
    maxBytes?: number,
    sources?: WeakMap<object, NativeJsonSource>
  ): RecordReader {
    return RecordReader.of(what, readBody(what, body, maxBytes, sources));
  }

  static of(what: string, value: unknown): RecordReader {
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      throw new Error(`${what}: not a JSON object`);
    }
    return new RecordReader(what, value as Fields);
  }

  fail(reason: string): never {
    throw new Error(`${this.what}: ${reason}`);
  }

  keys(required: readonly string[], optional: readonly string[] = []): this {
    let unknown: string | undefined;
    for (const key of Object.keys(this.fields)) {
      if (required.includes(key) || optional.includes(key)) continue;
      if (unknown === undefined || precedesInUtf8(key, unknown)) unknown = key;
    }
    if (unknown !== undefined) this.fail(`unknown field ${unknown}`);
    return this.required(required);
  }

  required(keys: readonly string[]): this {
    for (const key of keys) {
      if (!(key in this.fields)) this.fail(`missing field ${key}`);
    }
    return this;
  }

  /** The names of the fields, in the order of their bytes. */
  names(): readonly string[] {
    return Object.keys(this.fields).sort((a, b) => (precedesInUtf8(a, b) ? -1 : 1));
  }

  has(key: string): boolean {
    return key in this.fields;
  }

  value(key: string): unknown {
    return this.fields[key];
  }

  isNull(key: string): boolean {
    return this.fields[key] === null;
  }

  protocol(version: number): void {
    const value = this.fields["protocol"];
    if (value !== version) this.fail(`unknown protocol version ${JSON.stringify(value)}`);
  }

  version(version: number): void {
    const value = this.fields["v"];
    if (value !== version) this.fail(`unknown version ${JSON.stringify(value)}`);
  }

  string(key: string): string {
    const value = this.fields[key];
    if (typeof value !== "string") this.fail(`${key} is not a string`);
    return value;
  }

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

  session(key: string): string {
    return this.matching(key, isNativeSessionId, "a session id of the native path");
  }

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

  object(key: string): RecordReader {
    return RecordReader.of(`${this.what} ${key}`, this.fields[key]);
  }
}

/** The id of a request, which its answer names, in a heartbeat and in the calls of a session. */
export function requestId(reader: RecordReader): string {
  return reader.matching("request_id", isRandomId, "32 lowercase hexadecimal characters");
}

export function oneForm<T extends string>(r: RecordReader, forms: readonly T[], what: string): T {
  const present = forms.filter((form) => r.has(form));
  if (present.length !== 1) {
    r.fail(`${what} of ${present.length === 0 ? "no form" : "more than one form"}`);
  }
  return present[0] as T;
}

export function encodeRecord(wire: Fields): string {
  return JSON.stringify(wire).replace(LINE_SEPARATORS, (separator) =>
    separator === "\u2028" ? "\\u2028" : "\\u2029"
  );
}
