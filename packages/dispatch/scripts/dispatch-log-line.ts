/** The one reader of the lines a Dispatch server writes to stderr that this package's harness, its
 *  tools and its scripts share. It is a file of the scripts program (web/tsconfig.scripts.json),
 *  which the e2e program references, since a file of the scripts program can import none of e2e/.
 *  A line takes one of three forms: slog's text line (`time=… level=… msg="…" key=value`, a value
 *  with a space quoted as Go quotes it), slog's JSON object (`time`, `level`, `msg`, then each
 *  attribute) and the JSON object of packages/envoy/internal/logging's NewCloudHandler (`time`,
 *  `severity`, `message`, then each attribute). The server's default logger writes slog's text and
 *  its writers with handlers of their own write slog's JSON; a build that logs through
 *  NewCloudHandler writes the Cloud form. `jsonLogFields` and `logFields` take every form;
 *  `cloudLogFields` takes the Cloud form alone, for a caller that makes the entry Cloud Logging
 *  stores of a line. */

/** The members of `line`, one JSON object with a string `severity` and `message` (the Cloud
 *  form); undefined for any other line: a line of slog's forms, a JSON value that is no object or
 *  lacks either string, and a line still being written. */
export function cloudLogFields(line: string): Readonly<Record<string, unknown>> | undefined {
  const fields = jsonObject(line);
  return typeof fields?.severity === "string" && typeof fields.message === "string"
    ? fields
    : undefined;
}

/** The fields of a line of this tree's own server, as `logFields` reads them: the server writes
 *  slog's text and its writers with handlers of their own slog's JSON, so this reader takes every
 *  form. */
export function jsonLogFields(line: string): Readonly<Record<string, unknown>> | undefined {
  return logFields(line);
}

/** The fields of `line` in any form: a Cloud JSON line's members (`cloudLogFields`), or the fields
 *  of a line of slog's forms, a slog JSON object's members or the `key=value` fields of a text line
 *  that opens with `time=`, `level=` and `msg=`, each value a string, with its `msg` as `message`
 *  and its `level` as `severity`, named as Cloud Logging names it (slog's WARN is WARNING).
 *  Undefined for a line of no form, another program's line that holds a `key=value`, a text line
 *  with a field slog does not write or a key written twice, and a line of slog's forms without a
 *  string level or message among them. */
export function logFields(line: string): Readonly<Record<string, unknown>> | undefined {
  if (line.startsWith("{")) {
    const fields = jsonObject(line);
    if (fields === undefined) return undefined;
    return typeof fields.severity === "string" && typeof fields.message === "string"
      ? fields
      : slogFields(fields);
  }
  if (!SLOG_TEXT_LINE.test(line)) return undefined;
  // Go's dispatchlog.TextLine refuses a key written twice, so an attribute named msg cannot stand
  // in for the message; a null prototype keeps `__proto__` an ordinary key that this check sees.
  const fields: Record<string, string> = Object.create(null);
  for (const [, key, value] of line.matchAll(SLOG_TEXT_FIELD)) {
    if (key === undefined || value === undefined) continue;
    if (Object.hasOwn(fields, key)) return undefined;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  return slogFields(fields);
}

// Validate the whole line before collecting fields so a malformed quoted value cannot become a
// valid prefix and leave the rest unread.
const TEXT_VALUE = String.raw`(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?`;
const SLOG_TEXT_LINE = new RegExp(
  `^time=${TEXT_VALUE} level=${TEXT_VALUE} msg=${TEXT_VALUE}(?: [^ "=]+=${TEXT_VALUE})* ?$`
);
const SLOG_TEXT_FIELD = new RegExp(`(?:^| )([^ "=]+)=(${TEXT_VALUE})`, "g");

function jsonObject(line: string): Readonly<Record<string, unknown>> | undefined {
  if (!line.startsWith("{")) return undefined;
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return undefined;
  }
  return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
    ? (parsed as Record<string, unknown>)
    : undefined;
}

/** The fields of a line of slog's forms, with its `msg` as `message` and its `level` as
 *  `severity`. */
function slogFields(
  fields: Readonly<Record<string, unknown>>
): Readonly<Record<string, unknown>> | undefined {
  const { level, msg, ...rest } = fields;
  if (typeof level !== "string" || typeof msg !== "string") return undefined;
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
