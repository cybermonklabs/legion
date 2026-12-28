import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Receipt, Selection } from "../../../../shared/contract";
import type { SessionSkills, SkillRead } from "../../../../shared/skills";
import type { IssueRow, RoleRow, SessionRow } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import type { Target } from "./inspector";

const { fireEvent, render, within } = await registerDom("http://activity.test/");
// These components import React DOM, which must load after the DOM registration above.
const { Inspector, transcriptPages } = await import("./inspector");
const { SkillsPanel } = await import("./skills");

const selection: Selection = {
  scope: { kind: "project", project: "DEMO" },
  window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
};
const receipt: Receipt = {
  ...selection,
  window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-01T18:00:00.000Z" },
  label: "DEMO project",
  generation: "generation-1",
  publishedAt: "2025-01-01T18:00:00.000Z",
  coverage: [{ source: "read model", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const issue: IssueRow = {
  key: "DEMO-5",
  title: "Fix the parser",
  status: "in_progress",
  sessions: 2,
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};
const role: RoleRow = {
  role: "implementer",
  sessions: 1,
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const session: SessionRow = {
  host: "host-a",
  sessionId: "session-1",
  title: "Fix the parser",
  startedAt: "2025-01-01T02:00:00.000Z",
  endedAt: "2025-01-01T02:01:00.000Z",
  evidence: ["claim"],
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};

function renderInspector(target: Target, ask: (selection: Selection, question?: string) => void) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  if (target.kind === "session")
    client.setQueryData(transcriptPages(target, selection, receipt).queryKey, {
      pages: [{ receipt, entries: { rows: [], next: null } }],
      pageParams: [undefined],
    });
  render(
    <QueryClientProvider client={client}>
      <Inspector
        target={target}
        selection={selection}
        receipt={receipt}
        initialTab="summary"
        phone={false}
        close={() => undefined}
        headingRef={null}
        reload={() => undefined}
        ask={ask}
      />
    </QueryClientProvider>
  );
  return within(document.body);
}

// Fails if the inspector asks with the generation-cut receipt window, or sends the question itself.
test("Ask about this issue opens Ask on the issue tree and the requested window", () => {
  const ask = mock((_selection: Selection, _question?: string) => undefined);
  const page = renderInspector(
    { kind: "group", group: { kind: "issue", key: issue.key, row: issue } },
    ask
  );
  fireEvent.click(page.getByRole("button", { name: "Ask about this issue" }));
  expect(ask.mock.calls).toEqual([
    [
      { scope: { kind: "roots", roots: ["DEMO-5"] }, window: selection.window },
      "What happened on DEMO-5?",
    ],
  ]);
});

// Fails if a session's Ask leaves the issue tree, or its question does not name the session.
test("Ask about this session opens Ask on the issue tree with a question about the session", () => {
  const ask = mock((_selection: Selection, _question?: string) => undefined);
  const page = renderInspector(
    { kind: "session", role, session, group: { kind: "issue", key: issue.key, row: issue } },
    ask
  );
  fireEvent.click(page.getByRole("button", { name: "Ask about this session" }));
  expect(ask.mock.calls).toEqual([
    [
      { scope: { kind: "roots", roots: ["DEMO-5"] }, window: selection.window },
      "What did session session-1 on host-a do?",
    ],
  ]);
});

// Fails if a kind the page does not name prints its own word, or hides the kinds beside it.
test("a link kind the page does not name reads as another kind", () => {
  const page = renderInspector(
    {
      kind: "session",
      role,
      session: { ...session, evidence: ["claim", "other"] },
      group: { kind: "issue", key: issue.key, row: issue },
    },
    () => undefined
  );
  expect(page.getByText("Claim, Another kind")).toBeDefined();
});

const experiment = {
  kind: "experiment",
  key: "exp-alpha",
  row: {
    id: "exp-alpha",
    sessions: 1,
    buckets: [0, 1],
    timeByState: null,
    timeByPart: null,
    partialWorkSessions: 0,
    activityThrough: null,
    marks: [],
  },
} as const satisfies Target["group"];

// Fails if an experiment row lacks Ask or opens the drawer on a different population or window.
test("Ask about this experiment opens the drawer for that experiment in the requested window", () => {
  const ask = mock((_selection: Selection, _question?: string) => undefined);
  const page = renderInspector({ kind: "group", group: experiment }, ask);
  fireEvent.click(page.getByRole("button", { name: "Ask about this experiment" }));
  expect(ask.mock.calls).toEqual([
    [
      { scope: { kind: "experiments", ids: ["exp-alpha"] }, window: selection.window },
      "How many sessions are there?",
    ],
  ]);
});

// Fails if a session Ask leaves the experiment selection or drops the session's host.
test("Ask about this session opens the experiment selection with a host-qualified question", () => {
  const ask = mock((_selection: Selection, _question?: string) => undefined);
  const page = renderInspector({ kind: "session", role, session, group: experiment }, ask);
  fireEvent.click(page.getByRole("button", { name: "Ask about this session" }));
  expect(ask.mock.calls).toEqual([
    [
      { scope: { kind: "experiments", ids: ["exp-alpha"] }, window: selection.window },
      "What did session session-1 on host-a do?",
    ],
  ]);
});

test("the Skills tab shows one session and opens a subagent separately", () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { host, sessionId } = session;
  const trialSelection: Selection = {
    ...selection,
    scope: { kind: "experiments", ids: [experiment.key] },
  };
  const trialReceipt = { ...receipt, scope: trialSelection.scope };
  const params = {
    experimentId: experiment.key,
    host,
    session: sessionId,
    generation: receipt.generation,
  };
  const read: SkillRead = {
    id: "confirmed-read",
    at: session.startedAt,
    name: "comparison-guide",
    file: null,
    method: "skill-uri",
    state: "loaded",
    reason: null,
  };
  const data: SessionSkills = {
    receipt: trialReceipt,
    sessions: [
      {
        sessionId,
        parentSession: null,
        role: null,
        workerRole: role.role,
        depth: null,
        callsObserved: 1,
        reads: [read],
        offered: ["explicitly-offered-guide", "earlier-guide", "unverified-earlier-guide"],
        earlierReads: [
          { ...read, id: "prior-load", at: "2024-12-31T22:10:00.000Z", name: "earlier-guide" },
          {
            ...read,
            id: "prior-partial",
            at: "2024-12-31T22:11:00.000Z",
            name: "unverified-earlier-guide",
            state: "unknown",
            reason: "partial-read",
          },
        ],
      },
    ],
  };
  client.setQueryData(["/api/timeline/skills", trialSelection, params], data);
  const partialChildren = "A child batch still needs to commit.";
  client.setQueryData(
    ["/api/timeline/skill-subagents", trialSelection, { ...params, offset: "0" }],
    {
      receipt: {
        ...trialReceipt,
        coverage: [
          ...trialReceipt.coverage,
          {
            source: "skill subagents loading",
            host,
            through: null,
            state: "partial",
            detail: partialChildren,
          },
        ],
      },
      subagents: [{ sessionId: "child", role: "reviewer" }],
      total: 21,
      next: 20,
    }
  );
  const child = { ...params, session: "child", parent: sessionId };
  client.setQueryData(["/api/timeline/skills", trialSelection, child], {
    receipt: trialReceipt,
    sessions: [
      {
        ...data.sessions[0],
        sessionId: "child",
        offered: ["unchecked-offer"],
        reads: [{ ...read, name: "child-guide" }],
        earlierReads: null,
      },
    ],
  } satisfies SessionSkills);
  client.setQueryData(
    ["/api/timeline/skill-subagents", trialSelection, { ...child, offset: "0" }],
    {
      receipt: trialReceipt,
      subagents: [],
      total: 0,
      next: null,
    }
  );
  render(
    <QueryClientProvider client={client}>
      <SkillsPanel
        group={experiment}
        selection={trialSelection}
        receipt={trialReceipt}
        host={host}
        session={sessionId}
        reload={() => undefined}
      />
    </QueryClientProvider>
  );
  const page = within(document.body);
  const inventory = page.getByText("Captured offer inventory (3)").parentElement;
  expect(inventory?.querySelector("li")?.textContent).toBe("explicitly-offered-guide");
  expect(inventory?.textContent).not.toContain("comparison-guide");
  const unobserved = page.getByText(
    "Not observed · offered with no recorded read through the end of this window (1)"
  ).parentElement;
  expect(Array.from(unobserved?.querySelectorAll("li") ?? [], (item) => item.textContent)).toEqual([
    "explicitly-offered-guide",
  ]);
  const prior = page.getByText("Reads before this window (2)").parentElement;
  expect(prior?.textContent).toContain("earlier-guide");
  expect(prior?.querySelector("time")?.dateTime).toBe("2024-12-31T22:10:00.000Z");
  expect(prior?.textContent).toContain("The tool returned selected lines.");
  expect(page.getByRole("heading", { name: "Subagents (21)" })).toBeDefined();
  expect(page.getByText(partialChildren)).toBeDefined();
  expect(page.getByRole("button", { name: "Next subagents" })).toBeDefined();
  expect(page.queryByText("skill://child-guide")).toBeNull();
  fireEvent.click(page.getByRole("button", { name: "reviewer · child" }));
  expect(page.getByText("skill://child-guide")).toBeDefined();
  expect(page.queryByText("skill://comparison-guide")).toBeNull();
  expect(page.getByText("Earlier reads could not be checked.")).toBeDefined();
  expect(
    page.getByText("Unknown · earlier reads unverified (1)").parentElement?.textContent
  ).toContain("unchecked-offer");
  fireEvent.click(page.getByRole("button", { name: "Back to parent session" }));
  expect(page.getByText("skill://comparison-guide")).toBeDefined();
});

test.each([
  {
    name: "committed and silent",
    callsObserved: 0,
    earlierReads: [] as SkillRead[],
    coverage: [],
  },
  {
    name: "missing",
    callsObserved: null,
    earlierReads: null,
    coverage: [
      {
        source: "skill transcript absent",
        host: session.host,
        through: null,
        state: "unknown" as const,
        detail: "No transcript row for the fixture's selected host.",
      },
    ],
  },
  {
    name: "invalidated",
    callsObserved: null,
    earlierReads: null,
    coverage: [
      {
        source: "skill transcript changed",
        host: session.host,
        through: null,
        state: "unknown" as const,
        detail: "The fixture reports an invalidation after observation.",
      },
    ],
  },
  {
    name: "waiting on a batch",
    callsObserved: null,
    earlierReads: null,
    coverage: [
      {
        source: "skill transcript loading",
        host: session.host,
        through: null,
        state: "unknown" as const,
        detail: "The next fixture batch has no commit receipt.",
      },
    ],
  },
  {
    name: "unavailable on an older server",
    callsObserved: null,
    earlierReads: null,
    coverage: [],
  },
])(
  "the Skills tab explains when the transcript is $name",
  ({ callsObserved, earlierReads, coverage }) => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
    const { host, sessionId } = session;
    const params = { issue: issue.key, host, session: sessionId, generation: receipt.generation };
    client.setQueryData(["/api/timeline/skills", selection, params], {
      receipt: { ...receipt, coverage: [...receipt.coverage, ...coverage] },
      sessions: [
        {
          sessionId,
          parentSession: null,
          role: null,
          workerRole: role.role,
          depth: null,
          callsObserved,
          reads: [],
          offered: callsObserved === 0 ? ["unread-offer"] : null,
          earlierReads,
        },
      ],
    } satisfies SessionSkills);
    client.setQueryData(["/api/timeline/skill-subagents", selection, { ...params, offset: "0" }], {
      receipt,
      subagents: [],
      total: 0,
      next: null,
    });
    render(
      <QueryClientProvider client={client}>
        <SkillsPanel
          group={{ kind: "issue", key: issue.key }}
          selection={selection}
          receipt={receipt}
          host={host}
          session={sessionId}
          reload={() => undefined}
        />
      </QueryClientProvider>
    );
    const page = within(document.body);
    const evidence = page.getByRole("status", { name: "Skill read coverage" });
    expect(evidence.getAttribute("data-state")).toBe(callsObserved === null ? "unknown" : "empty");
    const reason = coverage[0]?.detail;
    if (reason) expect(evidence.textContent).toContain(reason);
    if (callsObserved === null && !reason) expect(evidence.textContent).not.toMatch(/\bchanged\b/i);
  }
);

test.each([
  { code: "skill_subagents_unknown", status: 409 },
  { code: "skill_subagents_loading", status: 409 },
  { code: "skills_timeout", status: 503 },
  { code: "skills_unavailable", status: 503 },
])("the Skills tab shows the subagent request's $code reason", async ({ code, status }) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { host, sessionId } = session;
  const params = {
    experimentId: experiment.key,
    host,
    session: sessionId,
    generation: receipt.generation,
  };
  const reason = "No commit receipt is available for the fixture child.";
  const read = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (url: RequestInfo | URL) => {
        if (!String(url).startsWith("/api/timeline/skill-subagents?"))
          throw new Error("Unexpected request");
        return Response.json(
          {
            error: {
              code,
              message: reason,
            },
          },
          { status }
        );
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const trialSelection: Selection = {
    ...selection,
    scope: { kind: "experiments", ids: [experiment.key] },
  };
  client.setQueryData(["/api/timeline/skills", trialSelection, params], {
    receipt: { ...receipt, scope: trialSelection.scope },
    sessions: [
      {
        sessionId,
        parentSession: null,
        role: null,
        workerRole: role.role,
        depth: null,
        callsObserved: 0,
        reads: [],
        offered: null,
        earlierReads: [],
      },
    ],
  } satisfies SessionSkills);
  try {
    render(
      <QueryClientProvider client={client}>
        <SkillsPanel
          group={experiment}
          selection={trialSelection}
          receipt={receipt}
          host={host}
          session={sessionId}
          reload={() => undefined}
        />
      </QueryClientProvider>
    );
    const page = within(document.body);
    expect(await page.findByText(reason, { exact: false })).toBeDefined();
  } finally {
    read.mockRestore();
  }
});
