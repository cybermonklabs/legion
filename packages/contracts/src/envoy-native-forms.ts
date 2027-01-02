import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  INT64_MAX,
  isOriginProject,
  isOriginSubject,
  JSON_SEQUENCE_MAX,
  PROJECT_KEY_MAX_BYTES,
  parseSequence,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import { RecordReader, readBody } from "./envoy-native-record-reader";
import {
  isWord,
  SESSION_STORE_ID_MAX_BYTES,
  SESSION_WORD_MAX_BYTES,
  storeId,
  word,
} from "./envoy-native-session-call";
import { ENVOY_NATIVE_SESSION_ID_MAX_BYTES, isNativeSessionId } from "./envoy-native-subjects";
import {
  CHECKSUM_HEX_LENGTH,
  DIGEST_HEX_LENGTH,
  isChecksum,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  type NativeJsonSource,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
} from "./envoy-native-text";
import { checkProjectKeys } from "./envoy-native-token";
import { SUBJECT_MAX_BYTES } from "./subject";

export type FieldKind =
  | "uint"
  | "time"
  | "int"
  | "store"
  | "stream"
  | "id"
  | "prior_id"
  | "digest"
  | "checksum"
  | "text"
  | "session"
  | "list"
  | "word"
  | "true"
  | "uints"
  | "mentions"
  | "subject"
  | "project"
  | "project_key"
  | "project_keys"
  | "protected_projects"
  | "envelope";

export interface FormField<Name extends string = string> {
  readonly name: string;
  readonly go: string;
  readonly kind: FieldKind | Name;
  readonly doc: string;
  readonly optional?: true;
  readonly when?: string;
  readonly beside?: string;
  readonly unless?: string | readonly string[];
  readonly kept?: true;
  readonly optionalWith?: string;
  readonly notAbove?: string;
  readonly absentWith?: readonly [field: string, ...words: string[]];
  readonly onlyWith?: readonly [field: string, word: string];
  readonly zero?: string;
  readonly words?: readonly string[];
  readonly openWords?: string;
  readonly readOptional?: string;
  readonly wordPrefix?: string;
  readonly max?: number;
  readonly exactly?: number;
  readonly many?: "some" | "any";
}

export type Forms<Name extends string = string> = Readonly<
  Record<Name, readonly FormField<Name>[]>
>;

type Scalar<K> = K extends "uint" | "time"
  ? bigint
  : K extends "int"
    ? number
    : K extends "true"
      ? true
      : K extends "uints"
        ? readonly bigint[]
        : K extends "mentions"
          ? Readonly<Record<string, string>>
          : K extends "project_keys" | "protected_projects"
            ? readonly string[]
            : string;
type Table<T> = Forms<Extract<keyof T, string>>;
type FieldValue<T extends Table<T>, F> = F extends { readonly many: string }
  ? readonly ItemValue<T, F>[]
  : ItemValue<T, F>;
type ItemValue<T extends Table<T>, F> = F extends { readonly openWords: string }
  ? string
  : F extends { readonly words: readonly (infer W)[] }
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
  | { readonly beside: string }
  | { readonly unless: string | readonly string[] }
  | { readonly absentWith: readonly unknown[] }
  | { readonly onlyWith: readonly unknown[] }
  | { readonly readOptional: string }
  ? true
  : false;
type FieldOf<T, N extends keyof T> = T[N] extends readonly (infer F)[] ? F : never;
type NameOf<F> = F extends { readonly name: infer S extends string } ? S : never;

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

const SEQ_MAX = BigInt(JSON_SEQUENCE_MAX);

/** @internal The least and the most that a number field holds. */
export interface NumberRange {
  readonly least: bigint;
  readonly most: bigint;
}

/** @internal The range of a number field: 1 to 2^53 − 1 for `uint` and the items of `uints`, 1 to
 *  its `max` or 2^53 − 1 for `int`, and 1 to the int64 bound for `time`. `forms.go` holds Go's upper
 *  ends, but for an `int`'s. A field's `zero` cites the part of the contract that lets it hold 0.
 *  Undefined for a field of no number kind. */
