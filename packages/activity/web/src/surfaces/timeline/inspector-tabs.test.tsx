import { expect, mock, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { BoundFunctions, queries } from "@testing-library/react";
import {
  accessMessage,
  accessUnverified,
  type Coverage,
  type Receipt,
  type Selection,
} from "../../../../shared/contract";
import type { SessionSkills, SkillRead } from "../../../../shared/skills";
import type {
  IssueRow,
  Markers,
  RoleRow,
  SessionRow,
  Transcript,
} from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import { activityQueryClient } from "../../query-client";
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
  endedAt: "2025-01-01T02:01:00.000Z",
  evidence: ["claim"],
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};

const completeTranscript: Coverage = {
  source: "transcripts",
  host: session.host,
  through: receipt.window.to,
  state: "complete",
  detail: null,
};

function renderInspector(
  target: Target,
  ask: (selection: Selection, question?: string) => void,
  {
    pages = [{ receipt, entries: { rows: [], next: null } }],
    markerPages,
    client = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity, retry: false } },
    }),
  }: { pages?: Transcript[]; markerPages?: Markers[]; client?: QueryClient } = {}
) {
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
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://activity.test/");
        expect(url.pathname).toBe("/api/timeline/markers");
        expect(url.searchParams.get("generation")).toBe(receipt.generation);
        expect(url.searchParams.has("cursor")).toBe(false);
        return Response.json(heldPage(checkedAgain));
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    const page = renderInspector(
      { kind: "group", group: { kind: "issue", key: issue.key, row: issue } },
      () => undefined,
      {
        markerPages: [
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
        ],
      }
    );
    fireEvent.click(page.getByRole("tab", { name: "Events" }));
    const events = within(page.getByRole("tabpanel", { name: "Events" }));
    expect(events.queryByText("Saved review") !== null).toBe(false);
    expect(events.queryByText("No events were recorded in this window.") !== null).toBe(false);
    expect(events.queryByText(held) !== null).toBe(false);
    await events.findByText(checkedAgain);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  } finally {
    fetchMock.mockRestore();
  }
});

// Fails if the inspector tells an access refusal from other failures by its message: a refusal
// with other words still removes earlier rows, and another 503 with the access words keeps them.
test.each([
  { status: 403, code: "access_denied", message: accessMessage, refused: true },
  {
    status: 503,
    code: accessUnverified,
    message: "Activity could not check access to this issue.",
    refused: true,
  },
  { status: 503, code: "source_unavailable", message: accessMessage, refused: false },
])(
  "earlier cached marker rows stay after a $status $code continuation only if access was not refused",
  async ({ status, code, message, refused }) => {
    const client = new QueryClient({
      defaultOptions: { queries: { staleTime: Infinity, retry: false } },
    });
    const cachedKey = [
      "/api/timeline/markers",
      selection,
      { issue: issue.key, generation: receipt.generation, visibilityRevision: "1" },
    ];
    const otherWindowKey = [cachedKey[0], { ...selection, window: { hours: 24 } }, cachedKey[2]];
    const otherKey = [cachedKey[0], { ...selection, scope: { kind: "all" } }, cachedKey[2]];
    client.setQueryData(otherWindowKey, "another window of the same scope");
    client.setQueryData(otherKey, "independent cached result");
    const late = Promise.withResolvers<string>();
    const latePage = client
      .fetchQuery({
        queryKey: otherWindowKey,
        queryFn: () => late.promise,
        staleTime: 0,
      })
      .catch(() => undefined);
    const first: Markers = {
      receipt,
      markers: {
        rows: [
          {
            id: "saved-comment",
            at: "2025-01-01T02:00:00.000Z",
            kind: "comment.created",
            label: "Saved comment",
            href: null,
          },
        ],
        next: "next",
      },
    };
    const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(
        async (input: RequestInfo | URL) => {
          const url = new URL(String(input), "http://activity.test/");
          if (!url.searchParams.has("cursor")) return Response.json(first);
          expect(url.searchParams.get("cursor")).toBe("next");
          return Response.json({ error: { code, message } }, { status });
        },
        { preconnect: globalThis.fetch.preconnect }
      )
    );
    try {
      const page = renderInspector(
        { kind: "group", group: { kind: "issue", key: issue.key, row: issue } },
        () => undefined,
        {
          client,
          markerPages: [first],
        }
      );
      fireEvent.click(page.getByRole("tab", { name: "Events" }));
      const events = within(page.getByRole("tabpanel", { name: "Events" }));
      await events.findByText("Saved comment");
      fireEvent.click(events.getByRole("button", { name: "Load more events" }));
      expect((await events.findByRole("alert")).textContent).toContain(message);
      if (!refused) {
        await events.findByText("Saved comment");
        expect(client.getQueryData(cachedKey)).toBeDefined();
        late.resolve("a late cached marker page");
        await latePage;
        return;
      }
      expect(events.queryByText("Saved comment") !== null).toBe(false);
      expect(client.getQueryData(cachedKey)).toBeUndefined();
      expect(client.getQueryData(otherWindowKey)).toBeUndefined();
      expect(client.getQueryData<string>(otherKey)).toBe("independent cached result");
      late.resolve("a late cached marker page");
      await latePage;
      expect(client.getQueryData(otherWindowKey)).toBeUndefined();
    } finally {
      fetchMock.mockRestore();
    }
  }
);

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

