import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { SEQUENCE_MAX } from "./envoy-native-digest";
import {
  INT64_MAX,
  isOriginProject,
  isOriginSubject,
  isStoreIdentity,
  JSON_SEQUENCE_MAX,
  PROJECT_KEY_MAX_BYTES,
  parseSequence,
  STORE_IDENTITY_MAX_BYTES,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import { RecordReader, readBody } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import {
  DIGEST_HEX_LENGTH,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  type NativeJsonSource,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * How a field of a stored form is written. `uint` and `time` are decimal texts of a uint64 and of
 * nanoseconds since 1970 up to the int64 bound, `seq` the decimal text of a number that a client
 * library reads, up to 2^53 − 1, `ms` a JSON number of milliseconds up to 2^53 − 1, `store` a
 * mailbox or log identity, `stream` a stream's own identity, `id` 32 and `digest` 64 lowercase
 * hexadecimal characters, `prior_id` an id or empty, `text` printable text of at most `max` bytes,
 * `list` one JSON object of at most `max` bytes kept as its text, `word` one of `words`, `true` a
 * flag that stands only as true, `uints` at most `max` uint64 decimal texts, `mentions` session ids
 * to texts of at most `max` bytes as encoded, `subject` and `project` a message's origin, the
 * project empty for none, `project_key` a project key that is never empty, and `envelope` a text of
 * at most `max` bytes as an encoded JSON string. A field of any other kind holds a form of its own
 * table, which that kind names.
 */
export type FieldKind =
  | "uint"
  | "seq"
  | "time"
  | "ms"
  | "store"
  | "stream"
  | "id"
  | "prior_id"
  | "digest"
  | "text"
  | "list"
  | "word"
  | "true"
  | "uints"
  | "mentions"
  | "subject"
  | "project"
  | "project_key"
  | "envelope";

/** One field of a stored form, which the Go generator reads too. `Name` is a form of its table. */
export interface FormField<Name extends string = string> {
  readonly name: string;
  readonly go: string;
  readonly kind: FieldKind | Name;
  readonly doc: string;
  /** May be absent where it may stand. A field that is not optional stands wherever it may. */
  readonly optional?: true;
  /** A uint that is never 0: an optional one is absent instead. */
  readonly positive?: true;
  /** Stands only while this earlier uint field is above 0. */
  readonly when?: string;
  /** Never stands while this earlier field stands. */
  readonly unless?: string;
  /** With `when`: may stand while its condition fails too. */
  readonly kept?: true;
  /** With `when`: need not stand while this earlier flag stands, and is never 0 there. */
  readonly optionalWith?: string;
  /** A uint that is 0 while this earlier field is the empty text. */
  readonly zeroUnless?: string;
  /** Never stands while this word field of the record holds this word. */
  readonly absentWith?: readonly [field: string, word: string];
  readonly words?: readonly string[];
  /** The prefix of the Go constants of `words`. */
  readonly wordPrefix?: string;
  readonly max?: number;
  /** A list of exactly this many values of the form that `kind` names. */
  readonly exactly?: number;
}

export type Forms<Name extends string = string> = Readonly<
  Record<Name, readonly FormField<Name>[]>
>;

type Scalar<K> = K extends "uint" | "seq" | "time"
  ? bigint
  : K extends "ms"
    ? number
    : K extends "true"
      ? true
      : K extends "uints"
        ? readonly bigint[]
        : K extends "mentions"
          ? Readonly<Record<string, string>>
          : string;
type Table<T> = Forms<Extract<keyof T, string>>;
type FieldValue<T extends Table<T>, F> = F extends { readonly words: readonly (infer W)[] }
  ? W
  : F extends { readonly kind: infer K extends keyof T; readonly exactly: number }
    ? readonly FormValue<T, K>[]
    : F extends { readonly kind: infer K extends keyof T }
      ? FormValue<T, K>
      : F extends { readonly kind: infer K }
        ? Scalar<K>
        : never;
type MayBeAbsent<F> = F extends
  | { readonly optional: true }
  | { readonly when: string }
  | { readonly unless: string }
  | { readonly absentWith: readonly unknown[] }
  ? true
  : false;
type FieldOf<T, N extends keyof T> = T[N] extends readonly (infer F)[] ? F : never;
type NameOf<F> = F extends { readonly name: infer S extends string } ? S : never;

/** The value of form `N` of table `T`, as its decoder gives it and its encoder takes it. Every
 *  field of `T` is of a field kind or names a form of `T`. */
export type FormValue<T extends Table<T>, N extends keyof T> = {
  readonly [F in FieldOf<T, N> as MayBeAbsent<F> extends true ? never : NameOf<F>]: FieldValue<
    T,
    F
  >;
} & {
  readonly [F in FieldOf<T, N> as MayBeAbsent<F> extends true ? NameOf<F> : never]?: FieldValue<
    T,
    F
  >;
};

/** The most bytes of a uint64 and of an int64 time as decimal text. */
export const UINT_TEXT_MAX_BYTES = SEQUENCE_MAX.toString().length;
export const TIME_TEXT_MAX_BYTES = INT64_MAX.toString().length;
const SEQ_MAX = BigInt(JSON_SEQUENCE_MAX);
const SEQ_TEXT_MAX_BYTES = String(JSON_SEQUENCE_MAX).length;

function formOf(forms: Forms, name: string): readonly FormField[] {
  const fields = forms[name];
  if (fields === undefined) throw new Error(`${name} is no form of its table`);
  return fields;
}

function wordsOf(field: FormField): readonly string[] {
  if (field.words === undefined) throw new Error(`${field.name} names no words`);
  return field.words;
}

function maxOf(field: FormField): number {
  if (field.max === undefined) throw new Error(`${field.name} names no bound`);
  return field.max;
}

function uintText(text: string, max: bigint): boolean {
  const n = parseSequence(text);
  return n !== undefined && n <= max;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function mentionsText(mentions: Readonly<Record<string, string>>): string {
  const sessions = Object.keys(mentions).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return `{${sessions.map((s) => `${JSON.stringify(s)}:${JSON.stringify(mentions[s])}`).join(",")}}`;
}

type Sources = WeakMap<object, NativeJsonSource>;

function namesAMemberTwice(value: unknown, sources: Sources): boolean {
  if (Array.isArray(value)) return value.some((item) => namesAMemberTwice(item, sources));
  if (!isObject(value)) return false;
  return (
    sources.get(value)?.doubled === true ||
    Object.values(value).some((item) => namesAMemberTwice(item, sources))
  );
}

function standing(
  field: FormField,
  out: Readonly<Record<string, unknown>>,
  reader: RecordReader
): { readonly allowed: boolean; readonly required: boolean } {
  const gate = field.when === undefined ? 1n : out[field.when];
  const open = typeof gate === "bigint" && gate > 0n;
  const blocked =
    (field.unless !== undefined && field.unless in out) ||
    (field.absentWith !== undefined && reader.value(field.absentWith[0]) === field.absentWith[1]);
  const loose = field.optionalWith !== undefined && field.optionalWith in out;
  return {
    allowed: (open || field.kept === true) && !blocked,
    required: open && !blocked && !loose && field.optional !== true,
  };
}

function readValue(
  forms: Forms,
  field: FormField,
  reader: RecordReader,
  sources: Sources
): unknown {
  const { name } = field;
  switch (field.kind) {
    case "uint":
      return BigInt(reader.matching(name, (t) => uintText(t, SEQUENCE_MAX), "uint64 decimal text"));
    case "seq":
      return BigInt(
        reader.matching(name, (t) => uintText(t, SEQ_MAX), "decimal text up to 2^53 − 1")
      );
    case "time":
      return BigInt(reader.matching(name, (t) => uintText(t, INT64_MAX), "an int64 decimal time"));
    case "ms":
      return reader.integer(name);
    case "store":
      return reader.matching(name, isStoreIdentity, "a store identity");
    case "stream":
      return reader.streamIdentity(name);
    case "id":
      return reader.matching(name, isRandomId, "a random id");
    case "prior_id":
      return reader.matching(name, (t) => t === "" || isRandomId(t), "a random id or empty");
    case "digest":
      return reader.matching(name, isDigestHex, "a digest");
    case "text":
      return reader.text(name, maxOf(field), true);
    case "list": {
      const value = reader.value(name);
      const text = isObject(value) ? sources.get(value)?.text : undefined;
      if (text === undefined) reader.fail(`${name} is not a JSON object`);
      if (utf8Bytes(text) > maxOf(field)) reader.fail(`${name} exceeds ${maxOf(field)} bytes`);
      return text;
    }
    case "word":
      return reader.oneOf(name, wordsOf(field));
    case "true":
      if (reader.value(name) !== true) reader.fail(`${name} must be true when present`);
      return true;
    case "uints": {
      const items = reader.array(name);
      if (
        items.length > maxOf(field) ||
        items.some((item) => typeof item !== "string" || !uintText(item, SEQUENCE_MAX))
      )
        reader.fail(`${name} is not at most ${maxOf(field)} uint64 decimal texts`);
      return items.map((item) => BigInt(item as string));
    }
    case "mentions": {
      const value = reader.value(name);
      if (!isObject(value)) reader.fail(`${name} is not an object`);
      const out: Record<string, string> = Object.create(null);
      for (const [session, text] of Object.entries(value)) {
        if (!isNativeSessionId(session) || typeof text !== "string" || !isWellFormedText(text))
          reader.fail(`${name} has an invalid session or key`);
        out[session] = text;
      }
      if (utf8Bytes(mentionsText(out)) > maxOf(field))
        reader.fail(`${name} exceeds its encoded byte limit`);
      return out;
    }
    case "subject":
      return reader.matching(name, isOriginSubject, "a subject");
    case "project":
      return reader.matching(name, isOriginProject, "a project key or empty");
    case "project_key":
      return reader.matching(name, (t) => PROJECT_KEY_PATTERN.test(t), "a project key");
    case "envelope": {
      const text = reader.string(name);
      if (!isWellFormedText(text)) reader.fail(`${name} has no UTF-8 encoding`);
      if (utf8Bytes(JSON.stringify(text)) > maxOf(field))
        reader.fail(`${name} exceeds its encoded byte limit`);
      return text;
    }
    default: {
      if (field.exactly === undefined)
        return readForm(forms, field.kind, reader.object(name), sources);
      const items = reader.array(name);
      if (items.length !== field.exactly) reader.fail(`${name} is not ${field.exactly} values`);
      return items.map((item, i) =>
        readForm(forms, field.kind, RecordReader.of(`${reader.what} ${name} ${i}`, item), sources)
      );
    }
  }
}

function readForm(
  forms: Forms,
  name: string,
  reader: RecordReader,
  sources: Sources
): Record<string, unknown> {
  const fields = formOf(forms, name);
  const always = fields.filter(
    (field) =>
      !field.optional &&
      field.when === undefined &&
      field.unless === undefined &&
      field.absentWith === undefined
  );
  reader.keys(
    always.map((field) => field.name),
    fields.filter((field) => !always.includes(field)).map((field) => field.name)
  );
  const out: Record<string, unknown> = {};
  for (const field of fields) {
    const { allowed, required } = standing(field, out, reader);
    if (required) reader.required([field.name]);
    if (!reader.has(field.name)) continue;
    if (!allowed) reader.fail(`${field.name} is not held here`);
    const value = readValue(forms, field, reader, sources);
    const positive =
      field.positive || (field.optionalWith !== undefined && field.optionalWith in out);
    if (positive && value === 0n) reader.fail(`${field.name} is 0`);
    if (field.zeroUnless !== undefined && out[field.zeroUnless] === "" && value !== 0n)
      reader.fail(`${field.name} is not 0 while ${field.zeroUnless} is empty`);
    out[field.name] = value;
  }
  return out;
}

function writeValue(forms: Forms, field: FormField, value: unknown): string {
  switch (field.kind) {
    case "uint":
    case "seq":
    case "time":
      if (typeof value !== "bigint") throw new TypeError(`${field.name} is not a bigint`);
      return JSON.stringify(value.toString());
    case "list":
      if (
        typeof value !== "string" ||
        !value.startsWith("{") ||
        !value.endsWith("}") ||
        !isObject(readNativeJson(value))
      )
        throw new TypeError(`${field.name} is not one JSON object`);
      return value;
    case "uints":
      if (!Array.isArray(value) || value.some((item) => typeof item !== "bigint"))
        throw new TypeError(`${field.name} is not a list of bigints`);
      return `[${value.map((item: bigint) => JSON.stringify(item.toString())).join(",")}]`;
    case "mentions":
      if (!isObject(value)) throw new TypeError(`${field.name} is not an object`);
      return mentionsText(value as Record<string, string>);
    case "true":
    case "ms":
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "text":
    case "word":
    case "subject":
    case "project":
    case "project_key":
    case "envelope":
      return JSON.stringify(value);
    default:
      if (field.exactly === undefined) return writeForm(forms, field.kind, value);
      if (!Array.isArray(value)) throw new TypeError(`${field.name} is not a list`);
      return `[${value.map((item) => writeForm(forms, field.kind, item)).join(",")}]`;
  }
}

function writeForm(forms: Forms, name: string, value: unknown): string {
  if (!isObject(value)) throw new TypeError(`${name} is not an object`);
  const members: string[] = [];
  for (const field of formOf(forms, name)) {
    const item = value[field.name];
    if (item !== undefined)
      members.push(`${JSON.stringify(field.name)}:${writeValue(forms, field, item)}`);
  }
  return `{${members.join(",")}}`;
}

const quoted = (bytes: number) => bytes + 2;

/** The most bytes of the text of a field whose kind writes it as a JSON string that escapes
 *  nothing. */
export function plainTextMaxBytes(field: FormField): number {
  switch (field.kind) {
    case "uint":
      return UINT_TEXT_MAX_BYTES;
    case "seq":
      return SEQ_TEXT_MAX_BYTES;
    case "time":
      return TIME_TEXT_MAX_BYTES;
    case "store":
      return STORE_IDENTITY_MAX_BYTES;
    case "stream":
      return STREAM_ID_MAX_BYTES;
    case "id":
    case "prior_id":
      return RANDOM_ID_HEX_LENGTH;
    case "digest":
      return DIGEST_HEX_LENGTH;
    case "word":
      return Math.max(...wordsOf(field).map((word) => word.length));
    case "project":
    case "project_key":
      return PROJECT_KEY_MAX_BYTES;
    default:
      throw new Error(`${field.name} of kind ${field.kind} is not plain text`);
  }
}

function valueMaxBytes(forms: Forms, field: FormField): number {
  switch (field.kind) {
    case "uint":
    case "seq":
    case "time":
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "word":
    case "project":
    case "project_key":
      return quoted(plainTextMaxBytes(field));
    case "ms":
      return String(JSON_SEQUENCE_MAX).length;
    case "text":
      return quoted(2 * maxOf(field));
    case "list":
    case "mentions":
    case "envelope":
      return maxOf(field);
    case "true":
      return "true".length;
    case "uints":
      return 2 + maxOf(field) * quoted(UINT_TEXT_MAX_BYTES) + Math.max(0, maxOf(field) - 1);
    case "subject":
      return quoted(2 * SUBJECT_MAX_BYTES);
    default: {
      const one = formMaxBytes(forms, field.kind);
      return field.exactly === undefined ? one : 2 + field.exactly * one + field.exactly - 1;
    }
  }
}

/** The most bytes an encoding of form `name` holds, every field at its bound. A field that `unless`
 *  names stands apart from the field that it excludes, and a field with `absentWith` apart from
 *  its word, so the largest of those encodings counts. */
export function formMaxBytes(forms: Forms, name: string): number {
  const fields = formOf(forms, name);
  type Variant = {
    readonly drop: ReadonlySet<string>;
    readonly without: ReadonlyMap<string, string>;
  };
  let variants: Variant[] = [{ drop: new Set(), without: new Map() }];
  for (const flag of new Set(
    fields.flatMap((field) => (field.unless === undefined ? [] : [field.unless]))
  )) {
    const excluded = fields.filter((field) => field.unless === flag).map((field) => field.name);
    variants = variants.flatMap(({ drop, without }) => [
      { drop: new Set([...drop, flag]), without },
      { drop: new Set([...drop, ...excluded]), without },
    ]);
  }
  for (const field of fields) {
    if (field.absentWith === undefined) continue;
    const [words, word] = field.absentWith;
    variants = variants.flatMap(({ drop, without }) => [
      { drop: new Set([...drop, field.name]), without },
      { drop, without: new Map([...without, [words, word]]) },
    ]);
  }
  return Math.max(
    ...variants.map(({ drop, without }) => {
      const members = fields
        .filter((field) => !drop.has(field.name))
        .map((field) => {
          const word = without.get(field.name);
          const counted =
            word === undefined
              ? field
              : { ...field, words: wordsOf(field).filter((w) => w !== word) };
          return quoted(field.name.length) + 1 + valueMaxBytes(forms, counted);
        });
      return 2 + members.reduce((sum, bytes) => sum + bytes, 0) + members.length - 1;
    })
  );
}

/** Reads `value`, an object that holds the fields of form `name` already parsed, and refuses what
 *  the form does not hold. */
export function readFormObject<T>(forms: Forms, name: string, what: string, value: object): T {
  return readForm(forms, name, RecordReader.of(what, value), new WeakMap()) as T;
}

/** Reads form `name` from `body`, and refuses an object of it that names a member twice. */
export function decodeForm<T>(
  forms: Forms,
  name: string,
  body: string | Uint8Array,
  maxBytes: number
): T {
  const sources: Sources = new WeakMap();
  const value = readBody(name, body, maxBytes, sources);
  if (namesAMemberTwice(value, sources)) throw new Error(`${name}: a member is named twice`);
  return readForm(forms, name, RecordReader.of(name, value), sources) as T;
}

/** Encodes value in the one text that decodeForm reads back to it, and refuses what it refuses. */
export function encodeForm(forms: Forms, name: string, value: unknown, maxBytes: number): string {
  const text = writeForm(forms, name, value);
  decodeForm(forms, name, text, maxBytes);
  return text;
}
