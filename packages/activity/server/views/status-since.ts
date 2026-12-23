import { z } from "zod";
import { wireJson } from "../../shared/wire-time";
import { RequestError, type Route } from "../routes";
import type { Store } from "../store";

const dispatchSql = await Bun.file(
  new URL("../sql/status-since/dispatch.sql", import.meta.url)
).text();
const pullsSql = await Bun.file(new URL("../sql/status-since/pulls.sql", import.meta.url)).text();

export interface StatusRecord {
  kind: "checkpoint" | "ask" | "state" | "comment";
  issue_key: string;
  id: string;
  at: number;
  label: string;
  previous: string;
}

export interface StatusChange {
  issue: string;
  from: string;
  to: string;
  time: number;
  link: string;
}

export interface PullRecord {
  repo: string;
  number: number;
  current_issue: string;
  merged_issue: string;
  merged_at_ms: number | null;
  opened_at_ms: number | null;
  recorded_at_ms: number | null;
  title: string;
  state: string;
  draft: 0 | 1;
}

export interface StatusSinceResponse {
  readAt: number;
  since: number | null;
  checkpoint: StatusRecord | null;
  changes: StatusChange[];
  asks: StatusRecord[];
  comments: StatusRecord[];
  merged: PullRecord[];
  open: PullRecord[];
  unknown: PullRecord[];
}

export async function readPulls(store: Store, keys: string[], toMs: number, signal: AbortSignal) {
  const records = await store.query<PullRecord>(
    "status-since/pulls",
    pullsSql,
    { keys, toMs },
    { limit: 2001, signal }
  );
  if (records.length > 2000)
    throw new RequestError(422, "More than 2,000 pull requests match. Choose a smaller tree.");
  return records.map((row) => ({
    ...row,
    number: Number(row.number),
    merged_at_ms: row.merged_at_ms == null ? null : Number(row.merged_at_ms),
    opened_at_ms: row.opened_at_ms == null ? null : Number(row.opened_at_ms),
    recorded_at_ms: row.recorded_at_ms == null ? null : Number(row.recorded_at_ms),
  }));
}

export const statusSinceRoute: Route = {
  method: "GET",
  path: "/api/status-since",
  async handle({ request, url, store, tree }) {
    const toMs = Date.now();
    const requested = url.searchParams.get("since");
    const parsed =
      requested === null ? null : z.iso.datetime({ offset: true }).safeParse(requested);
    if (parsed && !parsed.success)
      throw new RequestError(400, "Use an ISO date and time for the check-in.");
    const chosen = parsed?.success ? Date.parse(parsed.data) : null;
    if (chosen !== null && (chosen <= 0 || chosen > toMs))
      throw new RequestError(400, "Choose a check-in between 1970 and now.");
    const scope = await tree(store, url.searchParams, request.signal);
    const keys = scope.nodes.map(({ key }) => key);
    const operator = process.env.ACTIVITY_CHECKPOINT_ACTOR ?? "";
    const rows = await store.query<StatusRecord>(
      "status-since/dispatch",
      dispatchSql,
      {
        keys,
        toMs,
        fromMs: chosen ?? 0,
        operator,
      },
      { limit: 2001, signal: request.signal }
    );
    if (rows.length > 2000)
      throw new RequestError(
        422,
        "More than 2,000 status records match. Choose a later check-in or smaller tree."
      );
    const records = rows.map((row) => ({ ...row, at: Number(row.at) }));
    const pulls = await readPulls(store, keys, toMs, request.signal);
    const keySet = new Set(keys);
    const checkpoint = records.find(({ kind }) => kind === "checkpoint") ?? null;
    const since = chosen ?? checkpoint?.at ?? null;
    const dispatch = process.env.ACTIVITY_DISPATCH_URL;
    return wireJson("/api/status-since", {
      readAt: Date.now(),
      since,
      checkpoint,
      changes: records
        .filter(({ kind }) => kind === "state")
        .map((row) => ({
          issue: row.issue_key,
          from: row.previous,
          to: row.label,
          time: row.at,
          link: dispatch
            ? new URL(`issues/${row.issue_key}`, dispatch).href
            : `dispatch://${row.issue_key}`,
        })),
      asks: records.filter(({ kind }) => kind === "ask"),
      comments: records.filter(({ kind }) => kind === "comment"),
      merged: pulls.filter(
        (p) =>
          since !== null &&
          p.merged_at_ms !== null &&
          p.merged_at_ms > since &&
          keySet.has(p.merged_issue)
      ),
      open: pulls.filter((p) => keySet.has(p.current_issue) && p.state === "open"),
      unknown: pulls.filter((p) => keySet.has(p.current_issue) && !p.state),
    } satisfies StatusSinceResponse);
  },
};
