import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Receipt, Selection } from "../../../../shared/contract";
import type { SessionSkills, SkillRead } from "../../../../shared/skills";
import type {
  IssueRow,
  Markers,
  RoleRow,
  SessionRow,
  Transcript,
} from "../../../../shared/timeline";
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
const replicaNotice = "Replica status unavailable. Results may be incomplete.";

function receiptWithReplicaNotices(...sources: string[]): Receipt {
  return {
    ...receipt,
    coverage: [
      ...receipt.coverage,
      ...sources.map((source) => ({
        source,
        host: null,
        through: null,
        state: "unknown" as const,
        detail: replicaNotice,
      })),
    ],
  };
}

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
  endedAt: null,
  evidence: ["claim"],
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};

function renderInspector(
  target: Target,
  ask: (selection: Selection, question?: string) => void,
  pages: Transcript[] = [{ receipt, entries: { rows: [], next: null } }],
  markerPages?: Markers[]
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  });
  if (target.kind === "session")
    client.setQueryData(transcriptPages(target, selection, receipt).queryKey, {
      pages,
      pageParams: pages.map((_, index) => {
        const previous = pages[index - 1];
        return previous?.entries.next
          ? { cursor: previous.entries.next, generation: previous.receipt.generation }
          : null;
      }),
    });
  if (markerPages)
    client.setQueryData(
      [
        "/api/timeline/markers",
        selection,
        { issue: issue.key, generation: receipt.generation, visibilityRevision: "1" },
      ],
      { pages: markerPages, pageParams: [null, { cursor: "next", generation: receipt.generation }] }
    );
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

test("the Events tab withholds earlier cached markers when a later page reports lost visibility", async () => {
  const held = "Activity cannot prove visibility for the saved marks.";
  const checkedAgain = "The reread still cannot prove visibility for the saved marks.";
  const heldPage = (detail: string): Markers => ({
    receipt: {
      ...receipt,
      coverage: [
        {
          source: "issue timeline visibility",
          host: null,
          through: null,
          state: "unknown",
          code: "visibility_proof_lost",
          detail,
        },
      ],
    },
    markers: { rows: [], next: null },
  });
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = new URL(String(input), "http://activity.test/");
    expect(url.pathname).toBe("/api/timeline/markers");
    expect(url.searchParams.get("generation")).toBe(receipt.generation);
    expect(url.searchParams.has("cursor")).toBe(false);
    return Response.json(heldPage(checkedAgain));
  });
  try {
    const page = renderInspector(
      { kind: "group", group: { kind: "issue", key: issue.key, row: issue } },
      () => undefined,
      undefined,
      [
        {
          receipt,
          markers: {
            rows: [
              {
                id: "stage-native",
                at: "2025-01-01T02:00:00.000Z",
                kind: "stage.review",
                label: "Saved review",
                href: null,
              },
            ],
            next: "next",
          },
        },
        heldPage(held),
      ]
    );
    fireEvent.click(page.getByRole("tab", { name: "Events" }));
    const events = within(page.getByRole("tabpanel", { name: "Events" }));
    expect(events.queryByText("Saved review") !== null).toBe(false);
    expect(events.queryByText("No events were recorded in this window.") !== null).toBe(false);
    expect(events.getByText(held)).toBeDefined();
    await events.findByText(checkedAgain);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  } finally {
    fetchMock.mockRestore();
  }
});

const drawerMark = {
  id: "stage-demo",
  at: "2025-01-01T02:00:00.000Z",
  kind: "stage.review",
  label: "Current project stage",
  href: null,
};
const formerMark = {
  id: "pull-example/former-7-opened",
  at: "2025-01-01T03:00:00.000Z",
  kind: "pull.opened",
  label: "Former project pull",
  href: "https://github.com/example/former/pull/7",
};
const drawerTarget = {
  kind: "group",
  group: { kind: "issue", key: issue.key, row: issue },
} as const satisfies Target;

