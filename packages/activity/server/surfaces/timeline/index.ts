import { z } from "zod";
import { issueKeySchema, pageSize } from "../../../shared/contract";
import {
  markersSchema,
  rolesSchema,
  sessionRowSchema,
  sessionsSchema,
  summarySchema,
  timelineSchema,
  transcriptSchema,
} from "../../../shared/timeline";
import type { Parameter, Route, RouteContext } from "../../http";
import { defineRoute, HttpError } from "../../http";
import { cursorParameter, identifier, param, readPage } from "../../pages";
import { iso, readSelection, staleGeneration } from "../../selection";
import { TranscriptObservationError } from "../../sources";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead } from "./read";

export { migrations, refresh } from "./storage";

const issuePosition = z.tuple([z.int().nonpositive(), z.int().nonpositive(), issueKeySchema]);
const sessionPosition = z.tuple([z.int(), identifier, identifier]);
const timePosition = z.tuple([z.int(), identifier]);
const issueParameter = {
  name: "issue",
  required: true,
  description: "The issue key from the Timeline row.",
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
const issueParameters = [issueParameter, generationParameter];
const markerParameters = [...issueParameters, hostParameter, sessionParameter, cursorParameter];
const transcriptParameters: Parameter[] = [
  ...issueParameters,
  { ...hostParameter, required: true },
  { ...sessionParameter, required: true },
  cursorParameter,
];

export function routes({
  model,
  sources,
  dispatchOrigin,
}: Omit<SurfaceDependencies, "store">): Route[] {
  function transcriptRequest(context: RouteContext) {
    const issue = param(context.url, "issue", issueKeySchema, true);
    const host = param(context.url, "host", identifier, true);
    const session = param(context.url, "session", identifier, true);
    return readPage(
      model,
      context,
      timePosition,
      [issue, host, session],
      ({ read: selection, after, page }) => {
        const read = new TimelineRead(model.db, selection);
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
      schema: summarySchema,
      summary: "Read totals for the selected scope and window.",
      handle: ({ selection }) =>
        readSelection(model, selection, (snapshot) => {
          const read = new TimelineRead(model.db, snapshot);
          return { receipt: read.coverage(), totals: read.totals(false).totals };
        }),
    }),
    defineRoute({
      path: "/api/timeline",
      schema: timelineSchema,
      summary:
        "Read activity in the selected window. Issues are ranked by activity across the stored generation.",
      parameters: [cursorParameter, { ...generationParameter, required: false }],
      handle(context) {
        return readPage(
          model,
          context,
          issuePosition,
          [],
          (page) => {
            const read = new TimelineRead(model.db, page.read);
            const issues = read.issues(page.after, pageSize + 1);
            const keys = issues.slice(0, pageSize).map(({ key }) => key);
            const issueMeasures = read.issueMeasures(keys);
            const marks = new Map<string, { bucket: number; kind: string }[]>();
            for (const { key, bucket, kind } of read.issueMarks(keys)) {
              const existing = marks.get(key);
              if (existing) existing.push({ bucket, kind });
              else marks.set(key, [{ bucket, kind }]);
            }
            const { totals, buckets: density } = read.totals(true);
            return {
              receipt: read.coverage(),
              totals,
              density,
              bucketMs: read.bucketMs,
              issues: page.page(
                issues,
                ({ activityRank, sessionRank, key }) => [activityRank, sessionRank, key],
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
              ),
            };
          },
          param(context.url, "generation", identifier)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/roles",
      schema: rolesSchema,
      summary: "Read roles for an issue in the selected scope.",
      parameters: issueParameters,
      handle(context) {
        const issue = param(context.url, "issue", issueKeySchema, true);
        const generation = param(context.url, "generation", identifier, true);
        return readSelection(
          model,
          context.selection,
          (snapshot) => {
            const read = new TimelineRead(model.db, snapshot);
            read.checkIssue(issue);
            return {
              receipt: read.coverage({ issue }),
              roles: [...read.roles(issue)].map(([role, measures]) => ({ role, ...measures })),
            };
          },
          generation
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/sessions",
      schema: sessionsSchema,
      summary: "Read one role’s sessions for an issue.",
      parameters: [
        ...issueParameters,
        { name: "role", required: true, description: "The role from the issue expansion." },
        cursorParameter,
      ],
      handle(context) {
        const issue = param(context.url, "issue", issueKeySchema, true);
        const role = param(context.url, "role", identifier, true);
        return readPage(
          model,
          context,
          sessionPosition,
          [issue, role],
          (page) => {
            const read = new TimelineRead(model.db, page.read);
            read.checkIssue(issue);
            const sessions = read.sessions(issue, role, page.after, pageSize + 1);
            if (sessions.length === 0 && page.after === null)
              throw new HttpError(
                404,
                "role_not_in_scope",
                "The role is not in this issue and window."
              );
            const measures = read.sessionMeasures(sessions.slice(0, pageSize));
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
                    endedAt: row.endedAt === null ? null : iso(row.endedAt),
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
      schema: markersSchema,
      summary: "Read markers for an issue or one of its sessions.",
      parameters: markerParameters,
      handle(context) {
        const issue = param(context.url, "issue", issueKeySchema, true);
        const host = param(context.url, "host", identifier);
        const session = param(context.url, "session", identifier);
        if ((host === undefined) !== (session === undefined))
          throw new HttpError(400, "invalid_session", "Supply host and session together.");
        return readPage(
          model,
          context,
          timePosition,
          host === undefined || session === undefined ? [issue] : [issue, host, session],
          (page) => {
            const read = new TimelineRead(model.db, page.read);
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
