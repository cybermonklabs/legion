/** The value comparison: a builder's answer for one inventory entry against the real server's
 *  answer to the entry's request; the summary of a value test run; and the before-and-after field
 *  diff that the table of writes' named reads and the row check count.
 *
 *  Pure: the value test (`values.ts`) hands it what the server answered, and the unit test hands
 *  it answers captured from the real server. */
import type { StubHttpAnswer } from "./answer";
import type { AnswerComparison } from "./types";

/** What the real server answered: its status, its `Content-Type` header, and its body's bytes as
 *  they came (none for a 204). */
export interface ServerAnswer {
  readonly status: number;
  readonly contentType: string | null;
  readonly body: Uint8Array;
}

/** The comparisons an inventory entry names; an entry is one. */
export interface ComparedFields {
  readonly compare: readonly AnswerComparison[];
  readonly minted: readonly string[];
}

/** One way a builder's answer and the server's differ. `pointer` is the JSON pointer of the field,
 *  or one of `status`, `content-type`, `bytes` and `body` for what is not a field. */
export interface ValueDifference {
  /** `<METHOD> <route template>` of the builder's answer. */
  readonly route: string;
  readonly pointer: string;
  readonly expected: string;
  readonly got: string;
}

/** Stands for a field that is not there, which no JSON value is. */
const ABSENT: unique symbol = Symbol("absent");
type Found = unknown | typeof ABSENT;

/** Resolves an RFC 6901 JSON pointer; `""` is the whole value. */
export function resolveJsonPointer(
  root: unknown,
  pointer: string
): { readonly found: true; readonly value: unknown } | { readonly found: false } {
  if (pointer === "") return { found: true, value: root };
  if (!pointer.startsWith("/")) return { found: false };
  let current: unknown = root;
  for (const raw of pointer.slice(1).split("/")) {
    const part = raw.replaceAll("~1", "/").replaceAll("~0", "~");
    if (Array.isArray(current)) {
      if (!/^(0|[1-9][0-9]*)$/.test(part)) return { found: false };
      const index = Number(part);
      if (index >= current.length) return { found: false };
      current = current[index];
    } else if (current !== null && typeof current === "object" && Object.hasOwn(current, part)) {
      current = (current as Record<string, unknown>)[part];
    } else {
      return { found: false };
    }
  }
  return { found: true, value: current };
}

function at(root: unknown, pointer: string): Found {
  const found = resolveJsonPointer(root, pointer);
  return found.found ? found.value : ABSENT;
}

function pointerStep(key: string): string {
  return `/${key.replaceAll("~", "~0").replaceAll("/", "~1")}`;
}

/** The JSON type of a value, or `absent`. */
export function jsonType(value: Found): string {
  if (value === ABSENT) return "absent";
  if (value === null) return "null";
  if (Array.isArray(value)) return "array";
  return typeof value;
}

const RENDERED_LENGTH = 200;

/** A value as a difference prints it: its JSON, cut at 200 characters, or `absent`. */
export function renderValue(value: Found): string {
  if (value === ABSENT) return "absent";
  const json = JSON.stringify(value) ?? String(value);
  return json.length > RENDERED_LENGTH
    ? `${json.slice(0, RENDERED_LENGTH)}… (${json.length} characters)`
    : json;
}

/** The deepest field at which two JSON values first differ, reading `expected`'s keys in order and
 *  then the keys only `got` has; `undefined` when they are equal. A pointer in `skip` (a minted
 *  field, compared by its type alone) is not read. */
