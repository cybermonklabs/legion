import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Artifact, IssueDetails } from "@legion/contracts";
import type { IssueChecksV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { conversationPage } from "../conversation-tree/tree-fixtures";
import { DocumentRuntime } from "../doc/runtime";
import { VERIFICATION_SLUG } from "../issue-page/verification-filter/verification-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { issue, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { IssuePage } from "./IssuePage";

const PAGE = `/issues/${issue.key}`;

const VERIFICATION: Artifact = {
  ...specArtifact,
  id: "artifact-verification",
  name: "verification.md",
  primary: false,
  ref_key: `${issue.key}/${VERIFICATION_SLUG}`,
  slug: VERIFICATION_SLUG,
  versions: [],
};

const specOfSize = (number: number, size: number): Artifact[] => [
  {
    ...specArtifact,
    versions: [
      {
        authors: [],
        created_at: `2026-09-09T0${number}:00:00Z`,
        named: false,
        number,
        size,
        summary: null,
      },
    ],
  },
];

const NEVER_WRITTEN: IssueDetails = {
  ...issue,
  artifacts: specOfSize(1, 0),
  conversation_nodes: false,
};
const WRITTEN: IssueDetails = { ...NEVER_WRITTEN, artifacts: specOfSize(1, 12) };

let opened = WRITTEN;
let tree = Promise.withResolvers<void>();
let undo: (() => void)[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  tree = Promise.withResolvers();
  answerIssuePageReads((id) => opened.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(
    http.get("/api/v2/issues/:key/tree", async () => {
      await tree.promise;
      return Response.json(conversationPage([]));
    }),
    http.get("/api/v2/issues/:key/checks", () =>
      Response.json({
        issue: issue.key,
        items: [],
        limit: 200,
        offset: 0,
        total: 0,
        verification_artifact_id: VERIFICATION.id,
      } satisfies IssueChecksV2)
    )
  );
  const spies = [
    spyOn(api, "getIssue").mockImplementation(async () => opened),
    spyOn(api, "getMyState").mockResolvedValue({
      [issue.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ];
  undo = spies.map((spy) => () => spy.mockRestore());
});

afterEach(() => {
  tree.resolve();
  for (const step of undo) step();
});

function Address() {
  return <output data-testid="address">{useLocation().pathname}</output>;
}

function drawPage(path: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const { callbacks, runtime } = fakeDocumentRuntime({ text: "The words" });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <Address />
              <Routes>
                <Route element={<IssuePage />} path="/issues/:key/*" />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  undo.unshift(view.unmount);
  return { callbacks, client };
}

const panelOf = (id: string): HTMLElement => {
  const panel = document.getElementById(id);
  if (panel === null) throw new Error(`the page draws no ${id}`);
  return panel;
};

for (const { later, name, panel = "issue-spec-panel", path = PAGE, start } of [
  {
    later: { artifacts: specOfSize(2, 0) },
    name: "a written Spec that a person emptied",
    start: WRITTEN,
  },
  {
    later: { conversation_nodes: true },
    name: "a written Spec when the first row is written in the conversation",
    start: WRITTEN,
  },
  {
    later: { conversation_nodes: true },
    name: "the empty Spec of a child when the first row is written in the conversation",
    start: { ...NEVER_WRITTEN, parent: "CORE-9" },
  },
  {
    later: { conversation_nodes: true },
    name: "an unwritten Verification document when the first row is written in the conversation",
    panel: "issue-verification-panel",
    path: `${PAGE}/verification`,
    start: {
      ...NEVER_WRITTEN,
      artifacts: [specArtifact, VERIFICATION],
      verification_artifact_id: VERIFICATION.id,
    },
  },
] satisfies readonly {
  later: Partial<IssueDetails>;
  name: string;
  panel?: string;
  path?: string;
  start: IssueDetails;
}[]) {
  test(`a later read leaves the open editor of ${name} where it stands, at the same address`, async () => {
    opened = start;
    const { callbacks, client } = drawPage(path);
    await waitFor(() => expect(callbacks).toHaveLength(1));
    act(() => callbacks[0]?.onSynced());
    const editor = await within(panelOf(panel)).findByRole("article", { name: "Document" });
    const stands = (when: string) => {
      expect(screen.getByTestId("address").textContent, when).toBe(path);
      expect(panelOf(panel).contains(editor), `${when}, the editor is on the page`).toBe(true);
    };
    act(() => {
      client.setQueryData(issueQuery(issue.key).queryKey, { ...start, ...later });
    });
    await afterFrameAndTasks();
    stands("while the tree is read");
    await act(async () => tree.resolve());
    await afterFrameAndTasks();
    stands("once the tree is read");
  });
}