test.each([
  [403, "access_denied", "Current access could not be verified."],
  [502, "gateway_error", "The marker read did not reach Activity."],
] as const)(
  "reopening Events hides cached markers until current access is checked (%i)",
  async (status, code, message) => {
    const checking = Promise.withResolvers<void>();
    const recheck = Promise.withResolvers<Response>();
    const denial = { error: { code, message } };
    const pageBody = { receipt, markers: { rows: [drawerMark], next: null } };
    const fetchMock = spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(Response.json(pageBody))
      .mockImplementationOnce(
        Object.assign(
          () => {
            checking.resolve();
            return recheck.promise;
          },
          { preconnect: globalThis.fetch.preconnect }
        )
      );
    try {
      const page = renderInspector(drawerTarget, () => undefined);
      fireEvent.click(page.getByRole("tab", { name: "Events" }));
      await page.findByText(drawerMark.label);
      fireEvent.click(page.getByRole("tab", { name: "Summary" }));
      fireEvent.click(page.getByRole("tab", { name: "Events" }));
      const events = within(page.getByRole("tabpanel", { name: "Events" }));
      expect(events.queryByText(drawerMark.label) !== null).toBe(false);
      await checking.promise;
      expect(events.getByRole("status").textContent).toContain("Loading events");
      recheck.resolve(Response.json(denial, { status }));
      expect((await events.findByRole("alert")).textContent).toContain(message);
      expect(events.queryByText(drawerMark.label) !== null).toBe(false);
    } finally {
      recheck.resolve(Response.json(denial, { status }));
      fetchMock.mockRestore();
    }
  }
);

