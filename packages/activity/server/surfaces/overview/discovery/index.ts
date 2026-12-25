import { Database, SQLiteError } from "bun:sqlite";
import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { z } from "zod";
import { timestampSchema } from "../../../../shared/contract";
import { defineRoute, HttpError } from "../../../http";
import type { ReadModel } from "../../../model";
import { belongingPeriods } from "../../../model/session-spans";
import { identifier, param } from "../../../pages";
import {
  type Bindings,
  experimentScopeSql,
  type SelectionRead,
  staleGeneration,
  withSelection,
} from "../../../selection";
import {
  type Discovery,
  type DiscoveryLead,
  type DiscoveryScan,
  discoveryCheckSchema,
  discoveryDecisionInputSchema,
  discoveryDecisionSchema,
  discoveryPageSize,
  discoverySchema,
} from "./contract";
import { latestLeads, latestScan, saveDecision } from "./storage";

const pagePath = "/api/overview/discovery";
const unknown = (detail: string): Discovery => ({
  state: "not_scanned",
  detail,
  scan: null,
  pending: null,
  leads: [],
  next: null,
});
const cursorSchema = z.tuple([identifier, identifier, identifier, identifier]);
const generationParameter = {
  name: "generation",
  description: "Require the named read model generation.",
};
const observationParameter = {
  name: "observedAt",
  description: "Require a scan at or before this source observation cutoff.",
};

type Cursor = z.infer<typeof cursorSchema>;
type ReadOptions = { dbPath?: string; observedAt?: number; cursor?: Cursor };

function invalidCursor(): HttpError {
  return new HttpError(
    400,
    "invalid_cursor",
    "Use the cursor from the previous page of the same selection."
  );
}

function parseCursor(opaque: string): Cursor {
  let value: unknown;
  try {
    value = JSON.parse(Buffer.from(opaque, "base64url").toString("utf8"));
  } catch {
    throw invalidCursor();
  }
  const cursor = cursorSchema.safeParse(value);
  if (!cursor.success) throw invalidCursor();
  return cursor.data;
}

function matches({ from, to }: SelectionRead, scan: DiscoveryScan, observedAt: number) {
  const end = Date.parse(scan.to);
  return end <= to && end > from && Date.parse(scan.observedAt) <= observedAt;
}

function scopedLeads(model: ReadModel, read: SelectionRead, rows: DiscoveryLead[]) {
  const candidates = rows.filter(({ occurredAt }) => {
    const time = Date.parse(occurredAt);
    return time >= read.from && time < read.to;
  });
  if (candidates.length === 0) return [];
  const { scope } = read.receipt;
  const leads = JSON.stringify(
    candidates.map(({ id, host, sessionId, issueKeys }) => ({ id, host, sessionId, issueKeys }))
  );
  const keys = model.db
    .query<{ id: string; issue: string }, Bindings>(`WITH ${
      scope.kind === "experiments" ? "scoped AS (SELECT issue_key FROM issues)" : read.scoped
    }, candidates AS (
      SELECT lead.id, lead.host, lead.session, issue.value AS issue FROM (
        SELECT json_extract(value, '$.id') AS id, json_extract(value, '$.host') AS host,
          json_extract(value, '$.sessionId') AS session, json_extract(value, '$.issueKeys') AS keys
        FROM json_each($candidates)
      ) AS lead JOIN json_each(lead.keys) AS issue
    ), periods AS (${belongingPeriods(
      `SELECT m.* FROM memberships m JOIN candidates c
        ON m.issue_key = c.issue AND m.host = c.host AND m.session_id = c.session`,
      "issue"
    )})
    SELECT c.id, c.issue FROM candidates c JOIN scoped s ON s.issue_key = c.issue
    WHERE c.host IS NULL OR EXISTS (SELECT 1 FROM periods p WHERE p.issue_key = c.issue
      AND p.host = c.host AND p.session_id = c.session AND p.from_at < $to AND p.to_at > $from)`)
    .all({ ...read.bindings, candidates: leads });
  const byLead = new Map<string, string[]>();
  for (const { id, issue } of keys) {
    const existing = byLead.get(id);
    if (existing) existing.push(issue);
    else byLead.set(id, [issue]);
  }
  if (scope.kind === "experiments") {
    const { members, bindings } = experimentScopeSql(scope, read.from, read.to);
    const inSet = new Set(
      model.db
        .query<{ id: string }, Bindings>(`WITH ${members}
        SELECT json_extract(lead.value, '$.id') AS id FROM json_each($candidates) AS lead
        WHERE EXISTS (SELECT 1 FROM scoped_experiment_members m
          WHERE m.host = json_extract(lead.value, '$.host')
            AND m.session_id = json_extract(lead.value, '$.sessionId'))`)
        .all({ ...bindings, candidates: leads })
        .map(({ id }) => id)
    );
    return candidates.flatMap((row) =>
      inSet.has(row.id) ? [{ ...row, issueKeys: byLead.get(row.id) ?? [] }] : []
    );
  }
  const all = scope.kind === "all";
  return candidates.flatMap((row) => {
    const issueKeys = byLead.get(row.id) ?? [];
    return all || issueKeys.length ? [{ ...row, issueKeys }] : [];
  });
}

