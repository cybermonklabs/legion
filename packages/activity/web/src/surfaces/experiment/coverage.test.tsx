import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import {
  type Experiment,
  type ExperimentList,
  toolCostCoverageSource,
} from "../../../../server/surfaces/experiment/contract";
import {
  day,
  experimentModel,
  hour,
  measured,
  read,
  uncounted,
  workHour,
} from "../../../../server/surfaces/experiment/read.fixture";
import { replicaStatusUnavailable, type Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import type { SurfaceProps } from "../../surface";
import { sha } from "./page.fixture";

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
    rule: "A merge adds a proof when it reduces the number of proof placeholders.",
    repositories: [],
    merges: 0,
    proofs: 0,
    proofChanges: 0,
    unknown: 0,
    reason: null,
    days: [],
    pulls: [],
    commits: [],
  },
  roles: [],
  total: { sessions: 0, parts: null, unmeasured: 0 },
  perProof: {
    workMs: null,
    workMsReason: "no delivered proof in the window",
    usd: null,
    usdReason: "no delivered proof in the window",
    proofs: 0,
  },
  tools: { state: "notRead", hosts: [], reason: "The calls were not read." },
  cost: null,
  others: null,
  record: { metrics: [], runs: [], reason: "the fixture's record is not read yet" },
  sources: {
    sessions: { observedAt: window.to, reason: null },
    calls: { observedAt: null, reason: null },
    merges: { observedAt: window.to, reason: null },
    grades: { observedAt: null, reason: null },
    record: { observedAt: null, version: null, reason: null },
  },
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
      repositories: [{ repo: "demo/repo", repositoryId: 17, runKey: "trial-a" }],
      merges: 1,
      proofs: 1,
      days: [{ day: window.from, merges: 1, proofs: 1, proofChanges: 0 }],
      pulls: [
        {
          repo: "demo/repo",
          repositoryId: 17,
          runKey: "trial-a",
          number: 17,
          sha: sha("a"),
          mergedAt: "2025-01-01T00:15:00.000Z",
          kind: "proof",
          changedPaths: [{ path: "Demo/Proof.lean", reason: null }],
        },
      ],
    },
  };
  const markup = page(response);
  expect(markup).toContain("events.github_deliveries");
  expect(markup).toContain("Replica status unavailable. Results may be incomplete.");
  expect(markup).toContain("/demo/repo/pull/17");
});

test.each(["events.graded_runs", "transcripts.usage", "events.github_deliveries", null])(
  "Experiment summary names unavailable replicas and grade details name grade replicas (%s)",
  (source) => {
    const notice = "Replica status unavailable. Results may be incomplete.";
    const beforeWindow = "2024-12-31T23:45:00.000Z";
    const gradedAt = "2025-01-01T00:30:00.000Z";
    const markup = page({
      ...emptyPage,
      receipt: {
        ...emptyPage.receipt,
        coverage: source
          ? [
              ...emptyPage.receipt.coverage,
              { source, host: null, through: null, state: "unknown", detail: notice },
            ]
          : emptyPage.receipt.coverage,
      },
      graded: {
        scoped: true,
        repositories: [
          {
            repo: "demo/repo",
            before: {
              commit: "before",
              pushedAt: beforeWindow,
              gradedAt: beforeWindow,
              functions: 5,
              proofs: 5,
              links: 5,
              points: 0,
              reason: null,
            },
            grades: [
              {
                commit: "current",
                pushedAt: gradedAt,
                gradedAt,
                functions: 8,
                proofs: 8,
                links: 8,
                points: 0,
                reason: null,
              },
            ],
            added: {
              functions: 3,
              points: 0,
              from: beforeWindow,
              through: gradedAt,
              coversWindow: true,
            },
          },
        ],
        functionsAdded: 3,
        pointsAdded: 0,
        coversWindow: true,
        reason: null,
      },
      perProof: { workMs: 3_600_000, workMsReason: null, usd: 2, usdReason: null, proofs: 3 },
    });
    const summary = markup.match(/<section[^>]+aria-label="Summary".*?<\/section>/s)?.[0] ?? "";
    const grades =
      markup.match(/<section[^>]+aria-labelledby="experiment-graded".*?<\/section>/s)?.[0] ?? "";
    expect(summary).toMatch(/Work per delivered proof<\/dt><dd[^>]*>1 h<\/dd>/);
    expect(summary).toContain("Cost per delivered proof");
    expect(grades).toMatch(/<td[^>]*>8<\/td>/);
    if (source) expect(summary).toContain(`${source}. ${notice}`);
    else expect(summary).not.toContain(notice);
    if (source === "events.graded_runs") expect(grades).toContain(`${source}. ${notice}`);
    else expect(grades).not.toContain(notice);
    if (source === "events.github_deliveries") {
      const merges =
        markup.match(/<section[^>]+aria-labelledby="experiment-delivered".*?<\/section>/s)?.[0] ??
        "";
      expect(merges).toContain(`${source}. ${notice}`);
    }
  }
);