function firstDifference(
  expected: Found,
  got: Found,
  pointer: string,
  skip: ReadonlySet<string>
): readonly [string, Found, Found] | undefined {
  if (skip.has(pointer)) return undefined;
  if (jsonType(expected) === "object" && jsonType(got) === "object") {
    // jsonType names "object" only for a JSON object: not null, not an array, not ABSENT.
    const wanted = expected as Readonly<Record<string, unknown>>;
    const found = got as Readonly<Record<string, unknown>>;
    const keys = [
      ...Object.keys(wanted),
      ...Object.keys(found).filter((key) => !Object.hasOwn(wanted, key)),
    ];
    for (const key of keys) {
      const difference = firstDifference(
        Object.hasOwn(wanted, key) ? wanted[key] : ABSENT,
        Object.hasOwn(found, key) ? found[key] : ABSENT,
        `${pointer}${pointerStep(key)}`,
        skip
      );
      if (difference !== undefined) return difference;
    }
    return undefined;
  }
  if (Array.isArray(expected) && Array.isArray(got)) {
    for (let index = 0; index < Math.max(expected.length, got.length); index += 1) {
      const difference = firstDifference(
        index < expected.length ? expected[index] : ABSENT,
        index < got.length ? got[index] : ABSENT,
        `${pointer}/${index}`,
        skip
      );
      if (difference !== undefined) return difference;
    }
    return undefined;
  }
  return expected === got ? undefined : [pointer, expected, got];
}

/** A body's bytes read as JSON: none (no bytes at all), the parsed value, or text that is not
 *  JSON. */
export type ParsedBody =
  | { readonly kind: "none" }
  | { readonly kind: "json"; readonly value: unknown }
  | { readonly kind: "invalid"; readonly text: string };

export function parseBody(bytes: Uint8Array): ParsedBody {
  if (bytes.length === 0) return { kind: "none" };
  const text = new TextDecoder().decode(bytes);
  try {
    return { kind: "json", value: JSON.parse(text) as unknown };
  } catch {
    return { kind: "invalid", text };
  }
}

function describeBytes(bytes: Uint8Array): string {
  const text = new TextDecoder().decode(bytes.slice(0, 40));
  return `${bytes.length} bytes: ${JSON.stringify(text)}${bytes.length > 40 ? "…" : ""}`;
}

