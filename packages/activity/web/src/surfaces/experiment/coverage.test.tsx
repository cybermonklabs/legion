import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import type { Experiment } from "../../../../server/surfaces/experiment/contract";
import type { Selection } from "../../../../shared/contract";
import experimentSurface from "./index";

const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-01T01:00:00.000Z" };
const selection: Selection = { scope: { kind: "experiments", ids: ["trial-a"] }, window };
const emptyPage: Experiment = {
  receipt: {
    scope: selection.scope,
    window,
    label: "Trial A",
    generation: "fixture-generation",
    publishedAt: window.to,
    refreshError: null,
    coverage: [
      { source: "read model", host: null, through: window.to, state: "complete", detail: null },
    ],
  },
  graded: {
    repositories: [],
    functionsAdded: null,
    pointsAdded: null,
    coversWindow: false,
    reason: null,
  },
  delivered: {
    rule: "Merge titles",
    repositories: [],
    counts: { proof: 0, link: 0, other: 0 },
    days: [],
    pulls: [],
  },
  roles: [],
  total: { sessions: 0, parts: null },
  workPerFunctionMs: null,
  tools: null,
  cost: null,
  others: null,
  notes: [],
};

function page(data: Experiment) {
  const client = new QueryClient();
  client.setQueryData(["experiment", selection], data);
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <experimentSurface.Component
        selection={selection}
        setSelection={() => {}}
        onWindowRead={() => {}}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
}

test.each([
  ["approximate", "The transcript times were clipped to the cut."],
  ["held", "The page shows the data of 1 Jan, 00:00 UTC."],
  ["unknown", "The store holds no committed row of this session at the cut."],
] as const)("the Experiment session row shows its %s state and reason", (state, detail) => {
  const session = {
    host: "fixture-host",
    sessionId: "session-with-note",
    role: "worker",
    issueKey: null,
    title: "Session with a coverage note",
    workMs: 1_500,
    parts: null,
    usd: null,
    tools: [],
    cutCoverage: { state, detail },
  };
  const exact = {
    ...session,
    title: "Exact session",
    sessionId: "session-exact",
    cutCoverage: undefined,
  };
  const markup = page({
    ...emptyPage,
    total: { sessions: 2, parts: null },
    roles: [
      { role: "worker", sessions: 2, parts: null, states: {}, top: [session, exact], usd: null },
    ],
  });
  const rows = [...markup.matchAll(/<li\b[^>]*>(.*?)<\/li>/gs)].map(([, row]) => row ?? "");
  expect(rows.find((row) => row.includes("Session with a coverage note"))).toContain(
    `${state}. ${detail}`
  );
  expect(rows.find((row) => row.includes("Exact session"))).not.toContain(detail);
});

test("the Experiment summary names the unknown host and does not report zero sessions", () => {
  const detail = "On fixture-host, the span at the cut is unknown for session-a.";
  const markup = page({
    ...emptyPage,
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        ...emptyPage.receipt.coverage,
        {
          source: "sessions unknown at the cut",
          host: null,
          through: null,
          state: "unknown",
          detail,
        },
      ],
    },
  });
  expect(markup).toContain("Session count unknown");
  expect(markup).toContain(detail);
  expect(markup).not.toContain("0 sessions");
  expect(page(emptyPage)).not.toContain("Session count unknown");
});