test("Experiment distinguishes an unchecked empty grade window from confirmed absence", () => {
  const repo = "demo/repo";
  const source = "events.graded_runs";
  const response: Experiment = {
    ...emptyPage,
    graded: {
      ...emptyPage.graded,
      scoped: true,
      repositories: [{ repo, before: null, grades: [], added: null }],
    },
  };
  const noRuns = "No graded runs were pushed in this window.";
  const checked = page(response);
  expect(checked).toContain(noRuns);
  expect(checked).not.toContain(replicaStatusUnavailable);
  const unchecked = page({
    ...response,
    receipt: {
      ...response.receipt,
      coverage: [
        ...response.receipt.coverage,
        {
          source,
          host: null,
          through: null,
          state: "unknown",
          detail: replicaStatusUnavailable,
        },
      ],
    },
  });
  expect(unchecked).not.toContain(noRuns);
  expect(unchecked).toContain(`${source}. ${replicaStatusUnavailable}`);
});

test("Experiment shows an independent grade reason beside unavailable replica status", () => {
  const reason = "The selected repository has no grade configuration.";
  const source = "events.graded_runs";
  const markup = page({
    ...emptyPage,
    graded: { ...emptyPage.graded, reason },
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        { source, host: null, through: null, state: "unknown", detail: replicaStatusUnavailable },
      ],
    },
  });
  const grades = markup.split('aria-labelledby="experiment-graded"')[1]?.split("</section>")[0];
  expect(grades).toContain(reason);
  for (const label of ['aria-label="Summary"', 'aria-labelledby="experiment-graded"']) {
    const section = markup.split(label)[1]?.split("</section>")[0] ?? "";
    expect(section).toContain(replicaStatusUnavailable);
  }
});

test("Experiment shows the supplied hold reason beside tool time and model cost", () => {
  const detail = "A load remains open on the selected fixture host.";
  const markup = page({
    ...emptyPage,
    tools: { state: "notRead", hosts: ["fixture-host"], reason: detail },
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        {
          source: toolCostCoverageSource,
          host: null,
          through: window.to,
          state: "unknown",
          detail,
        },
      ],
    },
  });
  for (const label of ['aria-label="Summary"', 'aria-labelledby="experiment-tools"']) {
    const section = markup.split(label)[1]?.split("</section>")[0] ?? "";
    expect(section).toContain(detail);
  }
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
    cost: { usd: 4, unpriced: 0, uncosted: 0 },
    roles: [
      {
        role: "worker",
        sessions: 1,
        parts: null,
        states: {},
        usd: 4,
        unmeasured: 0,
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
      state: "costed",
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
  expect(summary).toContain("Cost coverage uses tool records.");
  expect(summary).toContain("Tool time may include writes after the cut.");
  const session = markup.match(
    /<tr[^>]*>[^<>]*(?:(?!<\/tr>).)*Fixture worker(?:(?!<\/tr>).)*<\/tr>/s
  )?.[0];
  expect(session).toContain("nested agent run");
  expect(session).toContain("Tool time may include writes after the cut.");
  const others = panel?.match(/Their most tool time:.*?<\/p>/s)?.[0];
  expect(others).toContain("dispatch/legion cli");
  expect(others).toContain("Tool time may include writes after the cut.");
});

test.each([
  ["approximate", "approximate", null, /could not prove.*at the cut/i],
  ["held", "membership", day.to - hour, /membership.*could not be proved/i],
  ["unknown", "rowless", null, /holds no session row.*unknown/i],
] as const)(
  "Experiment renders unknown work and its reason in the %s top session row",
  (state, reason, dataAt, detail) => {
    using model = experimentModel();
    model.db.run("DELETE FROM uncounted_work");
    workHour(model, measured, day.from + hour);
    workHour(model, uncounted, day.from + hour);
    model.db.run("INSERT INTO session_cut_notes VALUES ('box-1', 'measured', 'g', ?, ?, ?)", [
      state,
      reason,
      dataAt,
    ]);

    const markup = page(read(model));
    const rows = [...markup.matchAll(/<tr\b[^>]*>(.*?)<\/tr>/gs)].map(([, row]) => row ?? "");
    const workCell = (session: string) =>
      rows.find((row) => row.includes(`>${session}<`))?.match(/<\/td><td[^>]*>(.*?)<\/td>/s)?.[1];
    expect(workCell("measured")).toMatch(/^Unknown<span/);
    expect(workCell("measured")).toMatch(detail);
    expect(workCell("uncounted")).toBe("1 h");
  }
);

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
  // A 0 is shown only when a complete membership record proves it.
  const proved: Experiment = {
    ...emptyPage,
    receipt: {
      ...emptyPage.receipt,
      coverage: [
        ...emptyPage.receipt.coverage,
        {
          source: "experiment membership",
          host: null,
          through: window.to,
          state: "complete",
          detail: null,
        },
      ],
    },
  };
  expect(page(proved)).not.toContain("Session count unknown");
  expect(page(proved)).toContain("0 sessions");
});