test.each(["stale_generation", "invalid_cursor"] as const)(
  "the Events tab responds to a refused marker page with %s",
  async (code) => {
    const cursors: (string | null)[] = [];
    const next = "fixture-page-two";
    const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(
        async (input: RequestInfo | URL) => {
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
        },
        { preconnect: globalThis.fetch.preconnect }
      )
    );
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
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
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
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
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

async function openInspectorPanel(page: BoundFunctions<typeof queries>, name: string) {
  const tab = page.getByRole("tab", { name });
  fireEvent.click(tab);
  expect(tab.getAttribute("aria-selected")).toBe("true");
  const panel = await until(`the ${name} tab panel is labelled`, () =>
    page.queryByRole("tabpanel", { name })
  );
  return within(panel);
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

function renderTranscript(pages: Transcript[]) {
  const page = renderInspector(
    { kind: "session", role, session, group: { kind: "issue", key: issue.key, row: issue } },
    () => undefined,
    { pages }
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

// Fails if a later transcript page refused for access leaves the earlier pages' entries on screen.
test("a later transcript page refused for access leaves none of the earlier entries", async () => {
  let refused = false;
  const read = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async () =>
        refused
          ? Response.json(
              { error: { code: "access_denied", message: accessMessage } },
              { status: 403 }
            )
          : Response.json(
              { error: { code: "busy", message: "Not in this test." } },
              { status: 503 }
            ),
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    const page = renderInspector(
      { kind: "session", role, session, group: { kind: "issue", key: issue.key, row: issue } },
      () => undefined,
      {
        pages: [
          {
            receipt,
            entries: {
              rows: [
                { id: "message-1", at: session.startedAt, kind: "user", text: "Read the guide." },
              ],
              next: "next-page",
            },
          },
        ],
        client: activityQueryClient(),
      }
    );
    fireEvent.click(page.getByRole("tab", { name: "Transcript" }));
    const panel = within(page.getByRole("tabpanel", { name: "Transcript" }));
    expect(panel.getByText("Read the guide.")).toBeDefined();
    refused = true;
    fireEvent.click(panel.getByRole("button", { name: "Load more transcript" }));
    await panel.findByText(accessMessage);
    expect(panel.queryByText("Read the guide.")).toBeNull();
  } finally {
    read.mockRestore();
  }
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
  const trialSelection: Selection = {
    ...selection,
    scope: { kind: "experiments", ids: [experiment.key] },
  };
  const trialReceipt = {
    ...receipt,
    scope: trialSelection.scope,
    coverage: [...receipt.coverage, completeTranscript],
  };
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
    receipt: source
      ? {
          ...trialReceipt,
          coverage: [...receiptWithReplicaNotices(source).coverage, completeTranscript],
        }
      : trialReceipt,
    sessions: [
      {
        sessionId,
        parentSession: null,
        role: null,
        workerRole: role.role,
        depth: null,
        callsObserved: 3,
        reads: [
          read,
          {
            ...read,
            id: "missing-result",
            name: "unverified-guide",
            state: "unknown",
            reason: "result-missing",
          },
          {
            ...read,
            id: "failed-read",
            name: "failed-guide",
            state: "failed",
            reason: "tool-error",
          },
        ],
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
        callsObserved: 1,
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
  const priorSection = page.getByText("Reads before this window (2)").parentElement;
  const prior = within(priorSection ?? expect.unreachable());
  const earlierGuide = prior.getByText("skill://earlier-guide");
  const partialGuide = prior.getByText("skill://unverified-earlier-guide");
  const guideStatus = (guide: HTMLElement) =>
    guide.closest("li")?.querySelector("strong")?.textContent;
  const loaded = guideStatus(page.getByText("skill://comparison-guide"));
  const unknown = guideStatus(page.getByText("skill://unverified-guide"));
  const failed = guideStatus(page.getByText("skill://failed-guide"));
  expect(earlierGuide.closest("li")?.querySelector("time")?.dateTime).toBe(
    "2024-12-31T22:10:00.000Z"
  );
  expect(partialGuide.closest("li")?.querySelector("time")?.dateTime).toBe(
    "2024-12-31T22:11:00.000Z"
  );
  expect(loaded).toBeTruthy();
  expect(unknown).toBeTruthy();
  expect(failed).toBeTruthy();
  expect(unknown).not.toBe(loaded);
  expect(unknown).not.toBe(failed);
  expect(guideStatus(earlierGuide)).toBe(loaded);
  expect(guideStatus(partialGuide)).toBe(unknown);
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
    coverage: [completeTranscript],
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
  { code: "skill_subagents_replaced", status: 409 },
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

test("an unplaceable call leaves the offered guide unknown beside its timing reason", () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { host, sessionId } = session;
  const params = { issue: issue.key, host, session: sessionId, generation: receipt.generation };
  const offered = "offered-guide";
  const comparison = "comparison-guide";
  const detail = "The fixture call has no recorded start time.";
  client.setQueryData(["/api/timeline/skills", selection, params], {
    receipt: {
      ...receipt,
      coverage: [
        ...receipt.coverage,
        { source: "skill call time unknown", host, through: null, state: "unknown", detail },
      ],
    },
    sessions: [
      {
        sessionId,
        parentSession: null,
        role: null,
        workerRole: role.role,
        depth: null,
        callsObserved: null,
        reads: [
          {
            id: "comparison-read",
            at: session.startedAt,
            name: comparison,
            file: null,
            method: "skill-uri",
            state: "loaded",
            reason: null,
          },
        ],
        offered: [offered],
        earlierReads: [],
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
  const coverage = page.getByRole("status", { name: "Skill read coverage" });
  expect(coverage.getAttribute("data-state")).toBe("unknown");
  expect(coverage.textContent).toContain(detail);
  expect(page.getByText(`skill://${comparison}`)).toBeDefined();
  const summaries = Array.from(document.body.querySelectorAll("summary"));
  const status = summaries.find((summary) => summary.textContent?.includes(detail));
  expect(status?.textContent).toContain("Unknown");
  expect(status?.parentElement?.querySelector("li")?.textContent).toBe(offered);
  expect(summaries.some((summary) => summary.textContent?.includes("Not observed"))).toBe(false);
});

test("both parent Skills timeouts leave a confirmed child actionable", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { host, sessionId } = session;
  const trialSelection: Selection = {
    ...selection,
    scope: { kind: "experiments", ids: [experiment.key] },
  };
  const trialReceipt = { ...receipt, scope: trialSelection.scope };
  const child = { sessionId: "confirmed-child", role: "reviewer" };
  const childGuide = "child-guide";
  const defaultTimeout = "The fixture's complete Skills read timed out.";
  const windowTimeout = "The fixture's window Skills read timed out.";
  const fetchSkills = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (url: RequestInfo | URL) => {
        const { pathname, searchParams } = new URL(String(url), "http://activity.test/");
        const selected = searchParams.get("session");
        if (pathname === "/api/timeline/skills" && selected === sessionId) {
          return Response.json(
            {
              error: {
                code: "skills_timeout",
                message: searchParams.get("period") === "window" ? windowTimeout : defaultTimeout,
              },
            },
            { status: 503 }
          );
        }
        if (pathname === "/api/timeline/skill-subagents" && selected === sessionId) {
          return Response.json({
            receipt: trialReceipt,
            subagents: [child],
            total: 1,
            next: null,
          });
        }
        if (selected !== child.sessionId || searchParams.get("parent") !== sessionId)
          throw new Error("Unexpected Skills selection");
        if (pathname === "/api/timeline/skill-subagents")
          return Response.json({ receipt: trialReceipt, subagents: [], total: 0, next: null });
        if (pathname !== "/api/timeline/skills") throw new Error("Unexpected Skills endpoint");
        return Response.json({
          receipt: trialReceipt,
          sessions: [
            {
              sessionId: child.sessionId,
              parentSession: null,
              role: null,
              workerRole: child.role,
              depth: null,
              callsObserved: 1,
              reads: [
                {
                  id: "child-read",
                  at: session.startedAt,
                  name: childGuide,
                  file: null,
                  method: "skill-uri",
                  state: "loaded",
                  reason: null,
                },
              ],
              offered: null,
              earlierReads: [],
            },
          ],
        } satisfies SessionSkills);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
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
    expect(await page.findByText(windowTimeout, { exact: false })).toBeDefined();
    const childButton = await page.findByRole("button", {
      name: `${child.role} · ${child.sessionId}`,
    });
    fireEvent.click(childButton);
    expect(await page.findByText(`skill://${childGuide}`)).toBeDefined();
  } finally {
    fetchSkills.mockRestore();
  }
});

const heldDetail = "The fixture import paused before publishing its transcript index.";
const lagThrough = "2025-01-01T17:43:00.000Z";
const otherTranscript: Coverage = {
  source: "transcripts",
  host: "host-b",
  through: null,
  state: "partial",
  detail: "Another fixture host is held.",
};
const hostCoverageCases: {
  name: string;
  coverage: Coverage[];
  label?: RegExp;
  detail?: string;
  withheldThrough?: string;
}[] = [
  { name: "complete with another host held", coverage: [otherTranscript, completeTranscript] },
  {
    name: "held",
    coverage: [
      { ...completeTranscript, through: lagThrough, state: "partial", detail: heldDetail },
    ],
    label: /partial/i,
    detail: heldDetail,
    withheldThrough: "17:43",
  },
  {
    name: "finite lag",
    coverage: [{ ...completeTranscript, through: lagThrough, state: "partial" }],
    label: /partial/i,
    detail: "17:43",
  },
  {
    name: "missing",
    coverage: [{ ...completeTranscript, host: otherTranscript.host }],
    label: /unknown/i,
  },
  {
    name: "unknown",
    coverage: [{ ...completeTranscript, through: null, state: "unknown" }],
    label: /unknown/i,
  },
];
const comparison: SkillRead = {
  id: "selected-host-comparison",
  at: session.startedAt,
  name: "comparison-guide",
  file: null,
  method: "skill-uri",
  state: "loaded",
  reason: null,
};
const issueTarget = { kind: "issue", key: issue.key, row: issue } as const;

test.each(
  hostCoverageCases.flatMap((entry) => [
    { ...entry, read: false },
    { ...entry, read: true },
  ])
)(
  "Skills uses selected-host response coverage when $name (comparison read: $read)",
  async ({ coverage, label, detail, withheldThrough, read }) => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
    const params = {
      issue: issue.key,
      host: session.host,
      session: session.sessionId,
      generation: receipt.generation,
    };
    client.setQueryData(["/api/timeline/skills", selection, params], {
      receipt: { ...receipt, coverage: [...receipt.coverage, ...coverage] },
      sessions: [
        {
          sessionId: session.sessionId,
          parentSession: null,
          role: null,
          workerRole: role.role,
          depth: null,
          callsObserved: read ? 1 : 0,
          reads: read ? [comparison] : [],
          offered: ["unread-fixture-offer"],
          earlierReads: [],
        },
      ],
    } satisfies SessionSkills);
    client.setQueryData(["/api/timeline/skill-subagents", selection, { ...params, offset: "0" }], {
      receipt,
      subagents: [],
      total: 0,
      next: null,
    });
    const page = renderInspector(
      { kind: "session", role, session, group: issueTarget },
      () => undefined,
      { client }
    );
    const panel = await openInspectorPanel(page, "Skills");
    const status = panel.queryByRole("status", { name: "Skill read coverage" });
    const complete = coverage.includes(completeTranscript);
    expect(panel.getAllByText("unread-fixture-offer").length).toBeGreaterThan(0);
    expect(panel.queryByText(otherTranscript.detail ?? "")).toBeNull();
    expect(panel.queryByText(/not observed/i) !== null).toBe(complete && read);
    if (read) expect(panel.getByText("skill://comparison-guide")).toBeDefined();
    if (complete && !read) expect(status?.getAttribute("data-state")).toBe("empty");
    if (!complete) {
      expect(status).not.toBeNull();
      expect(status?.getAttribute("data-state")).not.toBe("empty");
      expect(status?.textContent).not.toMatch(/no tool calls/i);
      if (label) expect(status?.textContent).toMatch(label);
      if (detail) expect(status?.textContent).toContain(detail);
      if (withheldThrough) expect(status?.textContent).not.toContain(withheldThrough);
    }
  }
);

test("Skills shows inventory and subagent replacement while confirmed evidence stays visible", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const params = {
    issue: issue.key,
    host: session.host,
    session: session.sessionId,
    generation: receipt.generation,
  };
  const inventoryDetail = "The fixture importer replaced the older inventory blocks.";
  const childDetail = "Some fixture child links cannot be verified after compaction.";
  client.setQueryData(["/api/timeline/skills", selection, params], {
    receipt: {
      ...receipt,
      coverage: [
        completeTranscript,
        {
          source: "skill offer inventory unknown",
          host: session.host,
          through: null,
          state: "unknown",
          detail: inventoryDetail,
        },
      ],
    },
    sessions: [
      {
        sessionId: session.sessionId,
        parentSession: null,
        role: null,
        workerRole: role.role,
        depth: null,
        callsObserved: 1,
        reads: [comparison],
        offered: null,
        earlierReads: [],
      },
    ],
  } satisfies SessionSkills);
  client.setQueryData(["/api/timeline/skill-subagents", selection, { ...params, offset: "0" }], {
    receipt: {
      ...receipt,
      coverage: [
        completeTranscript,
        {
          source: "skill subagents replaced",
          host: session.host,
          through: null,
          state: "partial",
          detail: childDetail,
        },
      ],
    },
    subagents: [{ sessionId: "confirmed-child", role: "reviewer" }],
    total: 1,
    next: null,
  });
  const page = renderInspector(
    { kind: "session", role, session, group: issueTarget },
    () => undefined,
    { client }
  );
  const panel = await openInspectorPanel(page, "Skills");
  expect(panel.getByText(inventoryDetail, { exact: false })).toBeDefined();
  expect(panel.getByText(childDetail, { exact: false })).toBeDefined();
  expect(panel.getByText("skill://comparison-guide")).toBeDefined();
  expect(panel.getByRole("button", { name: /confirmed-child/ })).toBeDefined();
  expect(panel.queryByText(/not observed/i)).toBeNull();
});

test.each([
  { name: "a retained visit", hasSession: true, replaced: false },
  { name: "a confirmed visit alongside one lost to replacement", hasSession: true, replaced: true },
  { name: "only a replaced visit", hasSession: false, replaced: true },
  { name: "a measured empty list", hasSession: false, replaced: false },
])("Workflow skills renders $name", async ({ hasSession, replaced }) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const params = { issue: issue.key, generation: receipt.generation };
  const detail =
    "A fixture visit named a transcript whose committed revision is no longer retained.";
  const replacement: Coverage = {
    source: "workflow skill sessions replaced",
    host: session.host,
    through: null,
    state: "partial",
    detail,
  };
  client.setQueryData(["/api/timeline/workflow-skill-sessions", selection, params], {
    receipt: { ...receipt, coverage: [...receipt.coverage, ...(replaced ? [replacement] : [])] },
    sessions: hasSession
      ? [{ host: session.host, sessionId: "confirmed-visit", role: "reviewer" }]
      : [],
    truncated: false,
  });
  const page = renderInspector({ kind: "group", group: issueTarget }, () => undefined, { client });
  const panel = await openInspectorPanel(page, "Workflow skills");
  expect(panel.queryByRole("button", { name: /confirmed-visit/ }) !== null).toBe(hasSession);
  expect(panel.queryByText(detail, { exact: false }) !== null).toBe(replaced);
  expect(panel.queryByText(/no additional sessions/i) !== null).toBe(!hasSession && !replaced);
});
