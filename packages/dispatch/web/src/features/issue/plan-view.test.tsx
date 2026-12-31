import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { api } from "../../api/client";
import { artifactBlocksQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "../../api/types";
import { type ConversationNode, conversationTreeKey } from "../conversation-tree/conversation-wire";
import { conversationPage, KEY, treeNode } from "../conversation-tree/tree-fixtures";
import {
  stepBlock,
  VIEW_IDS,
  VIEW_ROWS,
  viewNodes,
} from "../conversation-tree/views/view-fixtures";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { stepRecord } from "../steps/step-record-fixture";
import { IssuePage } from "./IssuePage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PLAN_WORDS = "The whole written plan, with its tables and charts.";

const STEP_WORDS: Record<string, string> = {
  t1: "Draw the requirements above the plan.",
  t2: "Refuse a check that cannot fail.",
};

const SPEC_BLOCK = `dispatch://${KEY}/spec#b-r1`;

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

function planStep(id: string, serves: readonly string[]): ArtifactBlock {
  return {
    attributes: [{ kind: "block[]", name: "serves", value: serves.join(" ") }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 4,
    token: `sha256:${id}-${serves.length}`,
    type: "plan_task",
  };
}

let blocks: readonly ArtifactBlock[] = [];
let tree: () => Promise<readonly ConversationNode[]>;
let treeReads = 0;
let spies: Mock<(...args: never[]) => unknown>[] = [];
let runs: Mock<typeof api.listSteps>;

beforeEach(() => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  blocks = [];
  tree = async () => viewNodes();
  treeReads = 0;
  answerIssuePageReads((id) => ISSUE.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(
    http.get("/api/v1/artifacts/:id/blocks", ({ params }) =>
      Response.json(params.id === PLAN.id ? blocks : [])
    ),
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
    http.get("/api/v2/issues/:key/tree", async () => {
      treeReads += 1;
      return Response.json(conversationPage(await tree()));
    })
  );
  runs = spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] });
  spies = [
    runs,
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "getMyState").mockResolvedValue({
      [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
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

function openPlan(path = `/issues/${KEY}/plan`) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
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
  const view = render(
    <MemoryRouter initialEntries={[path]}>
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
    </MemoryRouter>
  );
  close = view.unmount;
  return { client, drawWords: () => act(drawWords), runtime };
}

function panel(): HTMLElement {
  const found = document.getElementById("issue-plan-panel");
  if (found === null) throw new Error("the page draws no Plan view");
  return found;
}

const part = (): HTMLElement | null => panel().querySelector('[data-tree-view="plan"]');

async function planWords({ drawWords }: { drawWords: () => void }): Promise<HTMLElement> {
  const written = await screen.findByTestId("plan-tab");
  await waitFor(() => {
    drawWords();
    expect(written.textContent).toContain(PLAN_WORDS);
  });
  await waitFor(() =>
    expect(within(written).queryByText("Loading tasks…"), "the tasks are read").toBeNull()
  );
  return written;
}

function stepsUnder(row: string): string[] {
  const under = part()?.querySelector(`[data-view-requirement="${row}"]`);
  return [...(under?.querySelectorAll("[data-view-step]") ?? [])].map(
    (step) => step.getAttribute("data-view-step") ?? ""
  );
}

function shape(written: HTMLElement): string {
  return written.innerHTML.replaceAll(/(?:_r_[0-9a-z]+_|radix-[^"]+)/gu, "id");
}

test("where a step serves a requirement of the tree, the tree's requirements stand with their steps above the written plan, which stays whole", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r2), SPEC_BLOCK]), planStep("t2", [SPEC_BLOCK])];
  const page = openPlan();
  const written = await planWords(page);
  await waitFor(() => expect(part()).not.toBeNull());
  expect([...panel().children]).toEqual([part(), written] as Element[]);
  expect(
    [...(part()?.querySelectorAll("[data-view-requirement]") ?? [])].map((row) =>
      row.getAttribute("data-view-requirement")
    )
  ).toEqual([VIEW_ROWS.r1, VIEW_ROWS.r2, VIEW_ROWS.r3, VIEW_ROWS.r4]);
  expect(stepsUnder(VIEW_ROWS.r1)).toEqual([]);
  expect(stepsUnder(VIEW_ROWS.r2)).toEqual(["t1"]);
  await waitFor(() => expect(part()?.textContent).toContain(STEP_WORDS.t1));
  expect(part()?.textContent).not.toContain(STEP_WORDS.t2);
  const tasks = within(written).getAllByTestId("plan-task");
  expect(tasks.map((task) => task.dataset.planTask)).toEqual(["t1", "t2"]);
  expect(within(written).getByText("Other task runs")).not.toBeNull();
  const whole = shape(written);
  close();

  tree = async () => [];
  const beside = openPlan();
  const alone = await planWords(beside);
  await waitFor(() => expect(treeReads).toBe(2));
  await afterFrameAndTasks();
  expect([...panel().children]).toEqual([alone]);
  expect(shape(alone), "the written plan is drawn otherwise beside the tree").toBe(whole);
});

test("where no step serves a requirement that stands in the tree, the view is the written plan alone, and only a plan that names such a requirement reads the tree", async () => {
  const elsewhere = requirement("00000000-0000-4000-8000-000000000001");
  const cases: readonly [string, readonly ArtifactBlock[], number][] = [
    ["a plan without steps", [], 0],
    ["a step that serves the spec", [planStep("t1", [SPEC_BLOCK])], 0],
    ["a step that serves a rejected one", [planStep("t1", [requirement(VIEW_IDS.rGone)])], 1],
    ["a step that serves one of another issue", [planStep("t1", [elsewhere])], 1],
  ];
  for (const [name, plan, reads] of cases) {
    blocks = plan;
    treeReads = 0;
    const page = openPlan();
    const written = await planWords(page);
    await waitFor(() => expect(treeReads, name).toBe(reads));
    await afterFrameAndTasks();
    expect([...panel().children], name).toEqual([written]);
    expect(treeReads, name).toBe(reads);
    close();
  }
});

test("no other view of the issue reads the plan's blocks, names or runs for it", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  let planReads = 0;
  answerRequests(
    http.get("/api/v1/artifacts/:id/blocks", ({ params }) => {
      if (params.id === PLAN.id) planReads += 1;
      return Response.json(params.id === PLAN.id ? blocks : []);
    })
  );
  const page = openPlan(`/issues/${KEY}/spec`);
  const user = userEvent.setup();
  await waitFor(() => expect(document.querySelector('[data-tree-view="spec"]')).not.toBeNull());
  await afterFrameAndTasks();
  expect(planReads).toBe(0);
  await user.keyboard("tp");
  await planWords(page);
  await waitFor(() => expect(part()).not.toBeNull());
  expect({ planReads, runs: runs.mock.calls.length, treeReads }).toEqual({
    planReads: 1,
    runs: 0,
    treeReads: 1,
  });
});

