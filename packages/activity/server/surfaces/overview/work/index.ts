import type { Database } from "bun:sqlite";
import { z } from "zod";
import { issueKeySchema, scopeSchema, timestampSchema } from "../../../../shared/contract";
import { defineRoute, HttpError } from "../../../http";
import { cursorParameter, identifier, param } from "../../../pages";
import { iso, type SelectionRead, staleGeneration, withSelection } from "../../../selection";
import type { SurfaceDependencies } from "../../../surface-modules";
import {
  claimContext,
  claimsFor,
  type OverviewSources,
  readOverviewSources,
  tablesObserved,
} from "../claims";
import { type Work, type WorkPage, workGroups, workPageSchema, workSchema } from "./contract";
import { readWorkFirst, readWorkPage, type WorkPosition } from "./read";

export { workMigrations, workRefresh } from "./storage";

/** The section a cursor of open work names, so a cursor of another list is refused. */
export const workSection = "open-work";

type WorkOptions = { observedAt?: number; dispatchOrigin?: string; sources?: OverviewSources };
const workCursor = z.tuple([
  identifier,
  z.literal(workSection),
  scopeSchema,
  z.int(),
  z.int(),
  z.int(),
  z
    .int()
    .min(0)
    .max(workGroups.length - 1),
  issueKeySchema,
]);
const observedAtParameter = {
  name: "observedAt",
  description:
    "Optional UTC cutoff for Dispatch receipts. Repeat the first page's value with a cursor.",
};
const generationParameter = {
  name: "generation",
  description: "Require the named read model generation.",
};

function checkObservation(read: SelectionRead, observedAt: number) {
  if (!Number.isSafeInteger(observedAt))
    throw new HttpError(400, "invalid_observation", "Supply a valid observation time.");
  if (observedAt > read.observedAt)
    throw new HttpError(
      409,
      "observation_not_ready",
      "The read model has not reached that observation time."
    );
}

function encodeCursor(read: SelectionRead, observedAt: number, last: WorkPosition | null) {
  if (last === null) return null;
  const { generation, scope } = read.receipt;
  const cursor: z.infer<typeof workCursor> = [
    generation,
    workSection,
    scope,
    read.from,
    read.to,
    observedAt,
    last.rank,
    last.key,
  ];
  return Buffer.from(JSON.stringify(cursor)).toString("base64url");
}

function decodeCursor(opaque: string): z.infer<typeof workCursor> {
  let value: unknown;
  try {
    value = /^[A-Za-z0-9_-]+$/.test(opaque)
      ? JSON.parse(Buffer.from(opaque, "base64url").toString("utf8"))
      : undefined;
  } catch {
    value = undefined;
  }
  const parsed = workCursor.safeParse(value);
  if (parsed.success) return parsed.data;
  throw new HttpError(400, "invalid_cursor", "Use the cursor from the previous work page.");
}

/**
 * Open work for a selection at its cut, with the first page of open issues. Read later pages from
 * `/api/overview/work/page` with `issues.next`.
 */
export function readWork(
  db: Database,
  read: SelectionRead,
  { observedAt = read.observedAt, dispatchOrigin, sources }: WorkOptions = {}
): Work {
  checkObservation(read, observedAt);
  const known = sources ?? readOverviewSources(db, read, { observedAt });
  const claims = claimsFor(known, claimContext(read));
  const tables = { db, read, observedAt: tablesObserved(known, observedAt), dispatchOrigin };
  const { issues, ...work } = readWorkFirst(tables, claims);
  return {
    ...work,
    asOf: iso(read.to),
    observedAt: iso(observedAt),
    claims: {
      counts: claims.counts,
      series: claims.series,
      forecast: claims.forecast,
      workThrough: claims.workThrough,
    },
    issues: {
      rows: issues.rows,
      next: encodeCursor(read, observedAt, issues.last),
      total: issues.total,
    },
  };
}

export function workRoutes({
  model,
  dispatchOrigin,
}: Pick<SurfaceDependencies, "model" | "dispatchOrigin">) {
  return [
    defineRoute({
      path: "/api/overview/work",
      summary:
        "Read open issues, their prerequisites and the forecast at the end of the selected window.",
      schema: workSchema,
      experiments: true,
      parameters: [observedAtParameter, generationParameter],
      handle({ url, selection }) {
        const generation = param(url, "generation", identifier);
        const observed = param(url, "observedAt", timestampSchema);
        return withSelection(
          model,
          selection,
          (read) =>
            readWork(model.db, read, {
              observedAt: observed === undefined ? read.observedAt : Date.parse(observed),
              dispatchOrigin,
            }),
          generation
        );
      },
    }),
    defineRoute({
      path: "/api/overview/work/page",
      summary: "Read the next page of open issues.",
      schema: workPageSchema,
      experiments: true,
      parameters: [
        {
          ...cursorParameter,
          required: true,
          description:
            "The issues.next cursor of the previous work page. Repeat its scope, window and observedAt.",
        },
        observedAtParameter,
        generationParameter,
      ],
      handle({ url, selection }): WorkPage {
        const cursor = decodeCursor(param(url, "cursor", identifier, true));
        const generation = param(url, "generation", identifier);
        const observed = param(url, "observedAt", timestampSchema);
        const [cursorGeneration, , scope, from, to, cursorObservedAt, rank, after] = cursor;
        return withSelection(
          model,
          selection,
          (read) => {
            const observedAt = observed === undefined ? read.observedAt : Date.parse(observed);
            checkObservation(read, observedAt);
            if (cursorGeneration !== read.receipt.generation) throw staleGeneration();
            if (
              JSON.stringify(scope) !== JSON.stringify(read.receipt.scope) ||
              from !== read.from ||
              to !== read.to ||
              cursorObservedAt !== observedAt
            )
              throw new HttpError(
                400,
                "invalid_cursor",
                "Use a cursor from the same scope, window and observation time."
              );
            const sources = readOverviewSources(model.db, read, { observedAt });
            const claims = claimsFor(sources, claimContext(read));
            const issues = readWorkPage(
              {
                db: model.db,
                read,
                observedAt: tablesObserved(sources, observedAt),
                dispatchOrigin,
              },
              { rank, key: after },
              claims
            );
            return {
              asOf: iso(read.to),
              observedAt: iso(observedAt),
              claims: { counts: claims.counts, forecast: claims.forecast },
              forecastStatus: issues.status,
              issues: {
                rows: issues.rows,
                next: encodeCursor(read, observedAt, issues.last),
              },
            };
          },
          generation ?? cursorGeneration
        );
      },
    }),
  ];
}
