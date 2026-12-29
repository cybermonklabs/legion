import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import type { Experiment, ExperimentList } from "../../../../server/surfaces/experiment/contract";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import type { SurfaceProps } from "../../surface";

const { fireEvent, render, within } = await registerDom("http://activity.test/experiment");
// React DOM must load after the test DOM and its timers are registered.
const { default: experimentSurface } = await import("./index");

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

test("Experiment shows merge counts with the replica status limit", () => {
  const response: Experiment = {
    ...emptyPage,
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        ...emptyPage.receipt.coverage,
        {
          source: "events.github_deliveries",
          host: null,
          through: null,
          state: "unknown",
          detail: "Replica status unavailable. Results may be incomplete.",
        },
      ],
    },
    delivered: {
      ...emptyPage.delivered,
      repositories: ["demo/repo"],
      counts: { proof: 1, link: 0, other: 0 },
      days: [{ day: window.from, proof: 1, link: 0, other: 0 }],
      pulls: [
        {
          repo: "demo/repo",
          number: 17,
          title: "Prove Demo",
          mergedAt: "2025-01-01T00:15:00.000Z",
          kind: "proof",
        },
      ],
    },
  };
  const markup = page(response);
  expect(markup).toContain("events.github_deliveries");
  expect(markup).toContain("Replica status unavailable. Results may be incomplete.");
  expect(markup).toContain("/demo/repo/pull/17");
});

test("Experiment shows the store cutoff limit beside tool totals, session tools, and tool-derived cost", () => {
  const markup = page({
    ...emptyPage,
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        ...emptyPage.receipt.coverage,
        {
          source: "events.tool_call_days_scoped",
          host: null,
          through: window.to,
          state: "partial",
          detail: "Tool time may include writes after the cut.",
        },
      ],
    },
    cost: { usd: 4, unpriced: 0, uncosted: 0, perFunctionUsd: 2 },
    roles: [
      {
        role: "worker",
        sessions: 1,
        parts: null,
        states: {},
        usd: 4,
        top: [
          {
            host: "fixture-host",
            sessionId: "fixture-session",
            role: "worker",
            issueKey: null,
            title: "Fixture worker",
            workMs: 1_500,
            parts: null,
            usd: 4,
            tools: [{ class: "nested agent run", ms: 2_300 }],
          },
        ],
      },
    ],
    tools: {
      from: window.from,
      through: window.to,
      classes: [{ class: "git", ms: 3_600_000, calls: 2, byRole: { worker: 3_600_000 } }],
    },
    others: {
      hosts: ["fixture-host"],
      sessions: 1,
      usd: 1,
      tools: [{ class: "dispatch/legion cli", ms: 1_100 }],
    },
  });
  const panel = markup.match(/<section[^>]+aria-labelledby="experiment-tools".*?<\/section>/s)?.[0];
  expect(panel).toContain("events.tool_call_days_scoped");
  expect(panel).toContain("Tool time may include writes after the cut.");
  expect(panel).toContain("git");
  const summary = markup.match(/<section[^>]+aria-label="Summary".*?<\/section>/s)?.[0];
  expect(summary).toContain("$2 per graded function");
  expect(summary).toContain("Tool time may include writes after the cut.");
  const session = markup.match(
    /<li[^>]*>[^<>]*(?:(?!<\/li>).)*Fixture worker(?:(?!<\/li>).)*<\/li>/s
  )?.[0];
  expect(session).toContain("nested agent run");
  expect(session).toContain("Tool time may include writes after the cut.");
  const others = panel?.match(/Their most tool time:.*?<\/p>/s)?.[0];
  expect(others).toContain("dispatch/legion cli");
  expect(others).toContain("Tool time may include writes after the cut.");
});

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

const chooserSelection: Selection = { scope: { kind: "all" }, window };
const emptyList: ExperimentList = {
  receipt: { ...emptyPage.receipt, scope: chooserSelection.scope, label: "All projects" },
  experiments: [],
};
const emptyMessage = "No experiment has sessions in this window.";

async function chooser(
  data: ExperimentList,
  setSelection: SurfaceProps["setSelection"] = () => {}
) {
  const fetchSpy = spyOn(globalThis, "fetch").mockResolvedValue(Response.json(data));
  try {
    const view = render(
      <QueryClientProvider client={new QueryClient()}>
        <experimentSurface.Component
          selection={chooserSelection}
          setSelection={setSelection}
          onWindowRead={() => {}}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => {}}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
    const region = await view.findByRole("region", { name: "Choose an experiment" });
    const request = fetchSpy.mock.calls[0]?.[0];
    const url = new URL(String(request), "http://activity.test");
    expect(url.pathname).toBe("/api/experiment/list");
    expect(Object.fromEntries(url.searchParams)).toEqual({ ...window, scope: "all" });
    return within(region);
  } finally {
    fetchSpy.mockRestore();
  }
}

test("the Experiment chooser reports unknown membership when no choices can be confirmed", async () => {
  const detail =
    "On experiment-host, the store has only later session rows for 1 session named by a committed batch, so its span at the cut is unknown: session-a.";
  const view = await chooser({
    ...emptyList,
    receipt: {
      ...emptyList.receipt,
      coverage: [
        ...emptyList.receipt.coverage,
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
  expect(view.queryByText(emptyMessage)?.textContent).toBeUndefined();
  expect(view.getByText(/experiment membership is unknown/i)).toBeDefined();
  expect(view.getByText(detail)).toBeDefined();
});

test("the Experiment chooser shows an unverified candidate beside confirmed choices", async () => {
  const detail = "The store could not verify membership for fixture-candidate.";
  const view = await chooser({
    ...emptyList,
    experiments: [{ id: "trial-a", sessions: 1, repository: false }],
    receipt: {
      ...emptyList.receipt,
      coverage: [
        ...emptyList.receipt.coverage,
        {
          source: "sessions unknown at the cut",
          host: "fixture-host",
          through: null,
          state: "unknown",
          detail,
        },
      ],
    },
  });
  expect(view.getByRole("button", { name: "trial-a" })).toBeDefined();
  expect(view.getByText(detail)).toBeDefined();
});

test("the Experiment chooser reports no sessions for a complete empty list", async () => {
  const view = await chooser(emptyList);
  expect(view.getByText(emptyMessage)).toBeDefined();
});

test("the Experiment chooser can report an empty list when legacy trials are not configured", async () => {
  const view = await chooser({
    ...emptyList,
    receipt: {
      ...emptyList.receipt,
      coverage: [
        ...emptyList.receipt.coverage,
        {
          source: "legacy trial membership",
          host: null,
          through: null,
          state: "unknown",
          detail: "Legacy trials are not configured for this service.",
        },
      ],
    },
  });
  expect(view.getByText(emptyMessage)).toBeDefined();
});

test("the Experiment chooser selects trial-a without changing the window", async () => {
  const selections: Selection[] = [];
  const view = await chooser(
    { ...emptyList, experiments: [{ id: "trial-a", sessions: 1, repository: false }] },
    (chosen) => selections.push(chosen)
  );
  fireEvent.click(view.getByRole("button", { name: "trial-a" }));
  expect(selections).toEqual([selection]);
});
