import { z } from "zod";
import { experimentIdSchema, issueKeySchema, pageSize } from "../../../shared/contract";
import {
  laneMarks,
  markersSchema,
  rolesSchema,
  sessionRowSchema,
  sessionsSchema,
  summarySchema,
  timelinePageSchema,
  transcriptSchema,
} from "../../../shared/timeline";
import type { Parameter, Route, RouteContext } from "../../http";
import { defineRoute, HttpError } from "../../http";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { iso, staleGeneration, withSelection } from "../../selection";
import { TranscriptObservationError } from "../../sources";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead } from "./read";
import { timelineSurface } from "./storage";

export { migrations, refresh } from "./storage";

// A page ends at its last row's active effort in the window (milliseconds) and its key.
const issuePosition = z.tuple([z.int().nonnegative(), issueKeySchema]);
const experimentPosition = z.tuple([z.int().nonnegative(), experimentIdSchema]);
const sessionPosition = z.tuple([z.int(), identifier, identifier]);
const timePosition = z.tuple([z.int(), identifier]);
const issueParameter = {
  name: "issue",
  description: "The issue key from the Timeline row. Use only with an issue scope.",
};
const generationParameter = {
  name: "generation",
  required: true,
  description: "The generation from the Timeline receipt.",
};
const hostParameter = { name: "host", description: "The host from the selected session." };
const sessionParameter = {
  name: "session",
  description: "The identifier of the selected session. Use it with host.",
};
const issueParameters = [
  issueParameter,
  {
    name: "experimentId",
    description: "The experiment from the Timeline row. Use only with an experiment scope.",
  },
  generationParameter,
];
const markerParameters = [...issueParameters, hostParameter, sessionParameter, cursorParameter];
const transcriptParameters: Parameter[] = [
  ...issueParameters,
  { ...hostParameter, required: true },
  { ...sessionParameter, required: true },
  cursorParameter,
];

function groupKey(context: RouteContext): string {
  if (context.selection.scope.kind === "experiments") {
    if (context.url.searchParams.has("issue"))
      throw new HttpError(400, "invalid_row", "Use an experiment, not an issue, in this scope.");
    return param(context.url, "experimentId", experimentIdSchema, true);
  }
  if (context.url.searchParams.has("experimentId"))
    throw new HttpError(400, "invalid_row", "Use an issue, not an experiment, in this scope.");
  return param(context.url, "issue", issueKeySchema, true);
}

