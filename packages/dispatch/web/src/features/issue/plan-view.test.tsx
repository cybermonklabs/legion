import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "@legion/contracts";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { artifactBlocksQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { type ConversationNode, conversationTreeKey } from "../conversation-tree/conversation-wire";
import { conversationPage, KEY, treeNode } from "../conversation-tree/tree-fixtures";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import {
  stepBlock,
  VIEW_IDS,
  VIEW_ROWS,
  viewNodes,
} from "../conversation-tree/views/view-fixtures";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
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

const REFUSED = { status: 500 };

let issue: IssueDetails = ISSUE;
let blocks: readonly ArtifactBlock[] = [];
let readBlocks: () => Promise<Response>;
let names: (refs: readonly string[]) => Promise<Response | undefined>;
let tree: () => Promise<readonly ConversationNode[] | Response>;
let treeReads = 0;
let spies: Mock<(...args: never[]) => unknown>[] = [];
let runs: Mock<typeof api.listSteps>;

beforeEach(() => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  issue = ISSUE;
  blocks = [];
  readBlocks = async () => Response.json({ blocks });
  names = async () => undefined;
  tree = async () => viewNodes();
  treeReads = 0;
  answerIssuePageReads((id) => ISSUE.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(
    http.get("/api/v2/artifacts/:id", ({ params }) =>
      params.id === PLAN.id ? readBlocks() : Response.json({ blocks: [] })
    ),
    http.get("/api/v1/reference-targets", async ({ request }) => {
      const refs = new URL(request.url).searchParams.getAll("ref");
      const refused = await names(refs);
      if (refused !== undefined) return refused;
      return Response.json({
        targets: refs.map((ref) => {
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
      });
    }),
    http.get("/api/v2/issues/:key/tree", async () => {
      treeReads += 1;
      const answer = await tree();
      return answer instanceof Response ? answer : Response.json(conversationPage(answer));
    })
  );
  runs = spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] });
  spies = [
    runs,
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

function openPlan(path = `/issues/${KEY}/plan`) {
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

function onScreen(): string[] {
  const parts = { plan: screen.queryByTestId("plan-tab"), requirements: part() };
  return Object.entries(parts).flatMap(([name, drawn]) =>
    drawn !== null && drawn.closest("[hidden]") === null ? [name] : []
  );
}

function watchTheScreen(): { seen: string[]; stop: () => void } {
  const seen = [onScreen().join(" and ")];
  const watcher = new MutationObserver(() => {
    const now = onScreen().join(" and ");
    if (now !== seen.at(-1)) seen.push(now);
  });
  watcher.observe(document.body, { attributes: true, childList: true, subtree: true });
  return { seen, stop: () => watcher.disconnect() };
}

const WRITTEN_SPEC: IssueDetails = {
  ...ISSUE,
  artifacts: [
    {
      ...documentOf("spec"),
      versions: [
        {
          authors: [],
          created_at: "2026-12-20T00:00:00Z",
          named: false,
          number: 1,
          size: 40,
          summary: null,
        },
      ],
    },
    PLAN,
  ],
};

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
    http.get("/api/v2/artifacts/:id", ({ params }) => {
      if (params.id === PLAN.id) planReads += 1;
      return Response.json({ blocks: params.id === PLAN.id ? blocks : [] });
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

test("the steps and the task cards keep their words when a task joins the plan and the read of the longer list of names gets no answer, and the new step stands under its id", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const page = openPlan();
  const written = await planWords(page);
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]));
  const words = STEP_WORDS.t1 as string;
  const drawn = part();
  const named = () => [part(), written].map((place) => place?.textContent?.includes(words));
  expect(named()).toEqual([true, true]);

  let asked = 0;
  names = async () => {
    asked += 1;
    return Response.json({ error: "Dispatch is starting" }, { status: 503 });
  };
  blocks = [...blocks, planStep("t2", [requirement(VIEW_IDS.r1)])];
  await act(async () => {
    await page.client.invalidateQueries({ queryKey: artifactBlocksQuery(PLAN.id).queryKey });
  });
  await waitFor(() => expect(asked).toBe(1));
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1", "t2"]));
  expect(page.client.isFetching()).toBe(0);
  expect(part(), "the part was drawn anew").toBe(drawn);
  expect(named()).toEqual([true, true]);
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

test("the written plan loads at once but is not on the screen until the tree and the steps' names are read, and then comes together with the requirements above it", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  for (const late of ["the tree", "the steps' names"]) {
    const answer = Promise.withResolvers<void>();
    tree = async () => {
      if (late === "the tree") await answer.promise;
      return viewNodes();
    };
    names = async () => {
      if (late === "the steps' names") await answer.promise;
      return undefined;
    };
    treeReads = 0;
    const page = openPlan();
    await planWords(page);
    await waitFor(() => expect(treeReads, late).toBe(1));
    await afterFrameAndTasks();
    const { seen, stop } = watchTheScreen();
    expect(onScreen(), late).toEqual([]);
    answer.resolve();
    await waitFor(() => expect(onScreen(), late).toContain("requirements"));
    await afterFrameAndTasks();
    stop();
    expect(seen, late).toEqual(["", "plan and requirements"]);
    expect(part()?.textContent, late).toContain(STEP_WORDS.t1);
    close();
  }
});

test("where the plan's blocks, the steps' names or the tree cannot be read, the written plan stands alone", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const refused = async () => new Response(null, REFUSED);
  const cases: readonly [string, () => void][] = [
    ["the blocks", () => (readBlocks = refused)],
    ["the names", () => (names = refused)],
    ["the tree", () => (tree = refused)],
  ];
  for (const [name, refuse] of cases) {
    readBlocks = async () => Response.json({ blocks });
    names = async () => undefined;
    tree = async () => viewNodes();
    refuse();
    const page = openPlan();
    const written = await planWords(page);
    await waitFor(() => expect(onScreen(), name).toEqual(["plan"]));
    await afterFrameAndTasks();
    expect([...panel().children], name).toEqual([written]);
    expect(onScreen(), name).toEqual(["plan"]);
    close();
  }
});

test("a later read of the plan's blocks that is refused takes the steps away with the plan's task list, and the next read that answers brings the new steps once", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const page = openPlan();
  const written = await planWords(page);
  await waitFor(() => expect(part()?.textContent).toContain(STEP_WORDS.t1));
  const readAgain = () =>
    act(() => page.client.invalidateQueries({ queryKey: artifactBlocksQuery(PLAN.id).queryKey }));
  const { seen, stop } = watchTheScreen();

  readBlocks = async () => new Response(null, { status: 403 });
  await readAgain();
  await waitFor(() => expect(within(written).queryByTestId("plan-error")).not.toBeNull());
  await afterFrameAndTasks();
  expect(onScreen(), "the steps of the read before stayed").toEqual(["plan"]);
  expect(written.textContent).toContain(PLAN_WORDS);
  expect(within(written).queryAllByTestId("plan-task").length).toBe(0);

  blocks = [planStep("t2", [requirement(VIEW_IDS.r3)])];
  readBlocks = async () => Response.json({ blocks });
  await readAgain();
  await waitFor(() => expect(part()?.textContent).toContain(STEP_WORDS.t2));
  await afterFrameAndTasks();
  stop();
  expect(seen).toEqual(["plan and requirements", "plan", "plan and requirements"]);
  expect(stepsUnder(VIEW_ROWS.r1)).toEqual([]);
  expect(stepsUnder(VIEW_ROWS.r3)).toEqual(["t2"]);
  expect(part()?.textContent).not.toContain(STEP_WORDS.t1);
  expect(within(written).queryByTestId("plan-error")).toBeNull();
  expect(
    within(written)
      .getAllByTestId("plan-task")
      .map((task) => task.dataset.planTask)
  ).toEqual(["t2"]);
});

const MAY_BE_OLD = "Could not refresh this issue. Showing what was last loaded.";

for (const { name, queryKey, fail, answer } of [
  {
    name: "the plan's blocks",
    queryKey: artifactBlocksQuery(PLAN.id).queryKey,
    fail: () => {
      readBlocks = async () => new Response(null, REFUSED);
    },
    answer: () => {
      readBlocks = async () => Response.json({ blocks });
    },
  },
  {
    name: "the tree that holds the requirements",
    queryKey: conversationTreeKey(KEY),
    fail: () => {
      tree = async () => new Response(null, REFUSED);
    },
    answer: () => {
      tree = async () => viewNodes();
    },
  },
]) {
  test(`a later read of ${name} that gets no answer leaves the requirements, their steps and the plan's task list, and the page's line says that they may be old, with a Retry that takes it away`, async () => {
    blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
    const page = openPlan();
    const written = await planWords(page);
    await waitFor(() => expect(part()?.textContent).toContain(STEP_WORDS.t1));
    expect(screen.queryByText(MAY_BE_OLD)).toBeNull();

    fail();
    await act(() => page.client.invalidateQueries({ queryKey }));
    const line = (await screen.findByText(MAY_BE_OLD)).closest<HTMLElement>('[role="alert"]');
    if (line === null) throw new Error("the line is no alert");
    await afterFrameAndTasks();
    expect(onScreen()).toEqual(["plan", "requirements"]);
    expect(part()?.textContent).toContain(STEP_WORDS.t1);
    expect(within(written).queryAllByTestId("plan-task").length).toBe(1);
    expect(within(written).queryByTestId("plan-error")).toBeNull();

    answer();
    await userEvent.click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText(MAY_BE_OLD)).toBeNull());
    expect(part()?.textContent).toContain(STEP_WORDS.t1);
  });
}

