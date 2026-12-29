import { type ProblemCode, ProblemError } from "./problem";

/** An OpenAPI query parameter of a `/api/v2` route. */
type QueryParameter = {
  name: string;
  in: "query";
  required: boolean;
  description: string;
  schema: Record<string, unknown>;
  style?: "form";
  explode?: boolean;
};

/**
 * One field of a `/api/v2` route's query: the keys it reads, how it decodes them, and the
 * parameters the v2 document lists for them. A field of one key reads the key that its name in
 * the declaration gives; a field of several keys names its own.
 */
interface QueryField<T> {
  keys(name: string): readonly string[];
  decode(name: string, given: URLSearchParams): T;
  parameters(name: string): readonly QueryParameter[];
  /** The codes its refusals carry beyond `INVALID_QUERY`, which every v2 route answers. */
  codes?(): readonly ProblemCode[];
}

/** A route's query: each field under the name its decoded value takes. */
export type QueryDeclaration = Readonly<Record<string, QueryField<unknown>>>;
export type DecodedQuery<Q extends QueryDeclaration> = {
  readonly [K in keyof Q]: Q[K] extends QueryField<infer T> ? T : never;
};

const invalid = (detail: string) => new ProblemError("INVALID_QUERY", detail);

/** The one value of `key`, or undefined when the query leaves it out. */
function single(given: URLSearchParams, key: string): string | undefined {
  const values = given.getAll(key);
  if (values.length > 1)
    throw invalid(`${key} is given ${values.length} times; it takes one value`);
  return values[0];
}

const hourMs = 3_600_000;
const nsPerMs = 1_000_000n;
export const hourNs = BigInt(hourMs) * nsPerMs;
const longestWindowMs = 7 * 24 * hourMs;
const exampleTime = "2026-12-26T19:30:00Z";
// RFC 3339 §5.6's date-time: its grammar lets `T` and `Z` be lower case, and it has no other
// spelling, so a time outside this shape is refused before it is read (the architect, 29 December).
const rfc3339 =
  /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:[Zz]|([+-])(\d{2}):(\d{2}))$/;

/** The instant `raw` names, in epoch nanoseconds. */
function instant(key: string, raw: string): bigint {
  const notTime = () =>
    invalid(`${key} must be an RFC 3339 time with an offset (Z or ±hh:mm), such as ${exampleTime}`);
  const match = rfc3339.exec(raw);
  if (!match) throw notTime();
  const [year = 0, month = 0, day = 0, hour = 0, minute = 0, second = 0] = match
    .slice(1, 7)
    .map(Number);
  const [fraction = "", sign, offsetHours = "0", offsetMinutes = "0"] = match.slice(7);
  // Date.UTC reads a year below 100 as 19xx; setUTCFullYear takes it as given. A leap second would
  // roll the date into the next day, so the calendar is read with 59 in its place and the leap
  // second is refused after it: a malformed date keeps the ordinary reason (T5b, 29 December).
  const local = new Date(0);
  local.setUTCFullYear(year, month - 1, day);
  local.setUTCHours(hour, minute, Math.min(second, 59));
  const offset = Number(offsetHours) * 60 + Number(offsetMinutes);
  if (
    local.getUTCFullYear() !== year ||
    local.getUTCMonth() !== month - 1 ||
    local.getUTCDate() !== day ||
    hour > 23 ||
    minute > 59 ||
    Number(offsetHours) > 23 ||
    Number(offsetMinutes) > 59
  )
    throw notTime();
  // RFC 3339 writes a leap second as :60. No store row and no clock here can hold one.
  if (second > 59) throw invalid(`${key} is not a time: leap seconds are not supported`);
  if (/[^0]/.test(fraction.slice(9)))
    throw invalid(`${key} must name a whole nanosecond: a finer time cannot be served`);
  const at = local.getTime() - (sign === "-" ? -offset : offset) * 60_000;
  return BigInt(at) * nsPerMs + BigInt(fraction.slice(0, 9).padEnd(9, "0"));
}

export interface ExactWindow {
  /** The exact bounds, in epoch nanoseconds. Every edge decision uses these. */
  fromNs: bigint;
  toNs: bigint;
  /** The same bounds in whole milliseconds, rounded down: for reads that take no finer time. */
  from: number;
  to: number;
}

