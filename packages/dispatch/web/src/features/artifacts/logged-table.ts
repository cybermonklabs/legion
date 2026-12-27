import { tableColumns } from "./delimited";

export function loggedTable(value: unknown, pad = true): { header: string[]; rows: string[][] } | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return undefined;
  const columns = Reflect.get(value, "columns");
  const data = Reflect.get(value, "data");
  if (
    !Array.isArray(columns) ||
    !columns.every((column) => typeof column === "string" || typeof column === "number") ||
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
      else {
        const encoded = JSON.stringify(cell);
        if (encoded === undefined) return undefined;
        row.push(encoded);
      }
    }
    rows.push(row);
  }
  return tableColumns(columns.map(String), rows, pad);
}