test.each(["stale_generation", "invalid_cursor"] as const)(
  "the Events tab responds to a refused marker page with %s",
  async (code) => {
    const cursors: (string | null)[] = [];
    const next = "fixture-page-two";
    const fetchMock = spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = new URL(String(input), "http://activity.test/");
      expect(url.pathname).toBe("/api/timeline/markers");
      const cursor = url.searchParams.get("cursor");
      cursors.push(cursor);
      if (cursors.length === 2) {
        return Response.json(
          { error: { code, message: "The requested page could not be served." } },
          { status: code === "stale_generation" ? 409 : 400 }
        );
      }
      return Response.json({
        receipt,
        markers: cursor ? { rows: [formerMark], next: null } : { rows: [drawerMark], next },
      });
    });
    try {
      const page = renderInspector(drawerTarget, () => undefined);
      fireEvent.click(page.getByRole("tab", { name: "Events" }));
      const events = within(page.getByRole("tabpanel", { name: "Events" }));
      await events.findByText(drawerMark.label);
      fireEvent.click(events.getByRole("button", { name: "Load more events" }));

      if (code === "stale_generation") {
        await events.findByRole("button", { name: "Reload timeline" });
        expect(events.queryByText(drawerMark.label) === null).toBe(true);
        expect(cursors).toEqual([null, next]);
      } else {
        const retry = await events.findByRole("button", { name: "Retry" });
        expect(events.getByText(drawerMark.label)).toBeDefined();
        fireEvent.click(retry);
        await events.findByText(formerMark.label);
        expect(events.getAllByText(drawerMark.label)).toHaveLength(1);
        expect(events.getAllByText(formerMark.label)).toHaveLength(1);
        expect(cursors).toEqual([null, next, next]);
      }
    } finally {
      fetchMock.mockRestore();
    }
  }
);

test("the Events tab rereads a surviving marker after a same-generation visibility loss", async () => {
  const cursors: (string | null)[] = [];
  const next = "fixture-page-two";
  const withdrawn = "Visibility for one source was withdrawn.";
  const heldReceipt: Receipt = {
    ...receipt,
    coverage: [
      ...receipt.coverage,
      {
        source: "issue timeline visibility",
        host: null,
        through: null,
        state: "unknown",
        code: "visibility_proof_lost",
        detail: withdrawn,
      },
    ],
  };
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = new URL(String(input), "http://activity.test/");
    expect(url.searchParams.get("generation")).toBe(receipt.generation);
    const cursor = url.searchParams.get("cursor");
    cursors.push(cursor);
    if (cursors.length === 1) {
      return Response.json({
        receipt,
        markers: { rows: [drawerMark, formerMark], next },
      });
    }
    return Response.json({
      receipt: heldReceipt,
      markers: { rows: cursor ? [] : [drawerMark], next: null },
    });
  });
  try {
    const page = renderInspector(drawerTarget, () => undefined);
    fireEvent.click(page.getByRole("tab", { name: "Events" }));
    const events = within(page.getByRole("tabpanel", { name: "Events" }));
    await events.findByRole("link", { name: formerMark.label });
    fireEvent.click(events.getByRole("button", { name: "Load more events" }));
    await events.findByText(withdrawn);
    expect(events.queryByRole("link", { name: formerMark.label }) === null).toBe(true);
    await events.findByText(drawerMark.label);
    expect(cursors).toEqual([null, next, null]);
  } finally {
    fetchMock.mockRestore();
  }
});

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

function renderTranscript(pages: Transcript[]) {
  const page = renderInspector(
    { kind: "session", role, session, group: { kind: "issue", key: issue.key, row: issue } },
    () => undefined,
    pages
  );
  fireEvent.click(page.getByRole("tab", { name: "Transcript" }));
  return within(page.getByRole("tabpanel", { name: "Transcript" }));
}

test("a complete empty transcript says no entries were recorded", () => {
  const panel = renderTranscript([{ receipt, entries: { rows: [], next: null } }]);

  expect(panel.getByText("No transcript entries were recorded in this window.")).toBeDefined();
  expect(panel.queryByText(replicaNotice, { exact: false })).toBeNull();
});