export function numberRange(field: FormField): NumberRange | undefined {
  const least = field.zero === undefined ? 1n : 0n;
  switch (field.kind) {
    case "uint":
    case "uints":
      return { least, most: SEQ_MAX };
    case "int":
      return { least, most: field.max === undefined ? SEQ_MAX : BigInt(field.max) };
    case "time":
      return { least, most: INT64_MAX };
    default:
      return undefined;
  }
}

type BesideWords = readonly [word: FormField, holding: readonly string[]];

/** @internal Where a field of a form stands, which TypeScript's engine reads by the presence of
 *  the fields it names and the Go generator by their zero values. `gate` is the field of `when`,
 *  `beside` the field with which alone this one stands, `unless` and `optionalWith` the fields they
 *  name, `notAbove` the number that bounds this one, `absentWith` the word field and the words
 *  beside which the field is refused, and `onlyWith` the word field and the word beside which alone
 *  it stands. */
export interface Standing {
  readonly field: FormField;
  readonly always: boolean;
  readonly gate: FormField | undefined;
  readonly beside: FormField | undefined;
  readonly unless: readonly FormField[];
  readonly optionalWith: FormField | undefined;
  readonly notAbove: FormField | undefined;
  readonly absentWith: BesideWords | undefined;
  readonly onlyWith: BesideWords | undefined;
}

function formOf(forms: Forms, name: string): readonly FormField[] {
  const fields = forms[name];
  if (fields === undefined) throw new Error(`${name} is no form of its table`);
  return fields;
}

/** @internal Whether a field stands in every value of its form: Go holds a nested form that does
 *  by value, and one that may be absent by pointer. */
export function standsAlways(field: FormField): boolean {
  return (
    !field.optional &&
    field.when === undefined &&
    field.beside === undefined &&
    field.unless === undefined &&
    field.absentWith === undefined &&
    field.onlyWith === undefined &&
    field.readOptional === undefined
  );
}

function takesZero(forms: Forms, field: FormField): boolean {
  if (field.many !== undefined) return field.many === "any";
  if (field.kind in forms) return field.exactly !== undefined;
  switch (field.kind) {
    case "uint":
    case "time":
    case "int":
      return field.zero !== undefined;
    case "uints":
    case "mentions":
    case "prior_id":
    case "project":
    case "protected_projects":
    case "envelope":
      return true;
    default:
      return false;
  }
}

/** @internal The beginning of the entry of a list of protecting projects that asks for projects of
 *  the receiver's login. */
export const LOGIN_PROJECTS_PREFIX = "login:";

function readProtectedProjects(reader: RecordReader, name: string, max: number): readonly string[] {
  const entries = reader.array(name);
  const login = entries.at(-1);
  if (typeof login !== "string" || !login.startsWith(LOGIN_PROJECTS_PREFIX))
    return checkProjectKeys(reader, name, entries, max);
  const named = login.slice(LOGIN_PROJECTS_PREFIX.length);
  const keys = named === "" ? [] : checkProjectKeys(reader, name, named.split(","), max);
  return [...checkProjectKeys(reader, name, entries.slice(0, -1), max - keys.length), login];
}

const STANDINGS = new WeakMap<Forms, Map<string, readonly Standing[]>>();

/** @internal How each field of form `name` stands. It throws for a table that the two readings
 *  would split: a field that may stand without having to must take no zero value, a field that
 *  `beside`, `unless` or `optionalWith` names must be one that may be absent and takes no zero
 *  value, `when` must name a `uint`, `notAbove` must join two `uint`s of which the named one always
 *  stands, `zero` must stand on a number kind, and `readOptional` on one nested form that has no
 *  other reason to be absent. */
export function standingsOf(forms: Forms, name: string): readonly Standing[] {
  let byName = STANDINGS.get(forms);
  if (byName === undefined) {
    byName = new Map();
    STANDINGS.set(forms, byName);
  }
  let standings = byName.get(name);
  if (standings === undefined) {
    standings = readStandings(forms, name);
    byName.set(name, standings);
  }
  return standings;
}