test("a step that the plan comes to point at a second requirement stands under both without a reload, and under one again once the plan takes it back", async () => {
  const one = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  blocks = one;
  const page = openPlan();
  const { client } = page;
  await planWords(page);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]));
  expect(stepsUnder(VIEW_ROWS.r3)).toEqual([]);
  const drawn = part();
  const changed = (next: readonly ArtifactBlock[]) =>
    act(async () => {
      blocks = next;
      await client.invalidateQueries({ queryKey: artifactBlocksQuery(PLAN.id).queryKey });
    });

  await changed([planStep("t1", [requirement(VIEW_IDS.r1), requirement(VIEW_IDS.r3)])]);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r3)).toEqual(["t1"]));
  expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]);

  await changed(one);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r3)).toEqual([]));
  expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]);
  expect(part(), "the part was drawn anew").toBe(drawn);
  expect(treeReads).toBe(1);
});

test("a step's state comes with the runs that the reader opens below, and the view reads no runs for it before", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  runs.mockResolvedValue({
    issue: KEY,
    tasks: [
      {
        document: { artifact_id: PLAN.id, version: 1 },
        needs: [],
        planned: [],
        steps: [
          stepRecord({
            id: "run-1",
            plan_document: { artifact_id: PLAN.id, version: 1 },
            result: "failed",
            task: "t1",
          }),
        ],
        task: "t1",
      },
    ],
  } as IssueSteps);
  const page = openPlan();
  const written = await planWords(page);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]));
  const state = () => part()?.querySelector("[data-view-step-state]")?.textContent;
  expect(state()).toBeUndefined();
  expect(runs).not.toHaveBeenCalled();
  await userEvent.setup().click(within(written).getByText("Steps and runs"));
  await waitFor(() => expect(state()).toBe("failed"));
});

