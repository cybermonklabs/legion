export const ESCAPED = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Cs}]/gu;

const LINE_BREAK = /\r\n|[\n\r\v\f\u0085\u2028\u2029]/u;

const JSON_ESCAPED = /[\u007f-\u009f\p{Cf}\p{Zl}\p{Zp}]/gu;

const SHORT_ESCAPES: Readonly<Partial<Record<string, string>>> = {
  "\u0007": "\\a",
  "\b": "\\b",
  "\f": "\\f",
  "\n": "\\n",
  "\r": "\\r",
  "\t": "\\t",
  "\v": "\\v",
};

export function hex(value: number, digits: number): string {
  return value.toString(16).padStart(digits, "0");
}

function goEscape(character: string): string {
  const short = SHORT_ESCAPES[character];
  if (short !== undefined) return short;
  const point = character.codePointAt(0) ?? 0;
  if (point < 0x20 || point === 0x7f) return `\\x${hex(point, 2)}`;
  return point > 0xffff ? `\\U${hex(point, 8)}` : `\\u${hex(point, 4)}`;
}

export function printable(text: string): string {
  return text.replace(ESCAPED, goEscape).replaceAll("##[", "##\\x5b");
}

export function printableLine(text: string): string {
  return printable(text).replace(/^(\s*):(?=:)/u, "$1\\x3a");
}

export function printableLines(text: string): string[] {
  return text.split(LINE_BREAK).map((line) => line.split("\t").map(printable).join("\t"));
}

export function printableStrings<T>(value: T): T {
  if (typeof value === "string") return printable(value) as T;
  if (Array.isArray(value)) return value.map(printableStrings) as T;
  if (typeof value === "object" && value !== null) {
    return Object.fromEntries(
      Object.entries(value).map(([name, member]) => [name, printableStrings(member)])
    ) as T;
  }
  return value;
}

export function printableJson(json: string): string {
  return json.replace(JSON_ESCAPED, jsonEscape).replaceAll("##[", "##\\u005b");
}

export function visibleControls(text: string): string {
  return text.replace(/(?![\t\n]|\r\n)\p{Cc}/gu, jsonEscape);
}

export function jsonEscape(character: string): string {
  return Array.from(
    { length: character.length },
    (_, unit) => `\\u${hex(character.charCodeAt(unit), 4)}`
  ).join("");
}