test("the Experiment summary does not report zero sessions that no membership record proves", () => {
  const unproved = page(emptyPage);
  expect(unproved).toContain("Session count unknown");
  expect(unproved).toContain("Activity could not verify which sessions belong to this selection.");
  expect(unproved).not.toContain("0 sessions");
});

const chooserSelection: Selection = { scope: { kind: "all" }, window };
const emptyList: ExperimentList = {
  items: [],
  total: 0,
  total_unknown: null,
  sessions_partial: null,
  limit: 50,
  offset: 0,
  window,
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
    expect(Object.fromEntries(url.searchParams)).toEqual({
      ...window,
      scope: "all",
      limit: "50",
      offset: "0",
    });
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
    total: null,
    total_unknown: { reason: "unverified_candidate", detail },
  });
  expect(view.queryByText(emptyMessage)?.textContent).toBeUndefined();
  expect(view.getByText(/experiment membership is unknown/i)).toBeDefined();
  expect(view.getByText(/On experiment-host/).textContent).toContain(detail);
});

test("the Experiment chooser shows an unverified candidate beside confirmed choices", async () => {
  const detail = "The store could not verify membership for fixture-candidate.";
  const view = await chooser({
    ...emptyList,
    total: null,
    total_unknown: { reason: "unverified_candidate", detail },
    items: [
      { label: "experiment:trial-a", experiment: "trial-a", sessions: 1, sessions_unknown: null },
    ],
  });
  expect(view.getByRole("button", { name: "trial-a" })).toBeDefined();
  expect(view.getByText(/fixture-candidate/).textContent).toContain(detail);
});

test("the Experiment chooser reports no sessions for a complete empty list", async () => {
  const view = await chooser(emptyList);
  expect(view.getByText(emptyMessage)).toBeDefined();
});

const chooserItems = [
  { label: "experiment:trial-a", experiment: "trial-a", sessions: 2, sessions_unknown: null },
  { label: "experiment:trial-b", experiment: "trial-b", sessions: 1, sessions_unknown: null },
];

// Fails if the chooser shows a partial count as a whole one: the span membership line is partial
// whenever the refresh read the span view.
test("the Experiment chooser marks partial session counts and says why", async () => {
  const detail =
    "Span membership has no completeness source: spans that reach the span view after this generation's observation are left out.";
  const view = await chooser({
    ...emptyList,
    total: 2,
    items: chooserItems,
    sessions_partial: detail,
  });
  const note = view.getByText(/Partial session counts/);
  expect(note.textContent).toBe(`Partial session counts. ${detail}`);
  expect(note.getAttribute("data-incomplete")).toBe("true");
  expect(view.getByText("2 confirmed sessions")).toBeDefined();
  expect(view.getByText("1 confirmed session")).toBeDefined();
});

test("the Experiment chooser shows whole session counts without a partial note", async () => {
  const view = await chooser({ ...emptyList, total: 2, items: chooserItems });
  expect(view.queryByText(/Partial session counts/)).toBeNull();
  expect(view.getByText("2 sessions")).toBeDefined();
  expect(view.getByText("1 session")).toBeDefined();
});

test("the Experiment chooser labels an empty result with an unavailable session replica", async () => {
  const source = "transcripts.sessions";
  const view = await chooser({
    ...emptyList,
    total: null,
    total_unknown: {
      reason: "membership_refused",
      detail: `${source}. ${replicaStatusUnavailable}`,
    },
  });
  expect(view.queryByText(emptyMessage)?.textContent).toBeUndefined();
  expect(view.queryByRole("button")).toBeNull();
  expect(view.getByText(/transcripts\.sessions/).textContent).toContain(
    `${source}. ${replicaStatusUnavailable}`
  );
});

test("the Experiment chooser selects trial-a without changing the window", async () => {
  const selections: Selection[] = [];
  const view = await chooser(
    {
      ...emptyList,
      total: 1,
      items: [
        { label: "experiment:trial-a", experiment: "trial-a", sessions: 1, sessions_unknown: null },
      ],
    },
    (chosen) => selections.push(chosen)
  );
  fireEvent.click(view.getByRole("button", { name: "trial-a" }));
  expect(selections).toEqual([selection]);
});
