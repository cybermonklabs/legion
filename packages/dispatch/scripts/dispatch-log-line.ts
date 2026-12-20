/** The one reader of the lines a Dispatch server writes to stderr that this package's harness, its
 *  tools and its scripts share. It is a file of the scripts program (web/tsconfig.scripts.json),
 *  which the e2e program references, since a file of the scripts program can import none of e2e/.
 *  This tree's server writes each line as one JSON object of packages/envoy/internal/logging's
 *  NewCloudHandler (`time`, `severity`, `message`, then each attribute); an earlier build writes
 *  slog's text line (`time=… level=… msg="…" key=value`, a value with a space quoted as Go quotes
 *  it), as a two-process run's B does on a previous release (DISPATCH_E2E_BINARY_B), a pinned build
 *  a drawing row compares with does, and every earlier build did in production's log. A
 *  reader of this tree's own server alone reads the JSON form (`jsonLogFields`); one that can read
 *  another build's lines reads both (`logFields`). */

/** The members of `line`, one JSON object with a string `severity` and `message`, as
 *  scripts/e2e/lib/dispatch-log-line.ts's `dispatchJsonLogLine` takes it; undefined for any other
 *  line: a text line, a JSON value that is no object or lacks either string, and a line still
 *  being written. */
export function jsonLogFields(line: string): Readonly<Record<string, unknown>> | undefined {
  if (!line.startsWith("{")) return undefined;
  let fields: unknown;
  try {
    fields = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof fields !== "object" || fields === null || Array.isArray(fields)) return undefined;
  const { severity, message } = fields as Record<string, unknown>;
  return typeof severity === "string" && typeof message === "string"
    ? (fields as Record<string, unknown>)
    : undefined;
}

/** The fields of `line` in either form: a JSON line's members (`jsonLogFields`), or a text line's
 *  `key=value` fields, each value a string, with its `msg` as `message` and its `level` as
 *  `severity`, named as Cloud Logging names it (slog's WARN is WARNING). Undefined for a line of
 *  neither form, a text line without a level or a message among them. */
export function logFields(line: string): Readonly<Record<string, unknown>> | undefined {
  if (line.startsWith("{")) return jsonLogFields(line);
  const fields: Record<string, string> = {};
  for (const [, key, value] of line.matchAll(/(?:^| )([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)/g)) {
    if (key === undefined || value === undefined) continue;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  const { level, msg, ...rest } = fields;
  if (level === undefined || msg === undefined) return undefined;
  return { ...rest, message: msg, severity: level === "WARN" ? "WARNING" : level };
}

/** The whole number a line's field holds, a JSON line's number or a text line's decimal digits, at
 *  most Number.MAX_SAFE_INTEGER; undefined for any other value, a negative or fractional number
 *  among them. */
export function wholeNumber(value: unknown): number | undefined {
  const number = typeof value === "string" && /^\d+$/u.test(value) ? Number(value) : value;
  return typeof number === "number" && Number.isSafeInteger(number) && number >= 0
    ? number
    : undefined;
}

/** A value slog quoted as Go quotes it, unquoted; one with an escape JSON lacks keeps its text. */
function goQuoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value.slice(1, -1);
  }
}
