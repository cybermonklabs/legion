import { printableJson } from "../runner-log";

/** `text` as a JSON string that holds no line break and no character that changes how the rest of
 *  its line reads: JSON's own escapes, and the `\u` escape of each character `printableJson`
 *  escapes, which JSON leaves as it is (DEL and the C1 controls, U+0085 NEXT LINE among them; each
 *  format character, such as a bidi override or a zero-width joiner; and the line and paragraph
 *  separators), with the `[` of a `##[` as `\u005b`. It reads back as the same string. A command
 *  that prints one line per record writes through this each field another writer filled, so no
 *  value of one can end its line early, add a line nobody wrote, or show its line in another
 *  order: `dispatch plans` a retro's reason, and `dispatch steps` the id of the check a fix fixes. */
export function oneLineJson(text: string): string {
  return printableJson(JSON.stringify(text));
}

/** A typed block's attribute value on one line: a number as written; a string list as one-line
 *  JSON, read back from its text so a line feed between its elements or a legacy form never
 *  reaches the line (a list that does not read prints as one JSON string); and any other value as
 *  written unless it holds a quote, a backslash, a `##[` or a character `oneLineJson` escapes,
 *  when it prints as one JSON string. A value printed bare therefore never starts with a quote. */
export function attributeValueText(kind: string | undefined, value: string | number): string {
  if (typeof value === "number") return String(value);
  if (kind === "string[]") {
    const list = stringList(value);
    return list === undefined ? oneLineJson(value) : printableJson(JSON.stringify(list));
  }
  const quoted = oneLineJson(value);
  return quoted === `"${value}"` ? value : quoted;
}

function stringList(text: string): string[] | undefined {
  try {
    const parsed: unknown = JSON.parse(text);
    return Array.isArray(parsed) && parsed.every((item) => typeof item === "string")
      ? parsed
      : undefined;
  } catch {
    return undefined;
  }
}