function readStandings(forms: Forms, name: string): readonly Standing[] {
  const fields = formOf(forms, name);
  const refuse = (field: FormField, why: string): never => {
    throw new Error(`${name}.${field.name} ${why}`);
  };
  const earlier = (field: FormField, other: string): FormField => {
    const index = fields.findIndex((candidate) => candidate.name === other);
    if (index < 0 || index >= fields.indexOf(field))
      refuse(field, `names ${other}, which does not stand before it`);
    return fields[index] as FormField;
  };
  const flag = (field: FormField, other: string): FormField => {
    const named = earlier(field, other);
    if (standsAlways(named) || takesZero(forms, named))
      refuse(field, `names ${other}, whose presence its zero value does not show`);
    return named;
  };
  const besideWords = (
    field: FormField,
    [by, ...holding]: readonly [string, ...string[]]
  ): BesideWords => {
    const word = fields.find((candidate) => candidate.name === by);
    if (word?.kind !== "word" || holding.some((held) => !word.words?.includes(held)))
      return refuse(
        field,
        `stands by ${by} ${holding.join(", ")}, which is no word of a word field`
      );
    return [word, holding];
  };
  return fields.map((field) => {
    if (field.zero !== undefined && numberRange(field) === undefined)
      refuse(field, "allows 0 on a kind that has no lower bound to lift");
    const gate = field.when === undefined ? undefined : earlier(field, field.when);
    if (gate !== undefined && gate.kind !== "uint")
      refuse(field, `stands by ${gate.name}, which is no uint`);
    if (field.openWords !== undefined && (field.kind !== "word" || !wordsOf(field).every(isWord)))
      refuse(field, "reads open words but is no word field whose words are open words");
    const { readOptional, ...rest } = field;
    if (
      readOptional !== undefined &&
      (!(field.kind in forms) || field.exactly !== undefined || !standsAlways(rest))
    )
      refuse(field, "is read as not known but is no nested form that every value holds");
    const notAbove = field.notAbove === undefined ? undefined : earlier(field, field.notAbove);
    if (
      notAbove !== undefined &&
      !(field.kind === "uint" && notAbove.kind === "uint" && standsAlways(notAbove))
    )
      refuse(field, `is bounded by ${notAbove.name}, but not both are uints that it can compare`);
    const optionalWith =
      field.optionalWith === undefined ? undefined : flag(field, field.optionalWith);
    const free = field.optional === true || field.kept === true || optionalWith !== undefined;
    if (free && takesZero(forms, field))
      refuse(
        field,
        "may stand without having to and takes its zero value, which Go reads as absent"
      );
    return {
      field,
      always: standsAlways(field),
      gate,
      beside: field.beside === undefined ? undefined : flag(field, field.beside),
      unless: unlessOf(field).map((other) => flag(field, other)),
      optionalWith,
      notAbove,
      absentWith: field.absentWith && besideWords(field, field.absentWith),
      onlyWith: field.onlyWith && besideWords(field, field.onlyWith),
    };
  });
}

function unlessOf({ unless = [] }: FormField): readonly string[] {
  return typeof unless === "string" ? [unless] : unless;
}

function wordsOf(field: FormField): readonly string[] {
  if (field.words === undefined) throw new Error(`${field.name} names no words`);
  return field.words;
}

function maxOf(field: FormField): number {
  if (field.max === undefined) throw new Error(`${field.name} names no bound`);
  return field.max;
}

function rangeOf(field: FormField): NumberRange {
  const range = numberRange(field);
  if (range === undefined) throw new Error(`${field.name} is no number`);
  return range;
}

