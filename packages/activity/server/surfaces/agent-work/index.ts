import { z } from "zod";
import {
  experimentIdSchema,
  issueKeySchema,
  pageSize,
  timestampSchema,
} from "../../../shared/contract";
import { defineRoute, HttpError, type Route, type RouteContext } from "../../http";
import type { SurfaceStepContext } from "../../model";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { iso, staleGeneration, withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { SurfaceDependencies } from "../../surface-modules";
import { detailSchema, evidenceSchema, sections, summarySchema } from "./contract";
import {
  agentWorkFillMigration,
  agentWorkSurface,
  prepareAgentWorkFill,
  prepareAgentWorkHistory,
} from "./fill";
import { launchKindsMigration } from "./launch-kinds";
import { senderIndexMigration } from "./prepared-senders";
import { AgentWorkRead, type EventFilter, eventPosition, type Focus, presentEvent } from "./read";
import {
  type AgentWorkEvidence,
  readAgentWorkBucketEvidence,
  readAgentWorkEvidence,
} from "./source";
import { migrations as sourceMigrations } from "./storage";
import { summaryDaysMigration } from "./summary-days";
import {
  readPreparedSummary,
  summaryCellsMigration,
  summaryIssueProjectsMigration,
  summaryMigration,
} from "./summary-snapshot";

export const migrations = [
  ...sourceMigrations,
  summaryMigration,
  summaryCellsMigration,
  summaryIssueProjectsMigration,
  senderIndexMigration,
  summaryDaysMigration,
  agentWorkFillMigration,
  launchKindsMigration,
].sort((a, b) => a.id.localeCompare(b.id));

/** Publishes prepared summaries in the same transaction as their evidence. */
export function refresh(store: StoreReader) {
  return [
    {
      surface: agentWorkSurface,
      prepare: (cut: ReadCut, signal: AbortSignal, context: SurfaceStepContext) =>
        prepareAgentWorkFill(store, cut, signal, context),
      prepareHistory: (cut: ReadCut, signal: AbortSignal, context: SurfaceStepContext) =>
        prepareAgentWorkHistory(store, cut, signal, context),
    },
  ] as const;
}

const focusParameters = [
  { name: "issue", description: "Focus on this issue inside the selected scope." },
  { name: "experimentId", description: "Focus on this experiment inside the selected scope." },
  { name: "host", description: "The host of the selected session. Supply session as well." },
  { name: "session", description: "The selected session ID. Supply host as well." },
];
const checkpointParameter = {
  name: "checkpoint",
  description: "The Agent work checkpoint from the preceding response.",
};
const detailParameters = [
  ...focusParameters,
  {
    name: "section",
    required: true,
    description: `Evidence type. Choose ${sections.options.join(", ")}.`,
  },
  { name: "generation", required: true, description: "The generation from the summary receipt." },
  checkpointParameter,
  { name: "bucketFrom", description: "The start of a message window in UTC, inclusive." },
  { name: "bucketTo", description: "The end of a message window in UTC, exclusive." },
  { name: "sender", description: "The sender label from the summary or message evidence." },
  { name: "name", description: "The command kind or model name from the summary." },
  cursorParameter,
];
const evidenceParameters = [
  ...focusParameters,
  { name: "section", required: true, description: "The evidence type from the event." },
  {
    name: "generation",
    required: true,
    description: "The generation from the event page receipt.",
  },
  checkpointParameter,
  { name: "entryHost", required: true, description: "The host of the event's session." },
  { name: "entrySession", required: true, description: "The event's session ID." },
  { name: "entryAt", required: true, description: "The event time in UTC." },
  { name: "entryId", required: true, description: "The ID from the event page." },
  cursorParameter,
];
const position = z.tuple([
  identifier.nullable(),
  z.tuple([z.int(), identifier, identifier, identifier, z.string()]),
]);
const evidencePosition = z.tuple([identifier.nullable(), z.tuple([z.int(), identifier])]);

function checkCheckpoint(
  current: string | null,
  requested: string | undefined,
  cursorCheckpoint: string | null | undefined
) {
  if (
    (requested !== undefined && requested !== current) ||
    (cursorCheckpoint !== undefined && cursorCheckpoint !== current)
  )
    throw staleGeneration();
}

function readFocus({ url, selection: { scope } }: RouteContext): Focus {
  const issue = param(url, "issue", issueKeySchema) ?? null;
  const experimentId = param(url, "experimentId", experimentIdSchema) ?? null;
  const host = param(url, "host", identifier) ?? null;
  const session = param(url, "session", identifier) ?? null;
  if ((host === null) !== (session === null)) {
    throw new HttpError(400, "invalid_focus", "Supply both the host and the session ID.");
  }
  if (
    (scope.kind === "experiments" && issue !== null) ||
    (scope.kind !== "experiments" && experimentId !== null)
  ) {
    throw new HttpError(400, "invalid_focus", "Choose a focus that matches the selection.");
  }
  return { issue, experimentId, host, session };
}

function readFilter(url: URL): EventFilter {
  const section = sections.parse(param(url, "section", sections, true));
  const start = param(url, "bucketFrom", timestampSchema);
  const end = param(url, "bucketTo", timestampSchema);
  const sender = param(url, "sender", identifier) ?? null;
  const name = param(url, "name", identifier) ?? null;
  if (
    (start === undefined) !== (end === undefined) ||
    (section !== "message" && (start !== undefined || sender !== null))
  ) {
    throw new HttpError(
      400,
      "invalid_filter",
      "Use both window bounds to filter messages by time."
    );
  }
  if (name !== null && section !== "command" && section !== "model") {
    throw new HttpError(400, "invalid_filter", "Filter by name only for commands or models.");
  }
  let bucket: EventFilter["bucket"] = null;
  if (start !== undefined && end !== undefined) {
    bucket = [Date.parse(start), Date.parse(end)];
    if (bucket[0] >= bucket[1])
      throw new HttpError(400, "invalid_filter", "Set the start before the end.");
  }
  return { section, bucket, sender, name };
}

function presentEvidence({
  id,
  at,
  detail,
  result,
  before,
  after,
}: AgentWorkEvidence & { id: string; at: number }) {
  return {
    id,
    at: iso(at),
    detail,
    result,
    before: before && { at: iso(before.at), text: before.text },
    after: after && { at: iso(after.at), text: after.text },
  };
}

export function routes({ model, store }: SurfaceDependencies): Route[] {
  return [
    defineRoute({
      path: "/api/agent-work",
      experiments: true,
      schema: summarySchema,
      parameters: focusParameters,
      summary: "Read tool calls, model activity, subagents, received messages, and compactions.",
      handle(context) {
        const focus = readFocus(context);
        return withSelection(model, context.selection, (read) => {
          const reader = new AgentWorkRead(model.db, read, focus);
          return reader.summary(readPreparedSummary(model.db, reader.snapshot, focus, reader.gaps));
        });
      },
    }),
    defineRoute({
      path: "/api/agent-work/detail",
      experiments: true,
      schema: detailSchema,
      parameters: detailParameters,
      summary: "Read quarter-hour counts and subagent launches in the selected generation.",
      handle(context) {
        const focus = readFocus(context);
        const filter = readFilter(context.url);
        const generation = param(context.url, "generation", identifier, true);
        const checkpoint = param(context.url, "checkpoint", identifier);
        return withPage(
          model,
          context,
          position,
          [JSON.stringify(focus), JSON.stringify(filter)],
          ({ read, after, page }) => {
            const reader = new AgentWorkRead(model.db, read, focus);
            checkCheckpoint(reader.checkpoint, checkpoint, after?.[0]);
            return {
              receipt: reader.receipt,
              checkpoint: reader.checkpoint ?? undefined,
              events: page(
                reader.events(filter, after?.[1] ?? null, pageSize + 1),
                (row) => [reader.checkpoint, eventPosition(row)],
                presentEvent
              ),
            };
          },
          generation
        );
      },
    }),
    defineRoute({
      path: "/api/agent-work/evidence",
      experiments: true,
      readsStore: true,
      schema: evidenceSchema,
      parameters: evidenceParameters,
      summary: "Read transcript entries for one selected session and quarter hour or launch.",
      async handle(context) {
        const { url, signal } = context;
        const key = {
          host: param(url, "entryHost", identifier, true),
          session: param(url, "entrySession", identifier, true),
          at: Date.parse(param(url, "entryAt", timestampSchema, true)),
          id: param(url, "entryId", identifier, true),
          section: sections.parse(param(url, "section", sections, true)),
        };
        const focus = readFocus(context);
        const expectedGeneration = param(url, "generation", identifier, true);
        const checkpoint = param(url, "checkpoint", identifier);
        const verified = withPage(
          model,
          context,
          evidencePosition,
          [JSON.stringify(focus), JSON.stringify(key)],
          ({ read, after, page }) => {
            const reader = new AgentWorkRead(model.db, read, focus, {
              host: key.host,
              session: key.session,
            });
            checkCheckpoint(reader.checkpoint, checkpoint, after?.[0]);
            const group = reader.admitEvidence(key);
            if (!group)
              throw new HttpError(
                404,
                "evidence_not_in_scope",
                "This entry is outside the selection or window."
              );
            const generation = model.current();
            if (!generation) throw staleGeneration();
            const cut: ReadCut = {
              from: generation.from,
              to: generation.to,
              observedAt: generation.observedAt,
              previous: null,
            };
            return { group, cut, after: after?.[1] ?? null, page, checkpoint: reader.checkpoint };
          },
          expectedGeneration
        );
        const { group, cut, after, page, checkpoint: admittedCheckpoint } = verified;
        const session = { host: group.host, sessionId: group.sessionId };
        let rows: (AgentWorkEvidence & { at: number; id: string })[];
        if (group.kind === "subagent") {
          const entry = { ...session, at: group.at, id: group.id, kind: group.kind };
          rows =
            after === null
              ? [
                  {
                    ...(await readAgentWorkEvidence(store, cut, entry, signal)),
                    at: group.at,
                    id: group.id,
                  },
                ]
              : [];
        } else {
          rows = (
            await readAgentWorkBucketEvidence(
              store,
              cut,
              {
                ...session,
                bucketAt: group.bucketAt,
                kind: group.kind,
                name: group.name,
                channel: group.channel,
                after: after && { at: after[0], id: after[1] },
                limit: pageSize + 1,
              },
              signal
            )
          ).rows;
        }
        return {
          receipt: group.receipt,
          checkpoint: admittedCheckpoint ?? undefined,
          events: page(rows, ({ at, id }) => [admittedCheckpoint, [at, id]], presentEvidence),
        };
      },
    }),
  ];
}