function mediaType(contentType: string | null): string {
  return (contentType ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
}

function presence(value: Found): string {
  if (value === ABSENT) return "absent";
  return value === null ? "null" : "present";
}

function lengthOf(value: Found): string {
  return Array.isArray(value) ? `length ${value.length}` : jsonType(value);
}

/** Compares a builder's answer with the server's answer to the same request: the status
 *  first, and where it agrees, each comparison the entry names and each minted field by its JSON
 *  type. A `value` comparison does not read the minted fields under it. Each difference names the
 *  route and the field, with both values; none means the two agree on all the entry compares. */
export function compareAnswer(
  answer: StubHttpAnswer,
  fields: ComparedFields,
  server: ServerAnswer
): ValueDifference[] {
  const route = `${answer.method} ${answer.route}`;
  const differences: ValueDifference[] = [];
  const differ = (pointer: string, expected: string, got: string): void => {
    differences.push({ route, pointer, expected, got });
  };
  // An answer of another status is another shape, so its fields would only repeat this.
  if (answer.status !== server.status) {
    differ("status", String(answer.status), String(server.status));
    return differences;
  }
  const misfit = (comparison: AnswerComparison): void => {
    const pointer = "pointer" in comparison ? comparison.pointer : comparison.kind;
    differ(pointer, `an answer a ${comparison.kind} comparison reads`, `a ${answer.format} answer`);
  };

  if (answer.format === "bytes") {
    for (const comparison of fields.compare) {
      if (comparison.kind !== "bytes") {
        misfit(comparison);
        continue;
      }
      if (mediaType(answer.contentType) !== mediaType(server.contentType)) {
        differ("content-type", answer.contentType, server.contentType ?? "none");
      }
      const expected = answer.bytes;
      const got = server.body;
      if (expected.length !== got.length) {
        differ("bytes", `${expected.length} bytes`, `${got.length} bytes`);
      } else {
        const index = expected.findIndex((byte, i) => byte !== got[i]);
        if (index !== -1) {
          const hex = (byte: number | undefined) =>
            `0x${(byte ?? 0).toString(16).padStart(2, "0")}`;
          differ(
            "bytes",
            `${expected.length} bytes, byte ${index} ${hex(expected[index])}`,
            `${got.length} bytes, byte ${index} ${hex(got[index])}`
          );
        }
      }
    }
    return differences;
  }

  if (answer.format === "empty") {
    for (const comparison of fields.compare) {
      if (comparison.kind !== "empty") {
        misfit(comparison);
      } else if (server.body.length > 0) {
        differ("body", "no body", describeBytes(server.body));
      }
    }
    return differences;
  }

  const parsed = parseBody(server.body);
  if (parsed.kind === "invalid") {
    differ("body", "a JSON body", `not JSON, ${describeBytes(server.body)}`);
    return differences;
  }
  const body: Found = parsed.kind === "json" ? parsed.value : ABSENT;
  compareJsonInto(route, answer.body, fields, body, server.body, differences, misfit);
  return differences;
}

/** Compares two parsed JSON values under `fields` (`compare` and `minted`), used by `live`
 *  (frames array) and `doc` (decoded ProseMirror JSON) entries in `values.ts`. */
export function compareJsonValue(
  route: string,
  expectedBody: unknown,
  fields: ComparedFields,
  gotBody: unknown
): ValueDifference[] {
  const differences: ValueDifference[] = [];
  const misfit = (comparison: AnswerComparison): void => {
    const pointer = "pointer" in comparison ? comparison.pointer : comparison.kind;
    differences.push({
      route,
      pointer,
      expected: `an answer a ${comparison.kind} comparison reads`,
      got: "a json answer",
    });
  };
  compareJsonInto(route, expectedBody, fields, gotBody, undefined, differences, misfit);
  return differences;
}

function compareJsonInto(
  route: string,
  expectedBody: unknown,
  fields: ComparedFields,
  body: Found,
  rawBytes: Uint8Array | undefined,
  differences: ValueDifference[],
  misfit: (comparison: AnswerComparison) => void
): void {
  const differ = (pointer: string, expected: string, got: string): void => {
    differences.push({ route, pointer, expected, got });
  };
  const minted = new Set(fields.minted);
  for (const comparison of fields.compare) {
    if (comparison.kind === "bytes" || comparison.kind === "empty") {
      if (comparison.kind === "empty" && body === ABSENT) continue;
      if (comparison.kind === "empty" && rawBytes !== undefined) {
        differ("body", "no body", describeBytes(rawBytes));
      } else {
        misfit(comparison);
      }
      continue;
    }
    const { pointer } = comparison;
    const expected = at(expectedBody, pointer);
    if (body === ABSENT) {
      differ(pointer, renderValue(expected), "no body");
      continue;
    }
    const got = at(body, pointer);
    if (expected === ABSENT && got === ABSENT) {
      differ(pointer, "a field to compare", "absent in both answers");
      continue;
    }
    switch (comparison.kind) {
      case "value": {
        const difference = firstDifference(expected, got, pointer, minted);
        if (difference !== undefined) {
          const [where, wanted, found] = difference;
          differ(where, renderValue(wanted), renderValue(found));
        }
        break;
      }
      case "length":
        if (lengthOf(expected) !== lengthOf(got))
          differ(pointer, lengthOf(expected), lengthOf(got));
        break;
      case "present":
        if (presence(expected) !== "present" || presence(got) !== "present") {
          differ(
            pointer,
            "present",
            presence(expected) === "present"
              ? presence(got)
              : `builder value is ${presence(expected)}`
          );
        }
        break;
      case "type":
        if (jsonType(expected) !== jsonType(got))
          differ(pointer, jsonType(expected), jsonType(got));
        break;
    }
  }
  if (body !== ABSENT) {
    for (const pointer of fields.minted) {
      const expected = jsonType(at(expectedBody, pointer));
      const got = jsonType(at(body, pointer));
      if (expected !== got) differ(pointer, expected, got);
    }
  }
}

/** The value test's line for an entry that agrees. */
export function passLine(id: string, kind: string, answer: StubHttpAnswer): string {
  return `PASS ${id} ${kind} ${answer.method} ${answer.route} ${answer.status}`;
}

/** The value test's line for one difference. */
export function failLine(id: string, kind: string, difference: ValueDifference): string {
  return `FAIL ${id} ${kind} ${difference.route} ${difference.pointer}: expected ${difference.expected} got ${difference.got}`;
}

export interface RunSummary {
  /** False when the run missed an id of the inventory, ran one it does not hold, or the inventory
   *  holds none. */
  readonly ok: boolean;
  /** The lines that end the run; the last is `ran <k> of <n> inventory entries`. */
  readonly lines: readonly string[];
}

/** The end of a value test run (row C8 of `e2e/__tests__/stub-values-compare.test.ts`): the ids it
 *  ran against the ids of the inventory, each one it missed and each one the inventory does not
 *  hold, then `ran <k> of <n> inventory entries`; an inventory of 0 entries proves nothing, so it
 *  prints UNKNOWN and fails. */
export function summariseRun(ran: Iterable<string>, inventoryIds: Iterable<string>): RunSummary {
  const inventory = new Set(inventoryIds);
  const run = new Set(ran);
  const lines: string[] = [];
  if (inventory.size === 0) {
    lines.push("UNKNOWN: e2e/stub/answers/inventory.ts holds 0 entries, so this run compared none");
  }
  const missed = [...inventory].filter((id) => !run.has(id));
  const extra = [...run].filter((id) => !inventory.has(id));
  for (const id of missed) lines.push(`NOT RUN ${id}: an inventory entry this run did not compare`);
  for (const id of extra)
    lines.push(`NOT IN INVENTORY ${id}: run, and not in e2e/stub/answers/inventory.ts`);
  const ranOfInventory = [...run].filter((id) => inventory.has(id)).length;
  lines.push(`ran ${ranOfInventory} of ${inventory.size} inventory entries`);
  return { ok: inventory.size > 0 && missed.length === 0 && extra.length === 0, lines };
}

/** One read of a GET on the real server, as the before-and-after field count reads it: its status
 *  and its parsed JSON body (`undefined` for no body). */
export interface ObservedRead {
  readonly status: number;
  readonly body: unknown;
}

/** The server's answer as the before-and-after field diff reads it. A body that is not JSON is read
 *  as its text. */
export function observedRead(server: ServerAnswer): ObservedRead {
  const parsed = parseBody(server.body);
  return {
    status: server.status,
    body:
      parsed.kind === "json" ? parsed.value : parsed.kind === "invalid" ? parsed.text : undefined,
  };
}

/** Every field of a read: `status`, each container's kind, and each leaf by JSON pointer.
 *  Container contents and object-key ordering do not affect the container's own value. */
function fieldsOf(read: ObservedRead, varies: readonly string[]): Map<string, string> {
  const fields = new Map<string, string>([["status", String(read.status)]]);
  const walk = (value: unknown, pointer: string): void => {
    if (varies.includes(pointer)) return;
    if (Array.isArray(value)) {
      fields.set(pointer, "array");
      for (const [index, item] of value.entries()) walk(item, `${pointer}/${index}`);
    } else if (value !== null && typeof value === "object") {
      fields.set(pointer, "object");
      for (const [key, item] of Object.entries(value as object)) {
        walk(item, `${pointer}${pointerStep(key)}`);
      }
    } else {
      fields.set(pointer, value === undefined ? "no body" : JSON.stringify(value));
    }
  };
  walk(read.body, "");
  return fields;
}

export interface FieldChanges {
  /** The fields that differ between the read after the write and the reads before it. */
  readonly changed: readonly string[];
  /** The fields that differ between the two reads before the write, and so are not counted. */
  readonly volatile: readonly string[];
}

/** The count of a read's changed fields before and after a write: fields under `varies` are not
 *  counted.
 *  A field that differs between the two reads before the write is volatile and not counted
 *  (an `as_of` time). Every other field counts, a minted one included.
 *  A field one read has and another lacks differs. */
export function fieldChanges(
  before: readonly [ObservedRead, ObservedRead],
  after: ObservedRead,
  varies: readonly string[] = []
): FieldChanges {
  const [first, second] = [fieldsOf(before[0], varies), fieldsOf(before[1], varies)];
  const last = fieldsOf(after, varies);
  const changed: string[] = [];
  const volatile: string[] = [];
  for (const field of new Set([...first.keys(), ...second.keys(), ...last.keys()])) {
    if (first.get(field) !== second.get(field)) {
      volatile.push(field);
    } else if (first.get(field) !== last.get(field)) {
      changed.push(field);
    }
  }
  return { changed, volatile };
}