test("a tree that Plan does not draw, since no step serves a requirement, gives the page no line when its later read gets no answer", async () => {
  blocks = [planStep("t1", [SPEC_BLOCK])];
  const page = openPlan();
  await planWords(page);
  const queryKey = conversationTreeKey(KEY);
  const read = () =>
    act(async () => {
      await page.client
        .fetchQuery({ ...conversationTreeQuery(KEY), staleTime: 0 })
        .catch(() => undefined);
    });
  await read();
  expect(page.client.getQueryState(queryKey)?.status).toBe("success");
  tree = async () => new Response(null, REFUSED);
  await read();
  expect(page.client.getQueryState(queryKey)?.status).toBe("error");
  await afterFrameAndTasks();
  expect(screen.queryByText(MAY_BE_OLD)).toBeNull();
});

test("a page that goes offline before the tree is read shows the written plan alone", async () => {
  readBlocks = async () => {
    onlineManager.setOnline(false);
    return Response.json({ blocks: [planStep("t1", [requirement(VIEW_IDS.r1)])] });
  };
  try {
    const written = await planWords(openPlan());
    await waitFor(() => expect(onScreen()).toEqual(["plan"]));
    expect(treeReads).toBe(0);
    expect([...panel().children]).toEqual([written]);
  } finally {
    close();
    close = () => {};
    onlineManager.setOnline(true);
  }
});

