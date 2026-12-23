import { wireJson } from "../../shared/wire-time";
import type { Route } from "../routes";
import type { Store } from "../store";
import { type DependencyRecord, type OpenDependencies, openDependencies } from "./dependencies";
import {
  forecastThroughput,
  issueState,
  type ThroughputForecast,
  type ThroughputRecord,
} from "./throughput";
import {
  type CohortRow,
  estimate,
  minimumSamples,
  type OpenIssueDuration,
  type TreeRangeUnavailable,
} from "./when-done-model";

const durationsSql = await Bun.file(
  new URL("../sql/when-done/durations.sql", import.meta.url)
).text();

const throughputSql = await Bun.file(
  new URL("../sql/when-done/throughput.sql", import.meta.url)
).text();

const dependenciesSql = await Bun.file(
  new URL("../sql/when-done/dependencies.sql", import.meta.url)
).text();

export async function readThroughput(
  store: Store,
  keys: string[],
  atMs: number,
  signal?: AbortSignal
) {
  const projects = new Set(keys.map((key) => key.slice(0, key.lastIndexOf("-"))));
  const project = projects.size === 1 ? (projects.values().next().value ?? "") : "";
  const rows = await store.query<ThroughputRecord>(
    "when-done/throughput",
    throughputSql,
    { keys, atMs, project },
    { limit: 20_000, signal }
  );
  const observed = rows[0]?.project_observed_ms;
  return forecastThroughput(rows, atMs, project && observed != null ? Number(observed) : null);
}

export interface WhenDoneResponse {
  readAt: number;
  minimumSamples: number;
  treeRangeMs: [number, number] | null;
  treeRangeUnavailable: TreeRangeUnavailable | null;
  issues: OpenIssueDuration[];
  throughput: ThroughputForecast & { matchesScope: boolean; ignoredBlockedIssues: number };
  dependencies: OpenDependencies;
}

export const whenDoneRoute: Route = {
  method: "GET",
  path: "/api/when-done",
  async handle({ request, url, store, tree }) {
    const scope = await tree(store, url.searchParams, request.signal);
    const keys = scope.nodes.map(({ key }) => key);
    const at = Date.now();
    const rows = await store.query<CohortRow>(
      "when-done/durations",
      durationsSql,
      { keys, atMs: at },
      {
        limit: 2000,
        signal: request.signal,
      }
    );
    const history = new Map(rows.map((row) => [row.issue_key, row]));
    const open = scope.nodes
      .filter((node) => issueState(node.status) === "open")
      .map(
        (node) =>
          history.get(node.key) ?? {
            issue_key: node.key,
            title: node.title,
            status: node.status,
            project: node.key.split("-")[0] ?? "",
            issue_type: "unknown",
            first_claim_ms: null,
            durations: [],
          }
      );
    const throughput = await readThroughput(store, keys, at, request.signal);
    const matchesScope =
      throughput.scopeCount === keys.length &&
      throughput.unobservedCount === 0 &&
      throughput.openCount === open.length;
    const recorded = await store.query<DependencyRecord>(
      "when-done/dependencies",
      dependenciesSql,
      { keys, atMs: at },
      { limit: 2000, signal: request.signal }
    );
    const dependencies = openDependencies(
      new Map(scope.nodes.map(({ key, status }) => [key, status])),
      recorded
    );
    return wireJson("/api/when-done", {
      readAt: Date.now(),
      minimumSamples,
      ...estimate(open, at),
      dependencies,
      throughput: {
        ...throughput,
        matchesScope,
        ignoredBlockedIssues: dependencies.blockedCount,
        rangeMs: matchesScope ? throughput.rangeMs : null,
      },
    } satisfies WhenDoneResponse);
  },
};