/**
 * Whether the store's hour row that starts at `hourMs` milliseconds overlaps the window. An hour
 * `[h, h + 1h)` counts when `h < to` and `h + 1h > from`, decided on the exact bounds: a bound
 * rounded to a millisecond first can drop an hour the reader asked for (the architect, 29
 * December).
 */
export function hourInWindow(hourStart: number, window: ExactWindow): boolean {
  const start = BigInt(hourStart) * nsPerMs;
  return start < window.toNs && start + hourNs > window.fromNs;
}

/**
 * A window under `<prefix>from` and `<prefix>to`, both required: the exact times the reader sends,
 * half-open, `from` before `to`, and 7 days or less (plan decision 7).
 */
export function exactWindow(prefix = ""): QueryField<ExactWindow> {
  const [fromKey, toKey] = [`${prefix}from`, `${prefix}to`];
  const bound = (given: URLSearchParams, key: string) => {
    const raw = single(given, key);
    if (raw === undefined)
      throw invalid(`${key} is required: give ${fromKey} and ${toKey}, each an RFC 3339 time`);
    return instant(key, raw);
  };
  return {
    keys: () => [fromKey, toKey],
    decode(_, given) {
      const [fromNs, toNs] = [bound(given, fromKey), bound(given, toKey)];
      if (fromNs >= toNs)
        throw invalid(
          `${fromKey} must be before ${toKey}: the window [${fromKey}, ${toKey}) is half-open`
        );
      if (toNs - fromNs > BigInt(longestWindowMs) * nsPerMs)
        throw invalid(
          `${toKey} must be at most 7 days after ${fromKey}: the window is 7 days or less`
        );
      return {
        fromNs,
        toNs,
        from: Number(fromNs / nsPerMs),
        to: Number(toNs / nsPerMs),
      };
    },
    parameters: () =>
      [
        [fromKey, "The window's start, included"],
        [toKey, "The window's end, excluded"],
      ].map(([name = "", what]) => ({
        name,
        in: "query",
        required: true,
        description: `${what}: an RFC 3339 time with an offset, to the millisecond, such as ${exampleTime}. The window [${fromKey}, ${toKey}) is 7 days or less.`,
        schema: { type: "string", format: "date-time" },
      })),
  };
}

const integerText = /^[+-]?\d+$/;

function integer(
  given: URLSearchParams,
  key: string,
  code: ProblemCode,
  least: number,
  most: number
) {
  const values = given.getAll(key);
  if (values.length === 0) return undefined;
  const [raw = ""] = values;
  const value = values.length === 1 && integerText.test(raw) ? Number(raw) : Number.NaN;
  if (!Number.isSafeInteger(value) || value < least || value > most)
    throw new ProblemError(code, `${key} must be one integer from ${least} to ${most}`);
  return value;
}

// Dispatch reads `offset` as a 64-bit integer; this server reads it as a JavaScript number, whose
// integers are exact only up to this bound, so the document publishes it as the maximum.
const mostOffset = Number.MAX_SAFE_INTEGER;

/**
 * The page of a list (INFRA-2946 R1.4) under `limit` and `offset`: `limit` from 1 to `most`,
 * `fallback` when absent, and `offset` from 0 to `mostOffset`, 0 when absent. Out of range, each
 * answers Dispatch's own code for it, `INVALID_LIMIT` or `INVALID_OFFSET`.
 */
export function listPage({ fallback = 50, most = 200 } = {}): QueryField<{
  limit: number;
  offset: number;
}> {
  if (![fallback, most].every(Number.isSafeInteger) || fallback < 1 || fallback > most)
    throw new Error(`A list page needs whole bounds 1 <= ${fallback} <= ${most}.`);
  return {
    keys: () => ["limit", "offset"],
    codes: () => ["INVALID_LIMIT", "INVALID_OFFSET"],
    decode: (_, given) => ({
      limit: integer(given, "limit", "INVALID_LIMIT", 1, most) ?? fallback,
      offset: integer(given, "offset", "INVALID_OFFSET", 0, mostOffset) ?? 0,
    }),
    parameters: () => [
      {
        name: "limit",
        in: "query",
        required: false,
        description: `The most items of the page, from 1 to ${most}; ${fallback} when absent.`,
        schema: { type: "integer", minimum: 1, maximum: most, default: fallback },
      },
      {
        name: "offset",
        in: "query",
        required: false,
        description: "How many items of the list come before the page; 0 when absent.",
        schema: { type: "integer", minimum: 0, maximum: mostOffset, default: 0 },
      },
    ],
  };
}