export function routes({
  model,
  sources,
  dispatchOrigin,
}: Omit<SurfaceDependencies, "store">): Route[] {
  function transcriptRequest(context: RouteContext) {
    const issue = groupKey(context);
    const host = param(context.url, "host", identifier, true);
    const session = param(context.url, "session", identifier, true);
    return withPage(
      model,
      context,
      timePosition,
      [issue, host, session],
      ({ read: selection, after, page }) => {
        const read = new TimelineRead(model, selection);
        read.checkIssue(issue);
        read.checkSession(issue, host, session);
        const { from, to, observedAt } = selection;
        return {
          host,
          session,
          receipt: read.coverage({ issue, host, sessionId: session }),
          from,
          to,
          observedAt,
          after,
          page,
        };
      },
      param(context.url, "generation", identifier, true)
    );
  }
  return [
    defineRoute({
      path: "/api/timeline/summary",
      experiments: true,
      schema: summarySchema,
      summary: "Read totals for the selected scope and window.",
      handle: ({ selection }) =>
        withSelection(model, selection, (snapshot) => {
          const read = new TimelineRead(model, snapshot);
          return { receipt: read.coverage(), totals: read.totals(false).totals };
        }),
    }),
    defineRoute({
      path: "/api/timeline",
      experiments: true,
      schema: timelinePageSchema,
      summary:
        "Read activity in the selected window. Issues and experiments are ordered by active effort (model and tools) in the window, highest first, then by key. The first page has the totals and the density; a later page (with `cursor`) has only its rows.",
      parameters: [cursorParameter, { ...generationParameter, required: false }],
      handle(context) {
        const generation = param(context.url, "generation", identifier);
        if (context.selection.scope.kind === "experiments") {
          return withPage(
            model,
            context,
            experimentPosition,
            [],
            (page) => {
              const read = new TimelineRead(model, page.read);
              const groups = read.experiments(page.after, pageSize + 1);
              const measures = read.issueMeasures(groups.slice(0, pageSize).map(({ key }) => key));
              const rows = page.page(
                groups,
                ({ effort, key }) => [effort, key],
                ({ key }) => ({
                  id: key,
                  ...(measures.get(key) ?? read.emptyMeasures()),
                  marks: [],
                })
              );
              const empty = { rows: [], next: null };
              // The totals and the density do not change between pages: only the first has them.
              if (page.after !== null)
                return { receipt: read.receipt, issues: empty, experiments: rows };
              const { totals, buckets: density } = read.totals(true);
              return {
                receipt: read.coverage(),
                totals,
                density,
                bucketMs: read.bucketMs,
                issues: empty,
                experiments: rows,
              };
            },
            generation,
            // The rows are ordered by effort, which comes from the prepared rows where they
            // cover the window: a page after a part lands is a page of another order.
            { name: timelineSurface }
          );
        }
        return withPage(
          model,
          context,
          issuePosition,
          [],
          (page) => {
            const read = new TimelineRead(model, page.read);
            const issues = read.issues(page.after, pageSize + 1);
            const keys = issues.slice(0, pageSize).map(({ key }) => key);
            const issueMeasures = read.issueMeasures(keys);
            const events = new Map<string, { bucket: number; kind: string }[]>();
            for (const { key, bucket, kind } of read.issueMarks(keys)) {
              const existing = events.get(key);
              if (existing) existing.push({ bucket, kind });
              else events.set(key, [{ bucket, kind }]);
            }
            // A lane draws one mark per bucket, so only that mark is sent; the inspector reads
            // every event of a bucket from `/api/timeline/markers`.
            const marks = new Map([...events].map(([key, list]) => [key, laneMarks(list)]));
            const rows = page.page(
              issues,
              ({ effort, key }) => [effort, key],
              ({ key, title, status }) => ({
                key,
                title,
                status,
                ...(issueMeasures.get(key) ?? read.emptyMeasures()),
                marks: marks.get(key) ?? [],
                href: dispatchOrigin
                  ? new URL(`/issues/${encodeURIComponent(key)}`, dispatchOrigin).href
                  : `dispatch://${key}`,
              })
            );
            // The totals and the density do not change between pages: only the first has them.
            if (page.after !== null) return { receipt: read.receipt, issues: rows };
            const { totals, buckets: density } = read.totals(true);
            return {
              receipt: read.coverage(),
              totals,
              density,
              bucketMs: read.bucketMs,
              issues: rows,
            };
          },
          generation,
          { name: timelineSurface }
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/roles",
      experiments: true,
      schema: rolesSchema,
      summary: "Read roles for an issue in the selected scope.",
      parameters: issueParameters,
      handle(context) {
        const issue = groupKey(context);
        const generation = param(context.url, "generation", identifier, true);
        return withSelection(
          model,
          context.selection,
          (snapshot) => {
            const read = new TimelineRead(model, snapshot);
            read.checkIssue(issue);
            return { receipt: read.coverage({ issue }), ...read.roles(issue) };
          },
          generation
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/sessions",
      experiments: true,
      schema: sessionsSchema,
      summary: "Read one role’s sessions for an issue.",
      parameters: [
        ...issueParameters,
        { name: "role", required: true, description: "The role from the issue expansion." },
        cursorParameter,
      ],
      handle(context) {
        const issue = groupKey(context);
        const role = param(context.url, "role", identifier, true);
        return withPage(
          model,
          context,
          sessionPosition,
          [issue, role],
          (page) => {
            const read = new TimelineRead(model, page.read);
            read.checkIssue(issue);
            const sessions = read.sessions(issue, role, page.after, pageSize + 1);
            if (sessions.length === 0 && page.after === null)
              throw new HttpError(
                404,
                "role_not_in_scope",
                "The role is not in this issue and window."
              );
            const measures = read.sessionMeasures(issue, sessions.slice(0, pageSize));
            return {
              receipt: read.coverage({ issue, role }),
              sessions: page.page(
                sessions,
                ({ startedAt, host, sessionId }) => [startedAt, host, sessionId],
                (row) => {
                  const metrics = measures.get(JSON.stringify([row.host, row.sessionId]));
                  if (metrics === undefined)
                    throw new Error("Metrics missing for a selected session.");
                  const { buckets, timeByState, timeByPart, partialWorkSessions, activityThrough } =
                    metrics;
                  return {
                    ...row,
                    startedAt: iso(row.startedAt),
                    endedAt: iso(row.endedAt),
                    evidence: sessionRowSchema.shape.evidence.parse(JSON.parse(row.evidence)),
                    buckets,
                    timeByState,
                    timeByPart,
                    partialWorkSessions,
                    activityThrough,
                  };
                }
              ),
            };
          },
          param(context.url, "generation", identifier, true)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/markers",
      experiments: true,
      schema: markersSchema,
      summary: "Read markers for an issue or one of its sessions.",
      parameters: markerParameters,
      handle(context) {
        if (context.selection.scope.kind === "experiments")
          throw new HttpError(
            404,
            "markers_unavailable",
            "Issue markers are not available for experiments. Read the session transcript."
          );
        const issue = param(context.url, "issue", issueKeySchema, true);
        const host = param(context.url, "host", identifier);
        const session = param(context.url, "session", identifier);
        if ((host === undefined) !== (session === undefined))
          throw new HttpError(400, "invalid_session", "Supply host and session together.");
        return withPage(
          model,
          context,
          timePosition,
          host === undefined || session === undefined ? [issue] : [issue, host, session],
          (page) => {
            const read = new TimelineRead(model, page.read);
            read.checkIssue(issue);
            if (host !== undefined && session !== undefined)
              read.checkSession(issue, host, session);
            return {
              receipt: read.coverage(
                host === undefined || session === undefined
                  ? { issue }
                  : { issue, host, sessionId: session }
              ),
              markers: page.page(
                read.markers(issue, host ?? null, session ?? null, page.after, pageSize + 1),
                ({ at, id }) => [at, id],
                (row) => ({ ...row, at: iso(row.at) })
              ),
            };
          },
          param(context.url, "generation", identifier, true)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/transcript",
      experiments: true,
      readsStore: true,
      schema: transcriptSchema,
      summary: "Read recorded entries for a scoped session.",
      parameters: transcriptParameters,
      async handle(context) {
        const {
          host,
          session,
          receipt,
          from,
          to,
          observedAt,
          after: position,
          page,
        } = transcriptRequest(context);
        const after = position === null ? null : { at: position[0], id: position[1] };
        const rows = await sources
          .transcript(host, session, from, to, after, pageSize + 1, context.signal, observedAt)
          .catch((error: unknown) => {
            if (error instanceof TranscriptObservationError)
              throw new HttpError(409, "stale_generation", error.message);
            throw error;
          });
        if (model.current()?.id !== receipt.generation) throw staleGeneration();
        return {
          receipt,
          entries: page(
            rows,
            ({ at, id }) => [at, id],
            (row) => ({ ...row, at: iso(row.at) })
          ),
        };
      },
    }),
  ];
}
