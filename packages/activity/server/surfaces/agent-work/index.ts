import { z } from "zod";
import {
  experimentIdSchema,
  issueKeySchema,
  pageSize,
  timestampSchema,
} from "../../../shared/contract";
import { defineRoute, HttpError, type Route, type RouteContext } from "../../http";
import type { WriteGeneration } from "../../model";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { SurfaceDependencies } from "../../surface-modules";
import { detailSchema, sections, summarySchema } from "./contract";
import { AgentWorkRead, type EventFilter, type Focus, presentEvent } from "./read";
import type { AgentWorkKeys } from "./source";
import { refresh as refreshSource, migrations as sourceMigrations } from "./storage";
import { publishSummaries, readPreparedSummary, summaryMigration } from "./summary-snapshot";

export const migrations = [...sourceMigrations, summaryMigration];

/** Publishes prepared summaries in the same transaction as their evidence. */
export function refresh(store: StoreReader) {
  const [source] = refreshSource(store);
  return [
    {
      async prepare(
        cut: ReadCut,
        signal: AbortSignal,
        keys?: AgentWorkKeys
      ): Promise<WriteGeneration> {
        const write = await source.prepare(cut, signal, keys);
        if (keys === undefined) return write;
        return (db, generation) => {
          write(db, generation);
          publishSummaries(db, generation, cut.from, cut.to);
          return undefined;
        };
      },
    },
  ] as const;
}

const focusParameters = [
  { name: "issue", description: "Focus on this issue inside the selected scope." },
  { name: "experimentId", description: "Focus on this experiment inside the selected scope." },
  { name: "host", description: "The host of the selected session. Supply session as well." },
  { name: "session", description: "The selected session ID. Supply host as well." },
];
const detailParameters = [
  ...focusParameters,
  {
    name: "section",
    required: true,
    description: `Evidence type. Choose ${sections.options.join(", ")}.`,
  },
  { name: "generation", required: true, description: "The generation from the summary receipt." },
  { name: "bucketFrom", description: "The start of a message window in UTC, inclusive." },
  { name: "bucketTo", description: "The end of a message window in UTC, exclusive." },
  { name: "sender", description: "The sender label from the summary or message evidence." },
  { name: "name", description: "The command kind or model name from the summary." },
  cursorParameter,
];
const position = z.tuple([z.int(), identifier, identifier, identifier]);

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

export function routes({ model }: SurfaceDependencies): Route[] {
  return [
    defineRoute({
      path: "/api/agent-work",
      experiments: true,
      schema: summarySchema,
      parameters: focusParameters,
      summary: "Read tool calls, model activity, subagents, received messages, and compactions.",
      handle(context) {
        const focus = readFocus(context);
        return withSelection(model, context.selection, (read) =>
          new AgentWorkRead(model.db, read, focus).summary(
            readPreparedSummary(model.db, read, focus)
          )
        );
      },
    }),
    defineRoute({
      path: "/api/agent-work/detail",
      experiments: true,
      schema: detailSchema,
      parameters: detailParameters,
      summary: "Read evidence for an agent activity measure, with a cursor for the next page.",
      handle(context) {
        const focus = readFocus(context);
        const filter = readFilter(context.url);
        const generation = param(context.url, "generation", identifier, true);
        return withPage(
          model,
          context,
          position,
          [JSON.stringify(focus), JSON.stringify(filter)],
          ({ read, after, page }) => {
            const reader = new AgentWorkRead(model.db, read, focus);
            return {
              receipt: reader.receipt,
              events: page(
                reader.events(filter, after, pageSize + 1),
                ({ at, host, session, id }) => [at, host, session, id],
                presentEvent
              ),
            };
          },
          generation
        );
      },
    }),
  ];
}