/**
 * The saved Discovery leads of the selection, pending leads first, one page at a time.
 * A lead belongs to an issue scope through an issue the read model ties to its session, and to an
 * experiment set through its session; a lead with no session belongs to no experiment set.
 * The pending count is known when the scan ran every current check and each one finished under its
 * limit, also when the scan read an earlier generation or another window; `detail` then says so,
 * and `scan.finishedAt` dates the count.
 * A continuation from another generation, from another scan or after a decision changed the order
 * answers 409 `stale_generation`; one from another selection or observation time answers 400
 * `invalid_cursor`.
 */
export function readDiscovery(
  model: ReadModel,
  read: SelectionRead,
  options: ReadOptions = {}
): Discovery {
  const observedAt = options.observedAt ?? read.observedAt;
  const { generation, scope } = read.receipt;
  const selection = createHash("sha256")
    .update(JSON.stringify([pagePath, scope, read.from, read.to, observedAt]))
    .digest("hex");
  const { cursor } = options;
  if (cursor && cursor[0] !== generation) throw staleGeneration();
  if (cursor && cursor[1] !== selection) throw invalidCursor();
  const missing = (detail: string): Discovery => {
    if (cursor) throw staleGeneration();
    return unknown(detail);
  };
  const dbPath = options.dbPath ?? process.env.ACTIVITY_DISCOVERY_DB;
  if (!dbPath) return missing("Discovery has no configured scan database.");
  if (!existsSync(dbPath)) return missing("No Discovery scan has finished.");
  try {
    using db = new Database(dbPath, { readonly: true });
    return db.transaction((): Discovery => {
      const scan = latestScan(db);
      if (!scan) return missing("No Discovery scan has finished.");
      if (!matches(read, scan, observedAt))
        return missing("No saved Discovery scan matches this selection and observation cutoff.");
      const rows = scopedLeads(model, read, latestLeads(db));
      const open = ({ decision, controllerResponse }: DiscoveryLead) =>
        decision === null && controllerResponse === null;
      const pending = rows.filter(open);
      const ordered = pending.concat(rows.filter((row) => !open(row)));
      const incomplete = scan.checks.some(({ capped, error }) => capped || error !== null);
      const unrun = discoveryCheckSchema.options.some(
        (check) => !scan.checks.some((receipt) => receipt.check === check)
      );
      const list = createHash("sha256")
        .update(JSON.stringify([scan.finishedAt, ordered.map(({ id }) => id)]))
        .digest("hex");
      let start = 0;
      if (cursor) {
        if (cursor[2] !== list) throw staleGeneration();
        start = ordered.findIndex(({ id }) => id === cursor[3]) + 1;
        if (start === 0) throw invalidCursor();
      }
      const leads = ordered.slice(start, start + discoveryPageSize);
      const last = leads.at(-1);
      const otherWindow = Date.parse(scan.from) !== read.from || Date.parse(scan.to) !== read.to;
      const reasons = [
        incomplete && "Some Discovery checks failed or reached their result limit.",
        unrun && "The last Discovery scan did not run every current check.",
        scan.generation !== generation &&
          "These leads come from a scan of an earlier read model generation.",
        otherWindow &&
          `The Discovery scan covered ${scan.from} to ${scan.to}, not the whole selected window.`,
      ].filter((reason): reason is string => typeof reason === "string");
      return {
        state: incomplete || unrun || otherWindow ? "partial" : "complete",
        detail: reasons.length ? reasons.join(" ") : null,
        scan,
        pending: incomplete || unrun ? null : pending.length,
        leads,
        next:
          last && start + leads.length < ordered.length
            ? Buffer.from(JSON.stringify([generation, selection, list, last.id])).toString(
                "base64url"
              )
            : null,
      };
    })();
  } catch (cause) {
    if (!(cause instanceof SQLiteError)) throw cause;
    return missing("The Discovery scan database could not be read.");
  }
}

