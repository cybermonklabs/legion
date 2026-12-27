export function cloudLogFields(line: string): Readonly<Record<string, unknown>> | undefined {
  const fields = jsonObject(line);
  return typeof fields?.severity === "string" && typeof fields.message === "string"
    ? fields
    : undefined;
}

export function jsonLogFields(line: string): Readonly<Record<string, unknown>> | undefined {
  return logFields(line);
}

export function logFields(line: string): Readonly<Record<string, unknown>> | undefined {
  if (line.startsWith("{")) {
    const fields = jsonObject(line);
    if (fields === undefined) return undefined;
    return typeof fields.severity === "string" && typeof fields.message === "string"
      ? fields
      : slogFields(fields);
  }
  if (!SLOG_TEXT_LINE.test(line)) return undefined;
  const fields: Record<string, string> = Object.create(null);
  for (const [, key, value] of line.matchAll(SLOG_TEXT_FIELD)) {
    if (key === undefined || value === undefined) continue;
    if (Object.hasOwn(fields, key)) return undefined;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  return slogFields(fields);
}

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

function slogFields(
  fields: Readonly<Record<string, unknown>>
): Readonly<Record<string, unknown>> | undefined {
  const { level, msg, ...rest } = fields;
  if (typeof level !== "string" || typeof msg !== "string") return undefined;
  return { ...rest, message: msg, severity: level === "WARN" ? "WARNING" : level };
}

export function wholeNumber(value: unknown): number | undefined {
  const number = typeof value === "string" && /^\d+$/u.test(value) ? Number(value) : value;
  return typeof number === "number" && Number.isSafeInteger(number) && number >= 0
    ? number
    : undefined;
}

function goQuoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value.slice(1, -1);
  }
}
