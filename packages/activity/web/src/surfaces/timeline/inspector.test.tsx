import { expect, mock, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Receipt, Selection } from "../../../../shared/contract";
import type { IssueRow, RoleRow, SessionRow } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import type { Target } from "./inspector";

const { fireEvent, render, within } = await registerDom("http://activity.test/");
// The inspector imports React DOM, which must load after the DOM registration above.
const { Inspector } = await import("./inspector");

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
  endedAt: null,
  evidence: ["claim"],
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};

function renderInspector(target: Target, ask: (selection: Selection, question?: string) => void) {
  render(
    <QueryClientProvider client={new QueryClient()}>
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

// Fails if an experiment session offers Ask, which accepts only issue trees.
test("an experiment session has no Ask button", () => {
  const page = renderInspector(
    {
      kind: "session",
      role,
      session,
      group: {
        kind: "experiment",
        key: "exp-1",
        row: {
          id: "exp-1",
          sessions: 1,
          buckets: [0, 1],
          timeByState: null,
          timeByPart: null,
          partialWorkSessions: 0,
          activityThrough: null,
          marks: [],
        },
      },
    },
    () => undefined
  );
  expect(page.queryByRole("button", { name: /^Ask about/ })).toBeNull();
});
