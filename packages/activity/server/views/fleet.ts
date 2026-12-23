import { realpath, stat } from "node:fs/promises";
import { homedir, hostname } from "node:os";
import { basename, resolve, sep } from "node:path";
import { z } from "zod";
import type { FleetActivity, FleetCall, FleetReading, FleetUsage } from "../../shared/fleet";
import type { SessionTie } from "../../shared/types";
import { wireJson } from "../../shared/wire-time";
import { RequestError, type Route } from "../routes";
import type { QueryParams } from "../store";
import { type LastCallRow, readCallEvidence } from "./fleet-call";
import { buildFleet, type FleetSession } from "./fleet-model";
import { readCommand, readRoster } from "./fleet-runtime";

const minute = 60_000;
const limit = 20_001;
const batchSize = 1_000;
const callBatchSize = 24;
const [lineageSql, activitySql, claimsSql, starterSql, spendSql, frontiersSql, lastCallSql] =
  await Promise.all([
    Bun.file(new URL("../sql/fleet/lineage.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/activity.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/claims.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/starter.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/spend.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/frontiers.sql", import.meta.url)).text(),
    Bun.file(new URL("../sql/fleet/last-call.sql", import.meta.url)).text(),
  ] as const);

const bounds = z.object({
  at: z.iso.datetime({ offset: true }).optional(),
  hours: z.coerce.number().int().min(1).max(168).default(24),
  quiet: z.coerce.number().int().min(1).max(10_080).default(60),
});

const typedQuery = z.object({
  predicate: z.string().startsWith("(kind = 'user' AND role = 'user'"),
  params: z.record(z.string(), z.union([z.string(), z.array(z.string())])),
});

