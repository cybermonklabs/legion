import type { Route } from "../routes";
import {
  type CohortRow,
  estimate,
  minimumSamples,
  type OpenIssueDuration,
} from "./when-done-model";

const durationsSql = await Bun.file(
  new URL("../sql/when-done/durations.sql", import.meta.url)
).text();

const finished = ["done", "canceled", "cancelled", "closed"];

export interface WhenDoneResponse {
  readAt: number;
  minimumSamples: number;
  treeRangeMs: [number, number] | null;
  issues: OpenIssueDuration[];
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
      .filter((node) => !finished.includes(node.status))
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
    return Response.json({
      readAt: Date.now(),
      minimumSamples,
      ...estimate(open, at),
    } satisfies WhenDoneResponse);
  },
};