/**
 * Members of `members`: the key may repeat, and one value may hold several members split by
 * commas, as Dispatch's decoder reads `include`.
 */
export function enumList<const M extends string>(members: readonly M[]): QueryField<readonly M[]> {
  const isMember = (value: string): value is M => (members as readonly string[]).includes(value);
  return {
    keys: (name) => [name],
    decode(name, given) {
      const chosen: M[] = [];
      for (const value of given.getAll(name).flatMap((given) => given.split(","))) {
        if (!isMember(value))
          throw invalid(
            `${name} takes ${members.join(", ")}; ${JSON.stringify(value)} is none of them`
          );
        if (!chosen.includes(value)) chosen.push(value);
      }
      return chosen;
    },
    parameters: (name) => [
      {
        name,
        in: "query",
        required: false,
        description: `Any of ${members.join(", ")}; give the key once for each, or the members split by commas.`,
        schema: { type: "array", items: { type: "string", enum: [...members] } },
        style: "form",
        explode: true,
      },
    ],
  };
}

/** One string under the field's key; null when an optional key is absent. */
export function text(options?: {
  required?: false;
  description?: string;
}): QueryField<string | null>;
export function text(options: { required: true; description?: string }): QueryField<string>;
export function text({
  required = false,
  description = "A string.",
}: {
  required?: boolean;
  description?: string;
} = {}): QueryField<string | null> {
  return {
    keys: (name) => [name],
    decode(name, given) {
      const value = single(given, name);
      if (value === undefined && required) throw invalid(`${name} is required`);
      return value ?? null;
    },
    parameters: (name) => [
      { name, in: "query", required, description, schema: { type: "string" } },
    ],
  };
}

/** A route's query declaration, checked once: its parameters, its codes and its decoder. */
export type CompiledQuery<Q extends QueryDeclaration> = {
  parameters: readonly QueryParameter[];
  /** The codes the query's fields refuse with, beyond those every v2 route answers. */
  codes: readonly ProblemCode[];
  /**
   * Decodes the query string of a request (`URL.search`): refuses a query that Dispatch's decoder
   * cannot read, then a key the route does not read (INFRA-2946 R4), then decodes each field.
   */
  decode(search: string): DecodedQuery<Q>;
};

// Dispatch reads a query with Go's url.ParseQuery, which refuses a `;` separator, a `%` that
// starts no escape, and more than 10,000 pairs (counted as its `&` signs and one). URLSearchParams
// reads all three, so they are refused here first, with Dispatch's code.
const unreadableQuery = /;|%(?![0-9A-Fa-f]{2})/;
const mostPairs = 10_000;

export function compileQuery<Q extends QueryDeclaration>(
  declaration: Q,
  path: string
): CompiledQuery<Q> {
  const keys = new Set<string>();
  for (const [name, field] of Object.entries(declaration))
    for (const key of field.keys(name)) {
      if (keys.has(key)) throw new Error(`The route ${path} declares the query key ${key} twice.`);
      keys.add(key);
    }
  const declared = [...keys].sort();
  return {
    parameters: Object.entries(declaration).flatMap(([name, field]) => field.parameters(name)),
    codes: [...new Set(Object.values(declaration).flatMap((field) => field.codes?.() ?? []))],
    decode(search) {
      if (unreadableQuery.test(search))
        throw invalid(
          "the query cannot be read: separate its pairs with &, and write each % as %25"
        );
      if (search.split("&").length > mostPairs)
        throw invalid(`the query cannot be read: it has more than ${mostPairs} pairs`);
      const given = new URLSearchParams(search);
      for (const key of [...new Set(given.keys())].sort())
        if (!keys.has(key))
          throw new ProblemError(
            "QUERY_KEY_UNKNOWN",
            `this route does not declare the query key ${JSON.stringify(key)}; it declares ${declared.length > 0 ? declared.join(", ") : "no query key"}`,
            { members: { key, declared } }
          );
      // Object.fromEntries loses the key of each field; each value is its own field's decode.
      return Object.fromEntries(
        Object.entries(declaration).map(([name, field]) => [name, field.decode(name, given)])
      ) as DecodedQuery<Q>;
    },
  };
}