test("beside a written spec, a plan of which no step names a requirement does not wait for the tree, and one of which a step does waits", async () => {
  issue = WRITTEN_SPEC;
  const cases: readonly [string, string, readonly string[], readonly string[]][] = [
    ["a step for the spec", SPEC_BLOCK, ["plan"], ["plan"]],
    ["a step for a requirement", requirement(VIEW_IDS.r1), [], ["plan", "requirements"]],
  ];
  for (const [name, serves, before, after] of cases) {
    blocks = [planStep("t1", [serves])];
    const answer = Promise.withResolvers<readonly ConversationNode[]>();
    tree = () => answer.promise;
    treeReads = 0;
    await planWords(openPlan());
    await waitFor(() => expect(treeReads, name).toBe(1));
    await afterFrameAndTasks();
    expect(onScreen(), name).toEqual([...before]);
    answer.resolve(viewNodes());
    await waitFor(() => expect(onScreen(), name).toEqual([...after]));
    close();
  }
});

test("where the issue draws no tree, the written plan does not wait for its blocks", async () => {
  readBlocks = () => new Promise(() => {});
  openPlan(`/issues/${KEY}/plan?conversation=today`);
  await waitFor(() => expect(onScreen()).toEqual(["plan"]));
  expect(screen.getByText("Loading tasks…")).not.toBeNull();
});

