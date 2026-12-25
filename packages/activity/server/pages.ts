import { z } from "zod";
import { type Page, pageSize } from "../shared/contract";
import { HttpError, type RouteContext } from "./http";
import { type ReadModel, surfacePreparation } from "./model";
import { type SelectionRead, staleGeneration, withSelection } from "./selection";

export const identifier = z.string().min(1);
export const cursorParameter = {
  name: "cursor",
  description: "The next cursor from the previous page. Repeat the same scope and window selector.",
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

function parseCursor<T>(url: URL, position: z.ZodType<T>, hasCheckpoint: boolean) {
  const opaque = param(url, "cursor", identifier);
  if (opaque === undefined) return undefined;
  try {
    if (/^[A-Za-z0-9_-]+$/.test(opaque)) {
      const fields = [identifier, identifier, position] as const;
      const shape = hasCheckpoint ? z.tuple([...fields, identifier.nullable()]) : z.tuple(fields);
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
  checkpoint: string | null;
  page<Row, Output>(rows: Row[], key: (row: Row) => T, map: (row: Row) => Output): Page<Output>;
};

export function pageCheckpoint(
  preparation: ReturnType<typeof surfacePreparation>,
  generation: string,
  version?: (generation: string) => string | undefined
) {
  if (preparation?.generation !== generation) return null;
  const checkpoint = String(preparation.completeFrom ?? "complete");
  const contentVersion = version?.(generation);
  return contentVersion === undefined ? checkpoint : `${checkpoint}@${contentVersion}`;
}

export function withPage<T, Output>(
  model: ReadModel,
  { url, selection }: Pick<RouteContext, "url" | "selection">,
  position: z.ZodType<T>,
  identifiers: readonly string[],
  query: (page: PageRead<T>) => Output,
  expectedGeneration?: string,
  surface?: {
    name: string;
    checkpoint?: string | null;
    version?: (generation: string) => string | undefined;
  }
) {
  const cursor = parseCursor(url, position, surface !== undefined);
  return withSelection(
    model,
    selection,
    (read) => {
      const { generation, scope } = read.receipt;
      // Two different selectors can clip to the same available window.
      const pageSelection = JSON.stringify([
        url.pathname,
        scope,
        selection.window,
        identifiers,
        ...(surface ? [surface.name] : []),
      ]);
      if (cursor) {
        if (cursor[0] !== generation) throw staleGeneration();
        if (cursor[1] !== pageSelection) {
          throw new HttpError(
            400,
            "invalid_cursor",
            "Use a cursor from the same selection and route."
          );
        }
      }
      const checkpoint = surface
        ? pageCheckpoint(surfacePreparation(model.db, surface.name), generation, surface.version)
        : null;
      if (
        surface &&
        ((cursor && cursor[3] !== checkpoint) ||
          (surface.checkpoint !== undefined && surface.checkpoint !== checkpoint))
      )
        throw staleGeneration();
      return query({
        read,
        after: cursor?.[2] ?? null,
        checkpoint,
        page(rows, key, map) {
          const end = rows[pageSize - 1];
          let next: string | null = null;
          if (rows.length > pageSize && end !== undefined) {
            const fields = [generation, pageSelection, key(end)];
            next = Buffer.from(JSON.stringify(surface ? [...fields, checkpoint] : fields)).toString(
              "base64url"
            );
          }
          return { rows: rows.slice(0, pageSize).map(map), next };
        },
      });
    },
    expectedGeneration ?? cursor?.[0]
  );
}
