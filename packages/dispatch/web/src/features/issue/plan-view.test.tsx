import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Artifact, ArtifactBlock, IssueDetails } from "@legion/contracts";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { BrowserRouter, MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { conversationPage, KEY } from "../conversation-tree/tree-fixtures";
import { stepBlock, VIEW_IDS, viewNodes } from "../conversation-tree/views/view-fixtures";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue-page/IssuePage";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PLAN_WORDS = "The whole written plan, with its tables and charts.";

const STEP_WORDS: Record<string, string> = {
  t1: "Draw the requirements above the plan.",
  t2: "Refuse a check that cannot fail.",
};

const requirement = (id: string): string => `dispatch://requirement/${id}`;

function documentOf(name: "spec" | "plan"): Artifact {
  return {
    created_at: "2026-12-20T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: `artifact-${name}`,
    issue_key: KEY,
    kind: "doc",
    name: `${name}.md`,
    primary: name === "spec",
    project: "CORE",
    ref_key: `${KEY}/${name}-md`,
    session_id: null,
    slug: name === "spec" ? "spec" : "plan-md",
    versions: [],
  };
}

const PLAN = documentOf("plan");

const ISSUE: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [documentOf("spec"), PLAN],
  assignee: null,
  blocked_by: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  conversation_nodes: true,
  created_at: "2026-12-20T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: KEY,
  labels: [],
  last_seen: null,
  last_seq: 1,
  needs: [],
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: PLAN.id,
  primary_artifact_id: "artifact-spec",
  priority: null,
  priority_from: null,
  progress: { children: null, tasks: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: null,
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  takeable_at: null,
  title: "Draw the plan from the tree",
  updated_at: "2026-12-20T00:00:00Z",
  verification_artifact_id: "",
};

let issue: IssueDetails = ISSUE;
let spies: Mock<(...args: never[]) => unknown>[] = [];

beforeEach(() => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  issue = ISSUE;
  answerIssuePageReads((id) => ISSUE.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(
    http.get("/api/v2/artifacts/:id", () => Response.json({ blocks: [] })),
    http.get("/api/v1/reference-targets", ({ request }) =>
      Response.json({
        targets: new URL(request.url).searchParams.getAll("ref").map((ref) => {
          const id = ref.split("#b-")[1] ?? "";
          const words = STEP_WORDS[id];
          return {
            gone: false,
            kind: "block",
            name:
              words === undefined
                ? "A statement of the spec."
                : stepBlock(id, words, [requirement(VIEW_IDS.r1)]),
            ref,
          };
        }),
      })
    ),
    http.get("/api/v2/issues/:key/tree", () => Response.json(conversationPage(viewNodes())))
  );
  spies = [
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "getIssue").mockImplementation(async () => issue),
    spyOn(api, "getMyState").mockResolvedValue({
      [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ] as never;
});

let close = (): void => {};
afterEach(() => {
  close();
  close = () => {};
  for (const spy of spies) spy.mockRestore();
});

function Address() {
  const { hash, pathname, search } = useLocation();
  return <output data-testid="address">{`${pathname}${search}${hash}`}</output>;
}

function openPlan(path = `/issues/${KEY}/plan`, { browser = false }: { browser?: boolean } = {}) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const runtime: FakeDocumentRuntime = fakeDocumentRuntime({ text: PLAN_WORDS });
  const told = new Set<ConnectionCallbacks>();
  const drawWords = () => {
    for (const callbacks of runtime.callbacks) {
      if (told.has(callbacks)) continue;
      told.add(callbacks);
      callbacks.onSynced();
    }
  };
  const page = (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            <Address />
            <Routes>
              <Route element={<IssuePage />} path="/issues/:key/*" />
            </Routes>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </KeymapProvider>
    </QueryClientProvider>
  );
  if (browser) window.history.pushState(null, "", path);
  const view = render(
    browser ? (
      <BrowserRouter>{page}</BrowserRouter>
    ) : (
      <MemoryRouter initialEntries={[path]}>{page}</MemoryRouter>
    )
  );
  close = view.unmount;
  return { client, drawWords: () => act(drawWords), runtime };
}

const VERIFICATION: Artifact = {
  ...documentOf("spec"),
  id: "artifact-verification",
  name: "verification.md",
  primary: false,
  ref_key: `${KEY}/verification-md`,
  slug: "verification-md",
};

function written(artifact: Artifact): Artifact {
  const version = { authors: [], created_at: artifact.created_at, named: false, number: 1 };
  return { ...artifact, versions: [{ ...version, size: 40, summary: null }] };
}

function typedBlock(id: string, type: string): ArtifactBlock {
  const references = { asks: 0, comments: 0 };
  return { attributes: [], from: 0, id, references, to: 1, token: `sha256:${id}`, type };
}

const DOCUMENT_BLOCKS: Readonly<Record<string, readonly ArtifactBlock[]>> = {
  "artifact-spec": [typedBlock("r1", "requirement")],
  [VERIFICATION.id]: [typedBlock("c1", "check")],
  [PLAN.id]: [typedBlock("t1", "plan_task"), typedBlock("p1", "paragraph")],
};

const THREE_DOCUMENTS: IssueDetails = {
  ...ISSUE,
  artifacts: [written(documentOf("spec")), written(VERIFICATION), written(PLAN)],
  verification_artifact_id: VERIFICATION.id,
};

const TREE_REQUIREMENT_ROW = `conversation?conversation=tree&row=requirement%2F${VIEW_IDS.r1}`;

test.each([
  ["a requirement that only the spec holds", "plan#b-r1", "spec#b-r1", "Spec", "r1"],
  [
    "a check that only the Verification document holds",
    "spec#b-c1",
    "verification#b-c1",
    "Verification",
    "c1",
  ],
  ["a plan task, off the Plan address", "verification#b-t1", "plan#b-t1", "Plan", undefined],
  ["a paragraph of the written plan", "plan#b-p1", "artifacts/plan-md#b-p1", "Artifacts", "p1"],
  [
    "a requirement of the tree",
    `plan#b-${VIEW_IDS.r1}`,
    TREE_REQUIREMENT_ROW,
    "Conversation",
    undefined,
  ],
  [
    "a requirement of the tree, on Verification",
    `verification#b-${VIEW_IDS.r1}`,
    TREE_REQUIREMENT_ROW,
    "Conversation",
    undefined,
  ],
  ["a plan task on the Plan address stays", "plan#b-t1", "plan#b-t1", "Plan", undefined],
  ["the spec's requirement on the Spec address stays", "spec#b-r1", "spec#b-r1", "Spec", "r1"],
])(
  "on the new page, %s, named by the fragment of /%s, opens at /%s, and Back leaves it",
  async (_what, from, to, tab, focused) => {
    issue = THREE_DOCUMENTS;
    answerRequests(
      http.get("/api/v2/artifacts/:id", ({ params }) =>
        Response.json({ blocks: DOCUMENT_BLOCKS[String(params.id)] ?? [] })
      )
    );
    window.history.replaceState(null, "", "/inbox");
    const page = openPlan(`/issues/${KEY}/${from}`, { browser: true });
    await waitFor(() =>
      expect(screen.getByTestId("address").textContent).toBe(`/issues/${KEY}/${to}`)
    );
    await waitFor(() =>
      expect(screen.getByRole("tab", { selected: true }).textContent).toStartWith(tab)
    );
    if (focused !== undefined) {
      await waitFor(() => {
        page.drawWords();
        expect(page.runtime.editors.flatMap((editor) => editor.focusedBlocks)).toContain(focused);
      });
    }
    act(() => window.history.back());
    await waitFor(() => expect(window.location.pathname).toBe("/inbox"));
    window.history.replaceState(null, "", "/");
  }
);

test("on the new page, a fragment's address draws its own view at once while the documents' blocks are read, and moves only once they say another document holds the block", async () => {
  issue = THREE_DOCUMENTS;
  const held = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/artifacts/:id", async ({ params }) => {
      await held.promise;
      return Response.json({ blocks: DOCUMENT_BLOCKS[String(params.id)] ?? [] });
    })
  );
  window.history.replaceState(null, "", "/inbox");
  openPlan(`/issues/${KEY}/plan#b-r1`, { browser: true });
  await waitFor(() =>
    expect(screen.getByRole("tab", { selected: true }).textContent).toStartWith("Plan")
  );
  await waitFor(() =>
    expect(document.querySelector("[data-plan-body]")?.getAttribute("aria-busy")).toBe("true")
  );
  expect(screen.queryByText("Loading issue…")).toBeNull();
  expect(screen.getByTestId("address").textContent).toBe(`/issues/${KEY}/plan#b-r1`);
  held.resolve();
  await waitFor(() =>
    expect(screen.getByTestId("address").textContent).toBe(`/issues/${KEY}/spec#b-r1`)
  );
  window.history.replaceState(null, "", "/");
});
