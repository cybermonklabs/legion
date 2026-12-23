import { expect, test } from "bun:test";
import type { QueryParams, Store } from "../store";
import { type RoundsResponse, roundsRoute } from "./rounds";
import type { RoundReceipt } from "./rounds-model";
import type { PullRecord } from "./status-since";

const to = "2026-12-23T05:00:00.000Z";
const from = "2026-12-23T04:00:00.000Z";
const oldRound: RoundReceipt = {
  repo: "example/project",
  number: 1,
  id: "41",
  kind: "review",
  label: "Reviewer",
  verdict: "approved",
  revision: "head",
  workflow: "",
  run_id: null,
  attempt: null,
  at: Date.parse("2026-12-22T04:00:00Z"),
  started_at_ms: null,
  ended_at_ms: null,
  source: "https://github.com/example/project/pull/1#pullrequestreview-41",
};
const pulls: PullRecord[] = [1, 2].map((number) => ({
  repo: "example/project",
  number,
  current_issue: "DEMO-1",
  title: `Pull ${number}`,
  merged_issue: "",
  merged_at_ms: null,
  opened_at_ms: null,
  recorded_at_ms: number,
  state: "open",
  draft: number === 2 ? 1 : 0,
}));
const store: Store = {
  async query<Row>(name: string, _sql: string, params: QueryParams = {}) {
    if (name === "status-since/pulls") return pulls as Row[];
    return Array.isArray(params.numbers) &&
      params.numbers.includes(1) &&
      Number(params.fromMs) <= oldRound.at
      ? ([oldRound] as Row[])
      : [];
  },
};

async function load(extra: string) {
  const url = new URL(`http://localhost/api/rounds?from=${from}&to=${to}${extra}`);
  const result = await roundsRoute.handle({
    url,
    request: new Request(url),
    store,
    tree: async () => ({
      root: "DEMO-1",
      relatedRoots: [],
      nodes: [{ key: "DEMO-1", title: "Demo", status: "todo", parentKey: null, children: [] }],
    }),
  });
  return result.json() as Promise<RoundsResponse>;
}

test("defaults to the credited pull with a round even when a newer draft has none", async () => {
  const response = await load("");
  expect(response.selected?.pull.number).toBe(1);
  expect(response.selected?.rounds).toEqual([]);
});

test("all time reads the same pull beyond the selected window", async () => {
  const response = await load("&pull=example/project/1&allTime=1");
  expect(response.selected?.rounds.map(({ id }) => id)).toEqual(["41"]);
});