test("a plan on the screen stays there while its first step comes to name a requirement, which comes above it with the step's words", async () => {
  const nodes = Promise.withResolvers<readonly ConversationNode[]>();
  tree = () => nodes.promise;
  const page = openPlan();
  await planWords(page);
  await waitFor(() => expect(onScreen()).toEqual(["plan"]));
  const words = Promise.withResolvers<undefined>();
  names = () => words.promise;
  const { seen, stop } = watchTheScreen();
  await act(async () => {
    blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
    await page.client.invalidateQueries({ queryKey: artifactBlocksQuery(PLAN.id).queryKey });
  });
  await waitFor(() => expect(treeReads).toBe(1));
  await afterFrameAndTasks();
  nodes.resolve(viewNodes());
  await waitFor(() =>
    expect(page.client.getQueryData(conversationTreeKey(KEY))).not.toBeUndefined()
  );
  await afterFrameAndTasks();
  expect(onScreen(), "the requirements came without the step's words").toEqual(["plan"]);
  words.resolve(undefined);
  await waitFor(() => expect(onScreen()).toContain("requirements"));
  stop();
  expect(seen).toEqual(["plan", "plan and requirements"]);
  expect(part()?.textContent).toContain(STEP_WORDS.t1);
});

test("an address that names a step scrolls to its runs once the written plan is on the screen", async () => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const answer = Promise.withResolvers<readonly ConversationNode[]>();
  tree = () => answer.promise;
  const landed: boolean[] = [];
  const into = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element
  ) {
    if (this.querySelector(":scope > div > button[aria-expanded]") !== null) {
      landed.push(this.closest("[hidden]") === null);
    }
  });
  try {
    await planWords(openPlan(`/issues/${KEY}/plan?task=t1`));
    await waitFor(() => expect(runs).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(landed).not.toContain(true);
    answer.resolve(viewNodes());
    await waitFor(() => expect(landed.at(-1)).toBe(true));
  } finally {
    into.mockRestore();
  }
});

const SHORT = `:::plan_task{#t1 serves="${requirement(VIEW_IDS.r1)}"}\n${STEP_WORDS.t1}`;

test.each([
  [
    "cut inside a long opener",
    `:::plan_task{#t1 serves="${`${SPEC_BLOCK} `.repeat(20)}`,
    false,
    "t1",
  ],
  ["a short opener before its words", SHORT, false, STEP_WORDS.t1],
  ["a short opener before its words, with its body's tree", SHORT, true, STEP_WORDS.t1],
] as const)("a step named %s reads as its words or its id", async (_, name, tree, words) => {
  blocks = [planStep("t1", [requirement(VIEW_IDS.r1)])];
  const text_tree = tree ? displayTree(STEP_WORDS.t1) : undefined;
  names = async (refs) =>
    Response.json({
      targets: refs.map((ref) => ({ gone: false, kind: "block", name, ref, text_tree })),
    });
  await planWords(openPlan());
  await waitFor(() => expect(stepsUnder(VIEW_ROWS.r1)).toEqual(["t1"]));
  const step = part()?.querySelector('[data-view-step="t1"]');
  await waitFor(() => expect(step?.textContent).toBe(words));
  expect(step?.innerHTML).not.toContain(":::");
});