test("a step's link opens the step in the written plan and is kept in the address, and a second press opens it again", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const page = openPlan(`/issues/${KEY}/plan?conversation=tree`);
  const { runtime } = page;
  await planWords(page);
  await waitFor(() => expect(part()).not.toBeNull());
  const link = part()?.querySelector<HTMLAnchorElement>('a[data-view-open-step="t1"]');
  if (link == null) throw new Error("the step has no link");
  const address = `/issues/${KEY}/plan?conversation=tree#b-t1`;
  expect(link.getAttribute("href")).toBe(address);
  const opened = () =>
    runtime.editors.flatMap((editor) => editor.focusedBlocks).filter((block) => block === "t1")
      .length;
  expect(opened()).toBe(0);
  const user = userEvent.setup();
  await user.click(link);
  expect(screen.getByTestId("address").textContent).toBe(address);
  await waitFor(() => expect(opened()).toBeGreaterThan(0));
  await afterFrameAndTasks();
  const first = opened();
  await user.click(link);
  expect(opened(), "the second press opened nothing").toBeGreaterThan(first);
  expect(screen.getByTestId("address").textContent).toBe(address);
});

test("a requirement written while the reader is on Plan comes in its place in the tree", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const page = openPlan();
  const { client } = page;
  await planWords(page);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]));
  const nodes = viewNodes();
  const added = treeNode(
    {
      id: "6b2e8d14-3f57-4a90-8c61-2d9e7f4b1a38",
      kind: "requirement",
      made_at: "2026-12-20T11:30:00Z",
      text: "Each step says which requirement it serves.",
    },
    nodes.find((node) => node.id === VIEW_IDS.q1) ?? null
  );
  await act(async () => {
    client.setQueryData(conversationTreeKey(KEY), {
      pageParams: [null],
      pages: [conversationPage([...nodes, added])],
    });
  });
  await waitFor(() =>
    expect(
      part()?.querySelector(`[data-view-requirement$="${added.id}"] [data-view-no-step]`)
        ?.textContent
    ).toBe("No step yet")
  );
});

const PART_HEIGHT = 300;

function layOutPlan(): { scrolled: () => number; restore: () => void; resize: () => void } {
  const sizes = installResizeObserver();
  let scroll = 0;
  const above = () => (part() === null ? 0 : PART_HEIGHT);
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.id === "issue-plan-panel") return new DOMRect(0, 200 - scroll, 800, above() + 900);
    if (this.getAttribute("data-testid") === "plan-tab") {
      return new DOMRect(0, 200 + above() - scroll, 800, 900);
    }
    if (this.hasAttribute("data-view-requirement")) return new DOMRect(0, 200 - scroll, 800, 60);
    return new DOMRect(0, -1000, 0, 0);
  });
  const boxes = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
    this: Element
  ) {
    return (this.closest("[hidden]") === null ? [new DOMRect(0, 0, 1, 1)] : []) as never;
  });
  const by = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scroll += y;
  }) as never);
  const top = Object.getOwnPropertyDescriptor(window, "scrollY");
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scroll });
  return {
    resize: () => sizes.resize(),
    restore: () => {
      if (top === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", top);
      by.mockRestore();
      boxes.mockRestore();
      rects.mockRestore();
      sizes.restore();
    },
    scrolled: () => scroll,
  };
}

test("the written plan does not wait for the tree, and a tree that answers later leaves the plan's words where the reader sees them", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const answer = Promise.withResolvers<readonly ConversationNode[]>();
  tree = () => answer.promise;
  const layout = layOutPlan();
  try {
    const page = openPlan();
    const written = await planWords(page);
    await waitFor(() => expect(within(written).getAllByTestId("plan-task")).toHaveLength(1));
    await waitFor(() => expect(treeReads).toBe(1));
    layout.resize();
    expect(part()).toBeNull();
    expect(layout.scrolled()).toBe(0);
    const before = written.getBoundingClientRect().top;
    await act(async () => answer.resolve(viewNodes()));
    await waitFor(() => expect(part()).not.toBeNull());
    layout.resize();
    expect(written.getBoundingClientRect().top).toBe(before);
    expect(layout.scrolled()).toBe(PART_HEIGHT);
  } finally {
    close();
    close = () => {};
    layout.restore();
  }
});

test("the requirements that come before the plan's words are drawn move nothing, then or when the words come", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const layout = layOutPlan();
  try {
    const page = openPlan();
    await waitFor(() => expect(part()).not.toBeNull());
    layout.resize();
    expect(layout.scrolled()).toBe(0);
    await planWords(page);
    layout.resize();
    expect(layout.scrolled()).toBe(0);
  } finally {
    close();
    close = () => {};
    layout.restore();
  }
});
