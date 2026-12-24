import { z } from "zod";
import { type Page, pageSize, type Window, windowSchema } from "../shared/contract";
import { HttpError, type RouteContext } from "./http";
import type { ReadModel } from "./model";
import { readSelection, type SelectionRead, staleGeneration } from "./selection";

export const identifier = z.string().min(1);
export const cursorParameter = {
  name: "cursor",
  description:
    "The next cursor from the previous page. Repeat the same selection. Explicit bounds stay fixed; a rolling window keeps the bounds resolved on the first page.",
};

export function param(url: URL, name: string, schema: z.ZodType<string>, required: true): string;
export function param(
  url: URL,
  name: string,
  schema: z.ZodType<string>,
  required?: false
): string | undefined;
export function param(
  url: URL,
  name: string,
  schema: z.ZodType<string>,
  required = false
): string | undefined {
  const values = url.searchParams.getAll(name);
  if (values.length === 0 && !required) return undefined;
  const parsed = schema.safeParse(values[0]);
  if (values.length !== 1 || !parsed.success)
    throw new HttpError(400, "invalid_parameter", `Supply one valid ${name} value.`);
  return parsed.data;
}

function parseCursor<T>(url: URL, position: z.ZodType<T>) {
  const opaque = param(url, "cursor", identifier);
  if (opaque === undefined) return undefined;
  try {
    if (/^[A-Za-z0-9_-]+$/.test(opaque)) {
      const shape = z.tuple([identifier, identifier, position, windowSchema.optional()]);
      const parsed = shape.safeParse(JSON.parse(Buffer.from(opaque, "base64url").toString("utf8")));
      if (parsed.success) return parsed.data;
    }
  } catch {
    // Invalid JSON and invalid cursor fields have the same client remedy.
  }
  throw new HttpError(400, "invalid_cursor", "Use the cursor from the previous page.");
}

type PageRead<T> = {
  read: SelectionRead;
  after: T | null;
  page<Row, Output>(rows: Row[], key: (row: Row) => T, map: (row: Row) => Output): Page<Output>;
};

export function readPage<T, Output>(
  model: ReadModel,
  { url, selection }: Pick<RouteContext, "url" | "selection">,
  position: z.ZodType<T>,
  identifiers: readonly string[],
  query: (page: PageRead<T>) => Output,
  expectedGeneration?: string
) {
  const cursor = parseCursor(url, position);
  const rolling = !url.searchParams.has("from");
  const pinnedWindow = rolling ? cursor?.[3] : undefined;
  // Keep the original request, not only the clipped bounds, so coverage is stable on every page.
  const requested = pinnedWindow === undefined ? selection : { ...selection, window: pinnedWindow };
  return readSelection(
    model,
    requested,
    (read) => {
      const { generation, scope, window } = read.receipt;
      const pageSelection = JSON.stringify([url.pathname, scope, window, identifiers]);
      if (cursor) {
        if (cursor[0] !== generation) throw staleGeneration();
        const { from, to } = selection.window;
        const duration = Date.parse(to) - Date.parse(from);
        if (
          cursor[1] !== pageSelection ||
          (rolling &&
            (pinnedWindow === undefined ||
              Date.parse(pinnedWindow.to) - Date.parse(pinnedWindow.from) !== duration))
        ) {
          throw new HttpError(
            400,
            "invalid_cursor",
            "Use a cursor from the same selection and route."
          );
        }
      }
      return query({
        read,
        after: cursor?.[2] ?? null,
        page(rows, key, map) {
          const end = rows[pageSize - 1];
          let next: string | null = null;
          if (rows.length > pageSize && end !== undefined) {
            const fields: [string, string, T, Window?] = [generation, pageSelection, key(end)];
            if (rolling) fields[3] = requested.window;
            next = Buffer.from(JSON.stringify(fields)).toString("base64url");
          }
          return { rows: rows.slice(0, pageSize).map(map), next };
        },
      });
    },
    expectedGeneration ?? cursor?.[0]
  );
}
