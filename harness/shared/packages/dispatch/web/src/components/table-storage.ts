import type { ColumnOrderState, ColumnSizingState, VisibilityState } from "@tanstack/react-table";

export interface TableLayout {
  sizing: ColumnSizingState;
  order: ColumnOrderState;
  visibility: VisibilityState;
}

export interface StoredColumns {
  readonly ids: readonly string[];
  readonly hiddenByDefault?: Readonly<VisibilityState>;
  readonly pins?: { readonly wide: { readonly columns: readonly string[] } };
}

export function readStore(key: string): Record<string, unknown> {
  try {
    const stored: unknown = JSON.parse(localStorage.getItem(key) ?? "{}");
    return stored !== null && typeof stored === "object" && !Array.isArray(stored)
      ? (stored as Record<string, unknown>)
      : {};
  } catch {
    return {};
  }
}

export function writeStore(key: string, fields: Record<string, unknown>): void {
  try {
    localStorage.setItem(key, JSON.stringify({ ...readStore(key), ...fields }));
  } catch {}
}

export function readLayout(
  key: string,
  { hiddenByDefault, ids, pins }: StoredColumns
): TableLayout {
  const saved = readStore(key);
  const asRecord = (value: unknown): Record<string, unknown> =>
    value !== null && typeof value === "object" && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : {};
  const sizing: ColumnSizingState = Object.fromEntries(
    Object.entries(asRecord(saved.sizing)).flatMap(([id, size]): [string, number][] =>
      ids.includes(id) &&
      typeof size === "number" &&
      Number.isFinite(size) &&
      size >= 36 &&
      size <= 2000
        ? [[id, size]]
        : []
    )
  );
  const order = Array.isArray(saved.order)
    ? [
        ...new Set(
          saved.order.filter(
            (id: unknown): id is string => typeof id === "string" && ids.includes(id)
          )
        ),
      ]
    : [];
  const visibility: VisibilityState = Object.fromEntries(
    Object.entries(asRecord(saved.visibility)).flatMap(([id, visible]): [string, boolean][] =>
      ids.includes(id) && !pins?.wide.columns.includes(id) && typeof visible === "boolean"
        ? [[id, visible]]
        : []
    )
  );
  return { sizing, order, visibility: { ...hiddenByDefault, ...visibility } };
}

export function writeLayout(key: string, { sizing, order, visibility }: TableLayout): void {
  writeStore(key, { sizing, order, visibility });
}
