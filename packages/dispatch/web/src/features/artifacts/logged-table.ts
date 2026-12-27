import { tableColumns } from "./delimited";

const JSON_TOKENS = /"[^"\\]*(?:\\[\s\S][^"\\]*)*"([ \t\r\n]*:)?|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/g;

class JsonNumber {
  constructor(readonly source: string) {}
}

function compactJson(value: unknown): string {
  if (value instanceof JsonNumber) return value.source;
  if (Array.isArray(value)) return `[${value.map(compactJson).join(",")}]`;
  if (value !== null && typeof value === "object") {
    return `{${Object.entries(value)
      .map(([key, entry]) => `${JSON.stringify(key)}:${compactJson(entry)}`)
      .join(",")}}`;
  }
  return JSON.stringify(value);
}

/** Preserve numeric tokens before parsing so this also works without reviver source support. */
export function loggedTable(text: string, pad = true): { header: string[]; rows: string[][] } | undefined {
  JSON.parse(text);
  const tagged = text.replace(JSON_TOKENS, (token: string, keySuffix?: string) => {
    if (token[0] !== '"') return `"n${token}"`;
    return keySuffix === undefined ? `"s${token.slice(1)}` : token;
  });
  const value: unknown = JSON.parse(tagged, (_key, entry: unknown) => {
    if (typeof entry !== "string") return entry;
    const source = entry.slice(1);
    return entry[0] === "n" ? new JsonNumber(source) : source;
  });
  if (value === null || typeof value !== "object" || Array.isArray(value)) return undefined;
  const columns = Reflect.get(value, "columns");
  const data = Reflect.get(value, "data");
  if (
    !Array.isArray(columns) ||
    !columns.every((column) => typeof column === "string" || column instanceof JsonNumber) ||
    !Array.isArray(data) ||
    !data.every(Array.isArray)
  ) {
    return undefined;
  }
  const rows: string[][] = [];
  for (const values of data) {
    const row: string[] = [];
    for (const cell of values) {
      if (cell === null) row.push("");
      else if (typeof cell === "string") row.push(cell);
      else row.push(compactJson(cell));
    }
    rows.push(row);
  }
  return tableColumns(columns.map((column) => column instanceof JsonNumber ? column.source : column), rows, pad);
}
