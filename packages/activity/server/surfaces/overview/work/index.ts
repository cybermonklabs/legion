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
  issueCountClaim,
  type OverviewSources,
  readOverviewSources,
  tablesObserved,
} from "../claims";
import {
  type ShouldMovePage,
  shouldMovePageSchema,
  type Work,
  type WorkPage,
  workGroups,
  workPageSchema,
  workSchema,
} from "./contract";
import {
  readShouldMove,
  readShouldMovePage,
  readWorkFirst,
  readWorkPage,
  type ShouldMovePosition,
  shouldMoveClaim,
  type WorkPosition,
} from "./read";

export { workMigrations, workRefresh } from "./storage";

/** The section a cursor of open work names, so a cursor of another list is refused. */
export const workSection = "open-work";
/** The section a cursor of the should-move list names. */
export const shouldMoveSection = "should-move";

type WorkOptions = {
  observedAt?: number;
  dispatchOrigin?: string;
  sources?: OverviewSources;
  /** The checkpoint the should-move card reads staleness from; the window start without one. */
  since?: string;
};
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
const shouldMoveCursor = z.tuple([
  identifier,
  z.literal(shouldMoveSection),
  scopeSchema,
  z.int(),
  z.int(),
  z.int(),
  z.int(),
  z.int(),
  z.int(),
  issueKeySchema,
]);
const sinceParameter = {
  name: "since",
  description:
    "Optional UTC checkpoint the should-move card reads staleness from. Without it, the window start.",
};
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
 * The checkpoint the should-move card reads from: the request's `since`, else the window start.
 * The caller names the page's own checkpoint, which the check-in resolves and this route does not
 * read, so a page that shows both figures passes the one it got.
 */
function checkpointOf(read: SelectionRead, since: string | undefined) {
  if (since === undefined) return read.from;
  const at = timestampSchema.safeParse(since);
  const start = at.success ? Date.parse(at.data) : Number.NaN;
  if (!Number.isSafeInteger(start) || start >= read.to)
    throw new HttpError(
      400,
      "invalid_checkpoint",
      "Use a UTC checkpoint before the end of the window."
    );
  return start;
}

function encodeShouldMoveCursor(
  read: SelectionRead,
  observedAt: number,
  checkpoint: number,
  last: ShouldMovePosition | null
) {
  if (last === null) return null;
  const { generation, scope } = read.receipt;
  const cursor: z.infer<typeof shouldMoveCursor> = [
    generation,
    shouldMoveSection,
    scope,
    read.from,
    read.to,
    observedAt,
    checkpoint,
    last.priority,
    last.lastChangeAt,
    last.key,
  ];
  return Buffer.from(JSON.stringify(cursor)).toString("base64url");
}

function decodeShouldMoveCursor(opaque: string): z.infer<typeof shouldMoveCursor> {
  let value: unknown;
  try {
    value = /^[A-Za-z0-9_-]+$/.test(opaque)
      ? JSON.parse(Buffer.from(opaque, "base64url").toString("utf8"))
      : undefined;
  } catch {
    value = undefined;
  }
  const parsed = shouldMoveCursor.safeParse(value);
  if (parsed.success) return parsed.data;
  throw new HttpError(400, "invalid_cursor", "Use the cursor from the previous should-move page.");
}

/**
 * Open work for a selection at its cut, with the first page of open issues. Read later pages from
 * `/api/overview/work/page` with `issues.next`.
 */