// Ask the installed query tool for its terminal-message predicate. Dispatch and dashboard envelopes are not launch messages.
const loadTyped = `
import json
from transcript_store.tq import _typed, _PLAIN_USER, HUMAN_PARAMS
where = _PLAIN_USER + " AND session_id IN {ids:Array(String)} AND ts <= cutoff"
print(json.dumps({"predicate": _typed(where), "params": HUMAN_PARAMS}))
`;
let typed: z.infer<typeof typedQuery> | undefined;
async function readTyped(signal: AbortSignal) {
  if (typed) return typed;
  const tq = Bun.which("tq");
  const interpreter =
    process.env.ACTIVITY_FLEET_TQ_PYTHON ||
    (tq
      ? (await Bun.file(tq).text()).split("\n", 1)[0]?.match(/^#!(\/[^\s]+\/python[\d.]*)$/)?.[1]
      : undefined);
  if (!interpreter) throw new Error("Transcript query tool interpreter not found.");
  const result = typedQuery.parse(
    JSON.parse(await readCommand([resolve(interpreter), "-c", loadTyped], signal))
  );
  typed = result;
  return result;
}

interface LineageRow extends FleetSession {
  titleKey: string;
  folderKey: string;
  recordedAt: number | null;
  recordedHost: string;
}

interface ImportRow {
  placementHost: string;
  at: number | null;
  source: "records" | "load";
  loadedAt: number | null;
  id: string;
  path: string;
  covered: boolean | number;
}

async function newerLocalFile(row: ImportRow, root: string) {
  if (row.loadedAt === null) return false;
  if (!row.path.startsWith(`${root}${sep}`) || !basename(row.path).endsWith(`_${row.id}.jsonl`))
    return false;
  const path = await realpath(row.path).catch(() => null);
  if (!path?.startsWith(`${root}${sep}`)) return false;
  const file = await stat(path).catch(() => null);
  return file?.isFile() === true && file.mtimeMs > Number(row.loadedAt);
}

export const fleetRoute: Route = {
  method: "GET",
  path: "/api/fleet",
  async handle({ request, url, store }) {
    const query = bounds.safeParse({
      at: url.searchParams.get("at") ?? undefined,
      hours: url.searchParams.get("hours") ?? undefined,
      quiet: url.searchParams.get("quiet") ?? undefined,
    });
    if (!query.success)
      throw new RequestError(
        400,
        "Choose a valid moment, window (1–168 hours), and activity threshold."
      );
    const now = Date.now();
    const cutoff = query.data.at ? Date.parse(query.data.at) : null;
    if (cutoff !== null && cutoff > now)
      throw new RequestError(400, "Choose a moment that has already passed.");
    const { roster, coverage, podStarts } = await readRoster(cutoff, request.signal);
    const readAt = Date.now();
    const to = cutoff ?? readAt;
    const from = to - query.data.hours * 60 * minute;
    const live = roster.map(({ id }) => id);
    const sessions = new Map<string, LineageRow>();
    const people = new Set<string>();
    const activity = new Map<string, FleetActivity>();
    const lastCalls = new Map<string, FleetCall>();
    const ties = new Map<string, SessionTie[]>();
    const usage = new Map<string, FleetUsage>();
    const hosts = new Map(roster.map(({ host, kind }) => [host, kind]));
    const imports = new Map<string, { at: number; covered: Set<string> }>();
    const frontierEvidence = new Map<
      string,
      { at: number; source: "records" | "load" | "session" }
    >();
    const newerLocalFiles = new Set<string>();
    const read = <Row>(name: string, statement: string, params: QueryParams) => {
      request.signal.throwIfAborted();
      return store.query<Row>(
        `fleet/${name}`,
        statement,
        { to, from, limit, ...params },
        { limit, signal: request.signal }
      );
    };

    if (live.length) {
      try {
        const seen = new Set<string>();
        let ids = live;
        for (let depth = 0; ids.length; depth++) {
          if (depth === 32) throw new Error("Too many ancestor levels.");
          for (const id of ids) seen.add(id);
          const page = await read<LineageRow>("ancestors", lineageSql, { ids, parents: [] });
          ids = [];
          for (const session of page) {
            sessions.set(session.id, session);
            if (session.parentId && !seen.has(session.parentId)) {
              seen.add(session.parentId);
              ids.push(session.parentId);
            }
          }
        }
        let parents = [...seen];
        for (let depth = 0; parents.length; depth++) {
          if (depth === 32 || seen.size >= limit) throw new Error("Too many descendant records.");
          const frontier = parents;
          parents = [];
          // ClickHouse limits the size of a single form parameter, not just the result.
          for (let offset = 0; offset < frontier.length; offset += batchSize) {
            const page = await read<LineageRow>("descendants", lineageSql, {
              ids: [],
              parents: frontier.slice(offset, offset + batchSize),
            });
            for (const session of page) {
              sessions.set(session.id, session);
              if (!seen.has(session.id)) {
                seen.add(session.id);
                parents.push(session.id);
              }
            }
            if (page.length >= limit || seen.size >= limit)
              throw new Error("Too many descendant records.");
          }
        }
      } catch {
        request.signal.throwIfAborted();
        coverage.push("Some launch links could not be read. Tree counts are partial.");
      }
      const candidates = roster
        .filter(({ id, fan }) => !fan && sessions.has(id) && !sessions.get(id)?.parentId)
        .map(({ id }) => id);
      if (candidates.length) {
        try {
          const { predicate, params } = await readTyped(request.signal);
          const found = await read<{ id: string }>(
            "starter",
            starterSql.replace("/* tq:typed */", () => predicate),
            { ids: candidates, ...params }
          );
          for (const { id } of found) people.add(id);
        } catch {
          request.signal.throwIfAborted();
          coverage.push("Evidence about the first message could not be read.");
        }
      }
      try {
        for (const { id, at, label, sourceHost } of await read<
          FleetActivity & { id: string; sourceHost: string }
        >("activity", activitySql, { ids: live }))
          activity.set(id, { at: Number(at), label, host: sourceHost });
      } catch {
        request.signal.throwIfAborted();
        coverage.push("Transcript activity could not be read. The quiet count is not recorded.");
      }
      let callReadFailed = false;
      // Command payloads are much larger than the other transcript fields.
      for (let offset = 0; offset < live.length; offset += callBatchSize) {
        try {
          const page = await read<LastCallRow>("last-call", lastCallSql, {
            ids: live.slice(offset, offset + callBatchSize),
          });
          for (const row of page) lastCalls.set(row.id, readCallEvidence(row));
        } catch {
          request.signal.throwIfAborted();
          callReadFailed = true;
        }
      }
      if (callReadFailed)
        coverage.push("Some last tool calls and repeat counts could not be read.");
      try {
        const readouts = await read<ImportRow>("frontiers", frontiersSql, {
          ids: live,
          hosts: [...hosts.keys()],
        });
        const localRoot = resolve(homedir(), ".omp/agent/sessions");
        const localHost = hostname();
        const nativeChecks: Promise<void>[] = [];
        for (const row of readouts) {
          if (row.at === null) continue;
          frontierEvidence.set(row.placementHost, { at: Number(row.at), source: row.source });
          let host = imports.get(row.placementHost);
          if (!host && row.source === "records") {
            host = { at: Number(row.at), covered: new Set() };
            imports.set(row.placementHost, host);
          }
          if (!row.id) continue;
          if (row.covered) host?.covered.add(row.id);
          if (cutoff === null && row.placementHost === localHost)
            nativeChecks.push(
              newerLocalFile(row, localRoot).then((newer) => {
                if (newer) newerLocalFiles.add(row.id);
              })
            );
        }
        await Promise.all(nativeChecks);
      } catch {
        request.signal.throwIfAborted();
        coverage.push("Import frontiers could not be read. Activity gaps are not recorded.");
      }
      for (const id of live) {
        const session = sessions.get(id);
        const direct = session?.titleKey || session?.folderKey;
        if (direct)
          ties.set(id, [
            {
              sessionId: id,
              issueKey: direct,
              level: "direct",
              source: session?.titleKey ? "Legion session title" : "Legion working folder",
            },
          ]);
      }
      try {
        const claims = await read<Pick<SessionTie, "sessionId" | "issueKey">>("claims", claimsSql, {
          ids: live,
        });
        if (claims.length === limit)
          coverage.push("The Dispatch claim read reached its limit. Some ties may be missing.");
        for (const claim of claims) {
          const existing = ties.get(claim.sessionId) ?? [];
          if (existing.some(({ issueKey }) => issueKey === claim.issueKey)) continue;
          existing.push({ ...claim, level: "claim", source: "Dispatch claim" });
          ties.set(claim.sessionId, existing);
        }
      } catch {
        request.signal.throwIfAborted();
        coverage.push("Dispatch claims could not be read. Only direct issue ties are shown.");
      }
      if (sessions.size && [...sessions.values()].some(({ parentId }) => parentId)) {
        try {
          const ids = [...sessions.keys()];
          for (let offset = 0; offset < ids.length; offset += batchSize) {
            const page = await read<FleetUsage & { id: string }>("spend", spendSql, {
              ids: ids.slice(offset, offset + batchSize),
            });
            for (const { id, usd, priced, unpriced } of page)
              usage.set(id, {
                usd: Number(usd),
                priced: Number(priced),
                unpriced: Number(unpriced),
              });
          }
        } catch {
          request.signal.throwIfAborted();
          coverage.push("Some model spend estimates could not be read.");
        }
      }
    }
    const podRecords = new Map<string, { at: number; startedAt: number; sourceHost: string }>();
    for (const { id, host, kind } of roster) {
      const startedAt = podStarts.get(id);
      const record = sessions.get(id);
      const recordedAt = record?.recordedAt;
      if (
        kind !== "pod" ||
        startedAt === undefined ||
        recordedAt == null ||
        Number(recordedAt) < startedAt
      )
        continue;
      const known = frontierEvidence.get(host);
      // A session record can date the pod's visible evidence, but cannot prove its import covered other files.
      if (!known || (known.source === "session" && known.at < Number(recordedAt)))
        frontierEvidence.set(host, { at: Number(recordedAt), source: "session" });
      if ((!known || known.source === "session") && record?.recordedHost)
        podRecords.set(id, { at: Number(recordedAt), startedAt, sourceHost: record.recordedHost });
    }
    const response: FleetReading = {
      readAt,
      from,
      to,
      historical: cutoff !== null,
      coverage,
      frontiers: [...hosts].map(([host, kind]) => ({
        host,
        kind,
        at: frontierEvidence.get(host)?.at ?? null,
        source: frontierEvidence.get(host)?.source ?? null,
      })),
      ...buildFleet({
        to,
        hours: query.data.hours,
        dispatchOrigin: process.env.ACTIVITY_DISPATCH_URL,
        imports,
        podRecords,
        newerLocalFiles,
        quietMs: query.data.quiet * minute,
        roster,
        sessions: [...sessions.values()],
        people,
        activity,
        lastCalls,
        ties,
        usage,
      }),
    };
    return wireJson("/api/fleet", response);
  },
};
