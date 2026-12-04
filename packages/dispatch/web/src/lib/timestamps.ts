/**
 * The server writes every time as RFC 3339 through Go's `time.RFC3339Nano`, which drops trailing
 * fractional zeros, so its timestamps are not fixed-width and do not sort as text: `…00.12Z` is the
 * earlier time and sorts after `…00.123456Z`. Its times also carry microseconds, which `Date.parse`
 * drops. So a timestamp is compared as its whole second, parsed, and then its fraction, digit by
 * digit.
 */
const RFC3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/;

interface Instant {
  /** The digits after the decimal point, as written; empty for a whole second. */
  readonly fraction: string;
  /** The whole second, in epoch milliseconds. */
  readonly second: number;
}

/** The most values `parsed` holds before it is emptied. One page holds a few thousand distinct
 *  timestamps, so a map this full belongs to a long-running tab whose older values are not read
 *  again; emptying it bounds the memory without an eviction order to keep. */
const PARSED_LIMIT = 50_000;

/** Every value `parseInstant` has answered, `null` for one that does not parse. A stored
 *  `Instant` is shared by every caller, so its fields are read-only. */
const parsed = new Map<string, Instant | null>();

function readInstant(value: string): Instant | null {
  const match = RFC3339.exec(value);
  if (match === null) return null;
  const second = Date.parse(`${match[1]}${match[3]}`);
  return Number.isNaN(second) ? null : { fraction: match[2] ?? "", second };
}

/** Parsing is kept per value because `compareTimestamps` parses both arguments on every call, so
 *  a sort of n items parses about 2 n log n times: on a cold load of the issue page's Spec view
 *  (1,200 results, 600 comments, 135 asks, processor slowed four times) those parses were 420 ms
 *  of the first frame's long task, against 132 ms on `main`. */
function parseInstant(value: string): Instant | null {
  const kept = parsed.get(value);
  if (kept !== undefined) return kept;
  const read = readInstant(value);
  if (parsed.size >= PARSED_LIMIT) parsed.clear();
  parsed.set(value, read);
  return read;
}

function instant(value: string): Instant {
  const read = parseInstant(value);
  if (read === null) {
    throw new Error(`not an RFC 3339 timestamp: ${JSON.stringify(value)}`);
  }
  return read;
}

/** Whether `compareTimestamps` accepts `value`. A caller ordering times it did not write, such as
 *  the broker's `requested_at` relayed verbatim, asks first and leaves a refused value out. */
export function isTimestamp(value: string): boolean {
  return parseInstant(value) !== null;
}

/**
 * Orders two timestamps by the instants they name: negative when `left` is earlier, positive when
 * it is later, and zero for one instant however it is written. It accepts the form the server's
 * `time.RFC3339Nano` writes and throws on anything else, since an order built around such a value
 * would be a guess. A value must match the hand-written `RFC3339` pattern above, and `Date.parse`
 * must then read its whole second. So `2023-01-01`, which `Date.parse` reads, throws, as do a
 * lowercase `t` or `z` and the leap second `23:59:60`, both of which RFC 3339 allows, while an
 * impossible date such as `2026-02-30T00:00:00Z` passes both checks and is ordered as 2 March.
 */
export function compareTimestamps(left: string, right: string): number {
  const a = instant(left);
  const b = instant(right);
  if (a.second !== b.second) {
    return a.second - b.second;
  }
  // Padded to one width, the fractions are digit strings whose text order is their numeric order.
  const width = Math.max(a.fraction.length, b.fraction.length);
  const leftFraction = a.fraction.padEnd(width, "0");
  const rightFraction = b.fraction.padEnd(width, "0");
  if (leftFraction === rightFraction) {
    return 0;
  }
  return leftFraction < rightFraction ? -1 : 1;
}

/** Orders two times newest first, to the microsecond the server writes (`compareTimestamps`),
 *  which `Date.parse` would cut to the millisecond and so tie. A time that cannot be read
 *  (`isTimestamp`) is the oldest possible, so one with no readable time never outranks one that
 *  has one, two such tie, and no time throws. */
export function newestTimeFirst(first: string, second: string): number {
  const firstRead = isTimestamp(first);
  const secondRead = isTimestamp(second);
  if (firstRead && secondRead) return compareTimestamps(second, first);
  return Number(secondRead) - Number(firstRead);
}