export function readWork(
  db: Database,
  read: SelectionRead,
  { observedAt = read.observedAt, dispatchOrigin, sources, since }: WorkOptions = {}
): Work {
  checkObservation(read, observedAt);
  const known = sources ?? readOverviewSources(db, read, { observedAt });
  const context = claimContext(read);
  const claims = claimsFor(known, context);
  const tables = { db, read, observedAt: tablesObserved(known, observedAt), dispatchOrigin };
  const { issues, history, ...work } = readWorkFirst(tables, claims);
  // Without a receipt that proves the selection's issues, a recorded 0 is not a 0: each figure
  // below that counts them is unknown at 0, and partial, from `claimsFor`, above it.
  const { issueGap } = known;
  const countsClaim = issueCountClaim(claims.counts, issueGap, work.counts?.open ?? 0);
  const countsKnown = countsClaim.state !== "unknown";
  const counts =
    countsKnown && work.counts
      ? {
          ...work.counts,
          blocked: issueGap !== undefined && work.counts.blocked === 0 ? null : work.counts.blocked,
        }
      : null;
  const seriesClaim = issueCountClaim(claims.series, issueGap, history?.points.at(-1)?.done ?? 0);
  // The same rule holds for every point of the series: a 0 no receipt proves is unknown.
  const unproved = (count: number | null) => (issueGap !== undefined && count === 0 ? null : count);
  const checkpoint = checkpointOf(read, since);
  const { rows, last, beforeFirstEvent, ...card } = readShouldMove(
    tables,
    checkpoint,
    claims.shouldMove
  );
  // The card's own claim names what only its read can see: the issues whose priority is not
  // known, those it leaves out because their status is withheld, and a checkpoint that reaches
  // back before the oldest issue event these records hold.
  const cardClaim = shouldMoveClaim(known, context, {
    priorityUnknown: card.priorityUnknown ?? 0,
    statusWithheld: card.statusWithheld ?? 0,
    beforeFirstEvent,
  });
  const shouldMove = issueCountClaim(cardClaim, issueGap, card.count ?? 0);
  const cardKnown = shouldMove === cardClaim;
  return {
    ...work,
    counts,
    history:
      seriesClaim.state === "unknown" || history === null
        ? null
        : {
            ...history,
            points: history.points.map((point) => ({
              ...point,
              total: unproved(point.total),
              done: unproved(point.done),
            })),
          },
    asOf: iso(read.to),
    observedAt: iso(observedAt),
    claims: {
      counts: countsClaim,
      series: seriesClaim,
      forecast: claims.forecast,
      shouldMove,
      workThrough: claims.workThrough,
    },
    issues: {
      rows: issues.rows,
      next: encodeCursor(read, observedAt, issues.last),
      total: countsKnown ? issues.total : null,
    },
    shouldMove: {
      ...(cardKnown
        ? card
        : {
            count: null,
            unclaimed: null,
            priorityUnknown: null,
            statusWithheld: null,
            basis: null,
            note: null,
          }),
      checkpoint: iso(checkpoint),
      rows: cardKnown ? rows : [],
      next: cardKnown ? encodeShouldMoveCursor(read, observedAt, checkpoint, last) : null,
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
      parameters: [sinceParameter, observedAtParameter, generationParameter],
      handle({ url, selection }) {
        const generation = param(url, "generation", identifier);
        const observed = param(url, "observedAt", timestampSchema);
        const since = param(url, "since", timestampSchema);
        return withSelection(
          model,
          selection,
          (read) =>
            readWork(model.db, read, {
              observedAt: observed === undefined ? read.observedAt : Date.parse(observed),
              dispatchOrigin,
              since,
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
    defineRoute({
      path: "/api/overview/work/should-move/page",
      summary: "Read the next page of the issues that should move and do not.",
      schema: shouldMovePageSchema,
      experiments: true,
      parameters: [
        {
          ...cursorParameter,
          required: true,
          description:
            "The shouldMove.next cursor of the previous page. Repeat its scope, window, observedAt and since.",
        },
        sinceParameter,
        observedAtParameter,
        generationParameter,
      ],
      handle({ url, selection }): ShouldMovePage {
        const cursor = decodeShouldMoveCursor(param(url, "cursor", identifier, true));
        const generation = param(url, "generation", identifier);
        const observed = param(url, "observedAt", timestampSchema);
        const since = param(url, "since", timestampSchema);
        const [
          cursorGeneration,
          ,
          scope,
          from,
          to,
          cursorObservedAt,
          cursorCheckpoint,
          priority,
          lastChangeAt,
          after,
        ] = cursor;
        return withSelection(
          model,
          selection,
          (read) => {
            const observedAt = observed === undefined ? read.observedAt : Date.parse(observed);
            checkObservation(read, observedAt);
            if (cursorGeneration !== read.receipt.generation) throw staleGeneration();
            const checkpoint = checkpointOf(read, since);
            if (
              JSON.stringify(scope) !== JSON.stringify(read.receipt.scope) ||
              from !== read.from ||
              to !== read.to ||
              cursorObservedAt !== observedAt ||
              cursorCheckpoint !== checkpoint
            )
              throw new HttpError(
                400,
                "invalid_cursor",
                "Use a cursor from the same scope, window, observation time and checkpoint."
              );
            const sources = readOverviewSources(model.db, read, { observedAt });
            const claims = claimsFor(sources, claimContext(read));
            const page = readShouldMovePage(
              {
                db: model.db,
                read,
                observedAt: tablesObserved(sources, observedAt),
                dispatchOrigin,
              },
              checkpoint,
              { priority, lastChangeAt, key: after },
              claims.shouldMove
            );
            return {
              asOf: iso(read.to),
              observedAt: iso(observedAt),
              checkpoint: iso(checkpoint),
              claims: {
                shouldMove: shouldMoveClaim(sources, claimContext(read), {
                  priorityUnknown: page.priorityUnknown,
                  statusWithheld: page.statusWithheld,
                  beforeFirstEvent: page.beforeFirstEvent,
                }),
              },
              issues: {
                rows: page.rows,
                next: encodeShouldMoveCursor(read, observedAt, checkpoint, page.last),
              },
            };
          },
          generation ?? cursorGeneration
        );
      },
    }),
  ];
}