function inRange(text: string, range: NumberRange): boolean {
  const n = parseSequence(text);
  return n !== undefined && n >= range.least && n <= range.most;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function mentionsText(mentions: Readonly<Record<string, string>>): string {
  const sessions = Object.keys(mentions).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return `{${sessions.map((s) => `${JSON.stringify(s)}:${JSON.stringify(mentions[s])}`).join(",")}}`;
}

type Sources = WeakMap<object, NativeJsonSource>;

function namesAMemberTwice(
  value: unknown,
  sources: Sources,
  apart: readonly string[] = []
): boolean {
  if (Array.isArray(value)) return value.some((item) => namesAMemberTwice(item, sources));
  if (!isObject(value)) return false;
  return (
    sources.get(value)?.doubled === true ||
    Object.entries(value).some(
      ([name, item]) => !apart.includes(name) && namesAMemberTwice(item, sources)
    )
  );
}

function readValue(
  forms: Forms,
  field: FormField,
  reader: RecordReader,
  sources: Sources
): unknown {
  const { name, many, ...one } = field;
  if (many !== undefined) {
    const items = reader.array(name);
    if (many === "some" && items.length === 0) reader.fail(`${name} is empty`);
    return items.map((item) =>
      readValue(forms, { name, ...one }, RecordReader.of(reader.what, { [name]: item }), sources)
    );
  }
  switch (field.kind) {
    case "uint":
    case "time": {
      const range = rangeOf(field);
      return BigInt(
        reader.matching(
          name,
          (t) => inRange(t, range),
          `decimal text from ${range.least} to ${range.most}`
        )
      );
    }
    case "int": {
      const range = rangeOf(field);
      return reader.integer(name, Number(range.most), Number(range.least));
    }
    case "store":
      return storeId(reader, name);
    case "stream":
      return reader.streamIdentity(name);
    case "id":
      return reader.matching(name, isRandomId, "a random id");
    case "prior_id":
      return reader.matching(name, (t) => t === "" || isRandomId(t), "a random id or empty");
    case "digest":
      return reader.matching(name, isDigestHex, "a digest");
    case "checksum":
      return reader.matching(name, isChecksum, "a checksum");
    case "text":
      return reader.text(name, maxOf(field), true);
    case "session":
      return reader.matching(name, isNativeSessionId, "a session id of the native path");
    case "list": {
      const value = reader.value(name);
      const text = isObject(value) ? sources.get(value)?.text : undefined;
      if (text === undefined) reader.fail(`${name} is not a JSON object`);
      if (utf8Bytes(text) > maxOf(field)) reader.fail(`${name} exceeds ${maxOf(field)} bytes`);
      return text;
    }
    case "word":
      return field.openWords === undefined
        ? reader.oneOf(name, wordsOf(field))
        : word(reader, name);
    case "true":
      if (reader.value(name) !== true) reader.fail(`${name} must be true when present`);
      return true;
    case "uints": {
      const range = rangeOf(field);
      const items = reader.array(name);
      if (
        items.length > maxOf(field) ||
        items.some((item) => typeof item !== "string" || !inRange(item, range))
      )
        reader.fail(
          `${name} is not at most ${maxOf(field)} decimal texts from ${range.least} to ${range.most}`
        );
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
    case "project_keys": {
      const keys = checkProjectKeys(reader, name, reader.array(name), maxOf(field));
      return keys.length > 0 ? keys : reader.fail(`${name} is empty`);
    }
    case "protected_projects":
      return readProtectedProjects(reader, name, maxOf(field));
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

function readKnown(
  forms: Forms,
  field: FormField,
  reader: RecordReader,
  sources: Sources
): unknown {
  if (!reader.has(field.name) || namesAMemberTwice(reader.value(field.name), sources))
    return undefined;
  try {
    return readValue(forms, field, reader, sources);
  } catch {
    return undefined;
  }
}

function readForm(
  forms: Forms,
  name: string,
  reader: RecordReader,
  sources: Sources
): Record<string, unknown> {
  const standings = standingsOf(forms, name);
  reader.keys(
    standings.filter((s) => s.always).map((s) => s.field.name),
    standings.filter((s) => !s.always).map((s) => s.field.name)
  );
  const out: Record<string, unknown> = {};
  for (const s of standings) {
    const { field, absentWith, onlyWith } = s;
    if (field.readOptional !== undefined) {
      const known = readKnown(forms, field, reader, sources);
      if (known !== undefined) out[field.name] = known;
      continue;
    }
    const gate = s.gate === undefined ? 1n : out[s.gate.name];
    const open =
      typeof gate === "bigint" && gate > 0n && (s.beside === undefined || s.beside.name in out);
    const blocked =
      s.unless.some((other) => other.name in out) ||
      (absentWith !== undefined && holds(reader, absentWith)) ||
      (onlyWith !== undefined && !holds(reader, onlyWith));
    const loose = s.optionalWith !== undefined && s.optionalWith.name in out;
    if (open && !blocked && !loose && field.optional !== true) reader.required([field.name]);
    if (!reader.has(field.name)) continue;
    if (!(open || field.kept === true) || blocked) reader.fail(`${field.name} is not held here`);
    const value = readValue(forms, field, reader, sources);
    if (s.notAbove !== undefined && (value as bigint) > (out[s.notAbove.name] as bigint))
      reader.fail(`${field.name} is above ${s.notAbove.name}`);
    out[field.name] = value;
  }
  return out;
}

function holds(reader: RecordReader, [word, holding]: BesideWords): boolean {
  const value = reader.value(word.name);
  return holding.some((held) => held === value);
}

/** @internal The word that a writer may write in `field`, whose reader can take others. */
export function listedWord(field: FormField, value: unknown): string {
  if (typeof value !== "string" || !wordsOf(field).includes(value))
    throw new TypeError(`${field.name} ${JSON.stringify(value)} is no word of its list`);
  return value;
}

function writeValue(forms: Forms, field: FormField, value: unknown): string {
  const { many, ...one } = field;
  if (many !== undefined) {
    if (!Array.isArray(value)) throw new TypeError(`${field.name} is not a list`);
    return `[${value.map((item) => writeValue(forms, one, item)).join(",")}]`;
  }
  switch (field.kind) {
    case "uint":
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
    case "project_keys":
    case "protected_projects":
      if (!Array.isArray(value)) throw new TypeError(`${field.name} is not a list`);
      return JSON.stringify(value);
    case "word":
      return JSON.stringify(listedWord(field, value));
    case "true":
    case "int":
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "checksum":
    case "text":
    case "session":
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
  const fields = formOf(forms, name);
  for (const [member, item] of Object.entries(value))
    if (item !== undefined && !fields.some((field) => field.name === member))
      throw new TypeError(`${name} holds no field ${member}`);
  const members: string[] = [];
  for (const field of fields) {
    const item = value[field.name];
    if (item !== undefined)
      members.push(`${JSON.stringify(field.name)}:${writeValue(forms, field, item)}`);
  }
  return `{${members.join(",")}}`;
}

const quoted = (bytes: number) => bytes + 2;

/** @internal The most bytes of a field's plain text, as its reader takes it. */
export function plainTextMaxBytes(field: FormField): number {
  switch (field.kind) {
    case "subject":
      return SUBJECT_MAX_BYTES;
    case "uint":
    case "time":
      return rangeOf(field).most.toString().length;
    case "store":
      return SESSION_STORE_ID_MAX_BYTES;
    case "stream":
      return STREAM_ID_MAX_BYTES;
    case "id":
    case "prior_id":
      return RANDOM_ID_HEX_LENGTH;
    case "digest":
      return DIGEST_HEX_LENGTH;
    case "checksum":
      return CHECKSUM_HEX_LENGTH;
    case "session":
      return ENVOY_NATIVE_SESSION_ID_MAX_BYTES;
    case "word":
      return field.openWords === undefined
        ? Math.max(...wordsOf(field).map((word) => word.length))
        : SESSION_WORD_MAX_BYTES;
    case "project":
    case "project_key":
      return PROJECT_KEY_MAX_BYTES;
    default:
      throw new Error(`${field.name} of kind ${field.kind} is not plain text`);
  }
}

function textListMaxBytes(items: number, textBytes: number): number {
  return 2 + items * quoted(textBytes) + Math.max(0, items - 1);
}

function valueMaxBytes(forms: Forms, field: FormField): number {
  if (field.many !== undefined) throw new Error(`${field.name} lists any number of values`);
  switch (field.kind) {
    case "uint":
    case "time":
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "checksum":
    case "session":
    case "word":
    case "project":
    case "project_key":
      return quoted(plainTextMaxBytes(field));
    case "int":
      return rangeOf(field).most.toString().length;
    case "text":
      return quoted(2 * maxOf(field));
    case "list":
    case "mentions":
    case "envelope":
      return maxOf(field);
    case "true":
      return "true".length;
    case "uints":
      return textListMaxBytes(maxOf(field), rangeOf(field).most.toString().length);
    case "project_keys":
      return textListMaxBytes(maxOf(field), PROJECT_KEY_MAX_BYTES);
    case "protected_projects":
      return (
        textListMaxBytes(maxOf(field), PROJECT_KEY_MAX_BYTES) +
        ",".length +
        quoted(LOGIN_PROJECTS_PREFIX.length)
      );
    case "subject":
      return quoted(2 * SUBJECT_MAX_BYTES);
    default: {
      const one = formMaxBytes(forms, field.kind);
      return field.exactly === undefined ? one : 2 + field.exactly * one + field.exactly - 1;
    }
  }
}

export function formMaxBytes(forms: Forms, name: string): number {
  const fields = formOf(forms, name);
  type Variant = {
    readonly drop: ReadonlySet<string>;
    readonly held: ReadonlyMap<string, FormField>;
  };
  let variants: Variant[] = [{ drop: new Set(), held: new Map() }];
  for (const flag of new Set(fields.flatMap(unlessOf))) {
    const excluded = fields
      .filter((field) => unlessOf(field).includes(flag))
      .map((field) => field.name);
    variants = variants.flatMap(({ drop, held }) => [
      { drop: new Set([...drop, flag]), held },
      { drop: new Set([...drop, ...excluded]), held },
    ]);
  }
  for (const words of fields) {
    const absent = fields.filter((field) => field.absentWith?.[0] === words.name);
    const only = fields.filter((field) => field.onlyWith?.[0] === words.name);
    if (absent.length + only.length === 0) continue;
    const { openWords, ...listed } = words;
    const beside = (word: string | undefined): readonly string[] =>
      [
        ...absent.filter(
          (field) => word !== undefined && field.absentWith?.slice(1).includes(word)
        ),
        ...only.filter((field) => field.onlyWith?.[1] !== word),
      ].map((field) => field.name);
    variants = variants.flatMap(({ drop, held }) => [
      ...wordsOf(words).map((word) => ({
        drop: new Set([...drop, ...beside(word)]),
        held: new Map([...held, [words.name, { ...listed, words: [word] }]]),
      })),
      ...(openWords === undefined
        ? []
        : [{ drop: new Set([...drop, ...beside(undefined)]), held }]),
    ]);
  }
  return Math.max(
    ...variants.map(({ drop, held }) => {
      const members = fields
        .filter((field) => !drop.has(field.name) && !drop.has(field.beside ?? ""))
        .map(
          (field) =>
            quoted(field.name.length) + 1 + valueMaxBytes(forms, held.get(field.name) ?? field)
        );
      return 2 + members.reduce((sum, bytes) => sum + bytes, 0) + members.length - 1;
    })
  );
}

export function readFormObject<T>(forms: Forms, name: string, what: string, value: object): T {
  return readForm(forms, name, RecordReader.of(what, value), new WeakMap()) as T;
}

export function decodeForm<T>(
  forms: Forms,
  name: string,
  body: string | Uint8Array,
  maxBytes?: number
): T {
  const sources: Sources = new WeakMap();
  const value = readBody(name, body, maxBytes, sources);
  const known = formOf(forms, name).filter((field) => field.readOptional !== undefined);
  if (
    namesAMemberTwice(
      value,
      sources,
      known.map((field) => field.name)
    )
  )
    throw new Error(`${name}: a member is named twice`);
  return readForm(forms, name, RecordReader.of(name, value), sources) as T;
}

export function encodeForm(forms: Forms, name: string, value: unknown, maxBytes?: number): string {
  const text = writeForm(forms, name, value);
  const back = decodeForm<Record<string, unknown>>(forms, name, text, maxBytes);
  for (const field of formOf(forms, name))
    if (field.readOptional !== undefined && !(field.name in back))
      throw new TypeError(`${name}: ${field.name} is missing or malformed`);
  return text;
}