export function discoveryPageRoute(model: ReadModel, dbPath = process.env.ACTIVITY_DISCOVERY_DB) {
  return defineRoute({
    path: pagePath,
    summary: "Read the next page of saved Discovery leads for the selection.",
    schema: discoverySchema,
    experiments: true,
    parameters: [
      generationParameter,
      observationParameter,
      {
        name: "cursor",
        description:
          "Use the previous page's next cursor with the same selection and observation cutoff.",
      },
    ],
    handle({ url, selection }) {
      const opaque = param(url, "cursor", identifier);
      const cursor = opaque === undefined ? undefined : parseCursor(opaque);
      const generation = param(url, "generation", identifier);
      const before = param(url, "observedAt", timestampSchema);
      return withSelection(
        model,
        selection,
        (read) => {
          const observedAt = before === undefined ? read.observedAt : Date.parse(before);
          if (observedAt > read.observedAt)
            throw new HttpError(
              409,
              "observation_not_ready",
              "The read model has not reached that observation time."
            );
          return readDiscovery(model, read, { dbPath, cursor, observedAt });
        },
        generation ?? cursor?.[0]
      );
    },
  });
}

/** Records the edge caller's decision on a lead of the selection. A lead keeps its first
 * decision: a second one answers 409 `already_decided`. */
export function discoveryDecisionRoute(
  model: ReadModel,
  dbPath = process.env.ACTIVITY_DISCOVERY_DB
) {
  return defineRoute({
    path: "/api/overview/discovery/decision",
    method: "POST",
    summary: "Confirm or dismiss a Discovery lead in the selection.",
    schema: discoveryDecisionSchema,
    requestSchema: discoveryDecisionInputSchema,
    experiments: true,
    parameters: [generationParameter, observationParameter],
    async handle({ request, url, caller, selection, signal }) {
      if (
        request.headers.get("content-type")?.split(";", 1)[0]?.trim().toLowerCase() !==
        "application/json"
      )
        throw new HttpError(400, "invalid_decision", "Send the decision as JSON.");
      const body = request.body?.getReader();
      let raw: unknown;
      if (body) {
        const decoder = new TextDecoder();
        let text = "";
        let bytes = 0;
        try {
          for (;;) {
            const { done, value } = await body.read();
            if (done) break;
            signal.throwIfAborted();
            bytes += value.byteLength;
            if (bytes > 8192)
              throw new HttpError(400, "invalid_decision", "The decision is too large.");
            text += decoder.decode(value, { stream: true });
          }
          try {
            raw = JSON.parse(text + decoder.decode());
          } catch {
            raw = null;
          }
        } finally {
          await body.cancel();
        }
      }
      const input = discoveryDecisionInputSchema.safeParse(raw);
      if (!input.success)
        throw new HttpError(
          400,
          "invalid_decision",
          "Specify a lead and a decision. Include a reason to dismiss a lead."
        );
      if (!dbPath || !existsSync(dbPath))
        throw new HttpError(
          503,
          "discovery_unavailable",
          "No Discovery scan database is available."
        );
      const generation = param(url, "generation", identifier);
      const before = param(url, "observedAt", timestampSchema);
      signal.throwIfAborted();
      return withSelection(
        model,
        selection,
        (read) => {
          const observedAt = before === undefined ? read.observedAt : Date.parse(before);
          if (observedAt > read.observedAt)
            throw new HttpError(
              409,
              "observation_not_ready",
              "The read model has not reached that observation time."
            );
          using db = new Database(dbPath, { readwrite: true });
          db.exec("PRAGMA busy_timeout = 250; PRAGMA foreign_keys = ON;");
          return db
            .transaction(() => {
              const scan = latestScan(db);
              if (
                !scan ||
                !matches(read, scan, observedAt) ||
                scopedLeads(model, read, latestLeads(db, input.data.leadId)).length === 0
              ) {
                throw new HttpError(
                  404,
                  "lead_not_found",
                  "The saved scan has no such lead in this selection."
                );
              }
              const decision = saveDecision(db, input.data, caller);
              if (!decision)
                throw new HttpError(
                  409,
                  "already_decided",
                  "This lead already has a decision. Reload the page to see it."
                );
              return decision;
            })
            .immediate();
        },
        generation
      );
    },
  });
}