test("an empty transcript stays empty with replica notices for unrelated sources", () => {
  const panel = renderTranscript([
    {
      receipt: receiptWithReplicaNotices("events.ci_jobs", "transcripts.system_prompts"),
      entries: { rows: [], next: null },
    },
  ]);

  expect(panel.getByText("No transcript entries were recorded in this window.")).toBeDefined();
  expect(panel.queryByText(replicaNotice, { exact: false })).toBeNull();
});

test("an empty transcript with unverified replica status names the source", () => {
  const panel = renderTranscript([
    {
      receipt: receiptWithReplicaNotices("transcripts.messages"),
      entries: { rows: [], next: null },
    },
  ]);

  expect(panel.getByText(`transcripts.messages. ${replicaNotice}`)).toBeDefined();
  expect(panel.queryByText(/No transcript entries/)).toBeNull();
});

test("a transcript with entries shows replica notices from every loaded page once per source", () => {
  const panel = renderTranscript([
    {
      receipt: receiptWithReplicaNotices("transcripts.messages"),
      entries: {
        rows: [{ id: "message-1", at: session.startedAt, kind: "user", text: "Read the guide." }],
        next: "next-page",
      },
    },
    {
      receipt: receiptWithReplicaNotices("transcripts.messages", "events.session_invalidations"),
      entries: {
        rows: [
          {
            id: "message-2",
            at: "2025-01-01T02:01:00.000Z",
            kind: "assistant",
            text: "The guide is open.",
          },
        ],
        next: null,
      },
    },
  ]);

  expect(panel.getByText("Read the guide.")).toBeDefined();
  expect(panel.getByText("The guide is open.")).toBeDefined();
  const notices = panel.getAllByText(replicaNotice, { exact: false });
  expect(notices).toHaveLength(1);
  expect(notices[0]?.textContent?.match(/transcripts\.messages/g)).toHaveLength(1);
  expect(notices[0]?.textContent?.match(/events\.session_invalidations/g)).toHaveLength(1);
});

const skillStatusCases = [
  [null, false],
  ["transcripts.resets", true],
  ["events.session_invalidations", true],
  ["transcripts.system_prompts", true],
  ["events.ci_jobs", false],
] as const;

test.each(skillStatusCases)("Skills reports offers and opens subagents (%s)", (source, related) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { host, sessionId } = session;
  const params = { issue: issue.key, host, session: sessionId, generation: receipt.generation };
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
    receipt: source ? receiptWithReplicaNotices(source) : receipt,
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
  client.setQueryData(["/api/timeline/skills", selection, params], data);
  client.setQueryData(["/api/timeline/skill-subagents", selection, { ...params, offset: "0" }], {
    receipt,
    subagents: [{ sessionId: "child", role: "reviewer" }],
    total: 21,
    next: 20,
  });
  const child = { ...params, session: "child", parent: sessionId };
  client.setQueryData(["/api/timeline/skills", selection, child], {
    receipt,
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
  client.setQueryData(["/api/timeline/skill-subagents", selection, { ...child, offset: "0" }], {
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
  const inventory = page.getByText("Captured offer inventory (3)").parentElement;
  expect(inventory?.querySelector("li")?.textContent).toBe("explicitly-offered-guide");
  expect(inventory?.textContent).not.toContain("comparison-guide");
  const status = related
    ? "Unknown · replica status unavailable"
    : "Not observed · offered with no recorded read through the end of this window";
  const unmatched = page.getByText(`${status} (1)`).parentElement;
  expect(Array.from(unmatched?.querySelectorAll("li") ?? [], (item) => item.textContent)).toEqual([
    "explicitly-offered-guide",
  ]);
  if (related) {
    expect(page.getByText(`${source}. ${replicaNotice}`)).toBeDefined();
    expect(page.queryByText(/^Not observed/)).toBeNull();
  } else {
    expect(page.queryByText(replicaNotice, { exact: false })).toBeNull();
  }
  const prior = page.getByText("Reads before this window (2)").parentElement;
  expect(prior?.textContent).toContain("earlier-guide");
  expect(prior?.querySelector("time")?.dateTime).toBe("2024-12-31T22:10:00.000Z");
  expect(prior?.textContent).toContain("The tool returned selected lines.");
  expect(page.getByRole("heading", { name: "Subagents (21)" })).toBeDefined();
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
