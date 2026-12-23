import { z } from "zod";
import type { Page } from "../../../shared/contract";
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
import type { ReadModel } from "../../model";
import { TranscriptObservationError } from "../../sources";
import type { SurfaceDependencies } from "../../surface-modules";
import { iso, TimelineRead } from "./read";

const identifier = z.string().min(1);
const issuePosition = z.tuple([z.int().nonpositive(), z.int().nonpositive(), issueKeySchema]);
const sessionPosition = z.tuple([z.int(), identifier, identifier]);
const timePosition = z.tuple([z.int(), identifier]);
const cursor = { name: "cursor", description: "The next cursor from the previous page." };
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
const markerParameters = [...issueParameters, hostParameter, sessionParameter, cursor];
const transcriptParameters: Parameter[] = [
  ...issueParameters,
  { ...hostParameter, required: true },
  { ...sessionParameter, required: true },
  cursor,
];

function param(url: URL, name: string, schema: z.ZodType<string>, required: true): string;
function param(
  url: URL,
  name: string,
  schema: z.ZodType<string>,
  required?: false
): string | undefined;
function param(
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

function parseCursor<T>(url: URL, position: z.ZodType<T>): [string, string, T] | undefined {
  const opaque = param(url, "cursor", identifier);
  if (opaque === undefined) return undefined;
  try {
    if (/^[A-Za-z0-9_-]+$/.test(opaque)) {
      const shape = z.tuple([identifier, identifier, position]);
      const parsed = shape.safeParse(JSON.parse(Buffer.from(opaque, "base64url").toString("utf8")));
      if (parsed.success) return parsed.data;
    }
  } catch {
    // Invalid JSON and invalid cursor fields have the same client remedy.
  }
  throw new HttpError(400, "invalid_cursor", "Use the cursor from the previous page.");
}

function continuation<T>(
  url: URL,
  read: TimelineRead,
  identifiers: string[],
  parsed: [string, string, T] | undefined
) {
  const { generation, scope, window } = read.receipt;
  const selection = JSON.stringify([url.pathname, scope, window, identifiers]);
  if (parsed) {
    if (parsed[0] !== generation)
      throw new HttpError(409, "stale_generation", "The data changed. Reload the Timeline.");
    if (parsed[1] !== selection)
      throw new HttpError(400, "invalid_cursor", "Use a cursor from the same selection and route.");
  }
  return {
    after: parsed?.[2] ?? null,
    page<Row, Output>(rows: Row[], key: (row: Row) => T, map: (row: Row) => Output): Page<Output> {
      const end = rows[pageSize - 1];
      return {
        rows: rows.slice(0, pageSize).map(map),
        next:
          rows.length > pageSize && end !== undefined
            ? Buffer.from(JSON.stringify([generation, selection, key(end)])).toString("base64url")
            : null,
      };
    },
  };
}

function detail(model: ReadModel, { url, selection }: RouteContext) {
  const issue = param(url, "issue", issueKeySchema, true);
  const read = new TimelineRead(model, selection, param(url, "generation", identifier, true));
  read.checkIssue(issue);
  return { issue, read };
}

export function routes({ model, sources, dispatchOrigin }: SurfaceDependencies): Route[] {
  const transcriptRequest = model.db.transaction(function prepareTranscript(context: RouteContext) {
    const { issue, read } = detail(model, context);
    const host = param(context.url, "host", identifier, true);
    const session = param(context.url, "session", identifier, true);
    read.checkSession(issue, host, session);
    const page = continuation(
      context.url,
      read,
      [issue, host, session],
      parseCursor(context.url, timePosition)
    );
    return { host, session, receipt: read.receipt, observedAt: read.observedAt, page };
  });
  return [
    defineRoute({
      path: "/api/overview",
      schema: summarySchema,
      summary: "Read totals for the selected scope and window.",
      handle: model.db.transaction(function overview({ selection }: RouteContext) {
        const read = new TimelineRead(model, selection, undefined);
        return { receipt: read.receipt, totals: read.totals(false).totals };
      }),
    }),
    defineRoute({
      path: "/api/timeline",
      schema: timelineSchema,
      summary:
        "Read activity in the selected window. Issues are ranked by activity across the stored generation.",
      parameters: [cursor],
      handle: model.db.transaction(function timeline({ selection, url }: RouteContext) {
        const parsed = parseCursor(url, issuePosition);
        const read = new TimelineRead(
          model,
          selection,
          param(url, "generation", identifier) ?? parsed?.[0]
        );
        const page = continuation(url, read, [], parsed);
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
          receipt: read.receipt,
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
      }),
    }),
    defineRoute({
      path: "/api/timeline/roles",
      schema: rolesSchema,
      summary: "Read roles for an issue in the selected scope.",
      parameters: issueParameters,
      handle: model.db.transaction(function roles(context: RouteContext) {
        const { issue, read } = detail(model, context);
        return {
          receipt: read.receipt,
          roles: [...read.roles(issue)].map(([role, measures]) => ({ role, ...measures })),
        };
      }),
    }),
    defineRoute({
      path: "/api/timeline/sessions",
      schema: sessionsSchema,
      summary: "Read one role’s sessions for an issue.",
      parameters: [
        ...issueParameters,
        { name: "role", required: true, description: "The role from the issue expansion." },
        cursor,
      ],
      handle: model.db.transaction(function sessions(context: RouteContext) {
        const { issue, read } = detail(model, context);
        const role = param(context.url, "role", identifier, true);
        const page = continuation(
          context.url,
          read,
          [issue, role],
          parseCursor(context.url, sessionPosition)
        );
        const sessions = read.sessions(issue, role, page.after, pageSize + 1);
        if (sessions.length === 0 && page.after === null)
          throw new HttpError(
            404,
            "role_not_in_scope",
            "The role is not in this issue and window."
          );
        const measures = read.sessionMeasures(sessions.slice(0, pageSize));
        return {
          receipt: read.receipt,
          sessions: page.page(
            sessions,
            ({ startedAt, host, sessionId }) => [startedAt, host, sessionId],
            (row) => {
              const { buckets, work } =
                measures.get(JSON.stringify([row.host, row.sessionId])) ?? read.emptyMeasures();
              return {
                ...row,
                startedAt: iso(row.startedAt),
                endedAt: row.endedAt === null ? null : iso(row.endedAt),
                evidence: sessionRowSchema.shape.evidence.parse(JSON.parse(row.evidence)),
                buckets,
                work,
              };
            }
          ),
        };
      }),
    }),
    defineRoute({
      path: "/api/timeline/markers",
      schema: markersSchema,
      summary: "Read markers for an issue or one of its sessions.",
      parameters: markerParameters,
      handle: model.db.transaction(function markers(context: RouteContext) {
        const { issue, read } = detail(model, context);
        const host = param(context.url, "host", identifier);
        const session = param(context.url, "session", identifier);
        if (host !== undefined && session !== undefined) read.checkSession(issue, host, session);
        else if (host !== undefined || session !== undefined)
          throw new HttpError(400, "invalid_session", "Supply host and session together.");
        const page = continuation(
          context.url,
          read,
          host === undefined || session === undefined ? [issue] : [issue, host, session],
          parseCursor(context.url, timePosition)
        );
        return {
          receipt: read.receipt,
          markers: page.page(
            read.markers(issue, host ?? null, session ?? null, page.after, pageSize + 1),
            ({ at, id }) => [at, id],
            (row) => ({ ...row, at: iso(row.at) })
          ),
        };
      }),
    }),
    defineRoute({
      path: "/api/timeline/transcript",
      schema: transcriptSchema,
      summary: "Read recorded entries for a scoped session.",
      parameters: transcriptParameters,
      async handle(context) {
        const { host, session, receipt, observedAt, page } = transcriptRequest(context);
        const { window, generation } = receipt;
        const after = page.after === null ? null : { at: page.after[0], id: page.after[1] };
        const rows = await sources
          .transcript(
            host,
            session,
            Date.parse(window.from),
            Date.parse(window.to),
            after,
            pageSize + 1,
            context.signal,
            observedAt
          )
          .catch((error: unknown) => {
            if (error instanceof TranscriptObservationError)
              throw new HttpError(409, "stale_generation", error.message);
            throw error;
          });
        if (model.current()?.id !== generation)
          throw new HttpError(409, "stale_generation", "The data changed. Reload the Timeline.");
        return {
          receipt,
          entries: page.page(
            rows,
            ({ at, id }) => [at, id],
            (row) => ({ ...row, at: iso(row.at) })
          ),
        };
      },
    }),
  ];
}
