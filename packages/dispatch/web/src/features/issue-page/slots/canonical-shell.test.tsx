import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type IssueRoute, parseIssuePath } from "../../refs/page-routes";
import { BodyFrame } from "../body-frame/BodyFrame";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { GraphViewBody } from "../graph-view/GraphViewBody";
import { defaultLensApi, type LensRead } from "../lenses-view/lens-api";
import type { NodeEditorTransport } from "../node-editor/node-editor-state";
import { CanonicalOutlineProvider } from "../outline/CanonicalOutlineProvider";
import { canonicalOutlineKey } from "../outline/outline-client";
import {
  type CanonicalTreeRead,
  type OutlineNode,
  type OutlineView,
  projectOutline,
} from "../outline/outline-source";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders } from "./stage-fixtures";

const issue = issueDetails();
const STATEMENT = `${issue.key}/spec#r1`;
const POST = "canonical-comment";
const clients: QueryClient[] = [];
const stubs: { mockRestore(): void }[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});
afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
  for (const stub of stubs.splice(0)) stub.mockRestore();
  document.getSelection()?.removeAllRanges();
});

/** Controlled domain nodes exercise shell binding, not endpoint implementation or geometry. */
function answer(view: OutlineView): CanonicalTreeRead {
  const base: OutlineNode = {
    attributes: {},
    author: [{ id: "alice", kind: "person" }],
    id: STATEMENT,
    kind: "block",
    made_at: null,
    parent: { id: issue.key, kind: "issue" },
    rank: 0,
    role: "query",
    state: "live",
    supertag: "requirement",
    text: "The canonical statement stays read-only in the issue body.",
    visibility: "project",
    block_id: "r1",
    document: { slug: "spec" },
  };
  return {
    comments_before: null,
    converted: false,
    counts: { decisions: 0, plan: 0, spec: 1, verification: 0 },
    cursor: null,
    document_nodes: [],
    documents: {},
    issue: issue.key,
    nodes: [base, { ...base, id: POST, kind: "comment", supertag: "", text: "Canonical post." }],
    remaining: 0,
    tuples: [],
    view,
  };
}

function draw(route: IssueRoute, search = "") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  stubs.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" })
  );
  const suffix = route.kind === "issue" ? "" : `/${route.kind}`;
  const path = `/issues/${issue.key}${suffix}${search}`;
  return {
    client,
    ...render(
      <MemoryRouter initialEntries={[path]}>
        <AppProviders client={client}>
          <ProvidersSlot issue={issue} route={route}>
            <CanonicalOutlineProvider issue={issue} route={route}>
              <BodyFrame>
                <StageSlot issue={issue} route={route} />
              </BodyFrame>
            </CanonicalOutlineProvider>
          </ProvidersSlot>
        </AppProviders>
      </MemoryRouter>
    ),
  };
}

test("the live Spec slot draws canonical rows and Enter/double-click mount no document editor", async () => {
  const fetch = spyOn(api, "fetch").mockResolvedValue(answer("spec"));
  const blocks = spyOn(api, "getArtifactBlocks");
  const coverage = spyOn(api, "getIssueCoverage");
  stubs.push(fetch, blocks, coverage);
  const view = draw({ key: issue.key, kind: "spec" });
  const row = await waitFor(() => {
    const found = view.container.querySelector<HTMLElement>(`[data-node-id="${STATEMENT}"]`);
    if (found === null) throw new Error("The live Spec slot drew no canonical statement.");
    return found;
  });
  act(() => row.focus());
  const user = userEvent.setup();
  await user.keyboard("{Enter}");
  await user.dblClick(row.querySelector("[data-node-words]") ?? row);
  expect(
    view.container.querySelector('[contenteditable="true"], [data-staged-document]')
  ).toBeNull();
  expect(view.container.querySelector("[data-body-frame]")).not.toBeNull();
  expect(blocks).not.toHaveBeenCalled();
  expect(coverage).not.toHaveBeenCalled();
  expect(fetch.mock.calls[0]?.[0]).toContain("view=spec&frame=1");
});

test("a live scope failure stays on Retry, never on a standalone legacy renderer", async () => {
  const fetch = spyOn(api, "fetch").mockResolvedValueOnce(answer("graph"));
  const legacy = spyOn(api, "getIssueCoverage");
  stubs.push(fetch, legacy);
  const view = draw({ key: issue.key, kind: "spec" });
  const retry = await view.findByRole("button", { name: "Retry" });
  expect(view.container.querySelector("[data-node-row]")).toBeNull();
  expect(legacy).not.toHaveBeenCalled();
  fetch.mockResolvedValue(answer("spec"));
  await userEvent.setup().click(retry);
  await waitFor(() =>
    expect(view.container.querySelector(`[data-node-id="${STATEMENT}"]`)).not.toBeNull()
  );
  const held = view.container.querySelector(`[data-node-id="${STATEMENT}"]`);
  fetch.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "Unavailable." }));
  await act(async () =>
    view.client.invalidateQueries({ queryKey: canonicalOutlineKey(issue.key) })
  );
  await view.findByRole("button", { name: "Retry" });
  expect(view.container.querySelector(`[data-node-id="${STATEMENT}"]`)).toBe(held);
  expect(legacy).not.toHaveBeenCalled();
});

test("the live Graph slot uses the stored ?node id and its own canonical scope", async () => {
  const fetch = spyOn(api, "fetch").mockResolvedValue(answer("graph"));
  stubs.push(fetch);
  const search = `?node=${encodeURIComponent(STATEMENT)}`;
  const route = parseIssuePath(`/issues/${issue.key}/graph`, search);
  if (route === undefined) throw new Error("Graph's stored-node address did not parse.");
  const view = draw(route, search);
  await waitFor(() => expect(view.container.querySelector('[data-view="graph"]')).not.toBeNull());
  await waitFor(() =>
    expect(view.container.querySelector(`[data-node-id="${STATEMENT}"]`)).not.toBeNull()
  );
  const url = new URL(fetch.mock.calls[0]?.[0] ?? "", "https://dispatch.test");
  expect(url.searchParams.get("view")).toBe("graph");
  expect(url.searchParams.get("node")).toBe(STATEMENT);
  expect(view.container.querySelector("[data-issue-body]")).toBeNull();
});

const TIME = "2026-12-10T12:00:00Z";
const CRITERION = "canonical-criterion";
const DECISION = `${issue.key}/spec#decision`;
const TASK = `${issue.key}/plan-md#task`;
const CHILD_TASK = "CHILD-2/plan-md#task";

/** Served domain objects, not a new endpoint fixture or a second tree reader. */
function featureAnswer(view: OutlineView): CanonicalTreeRead {
  const base = answer(view);
  const statement = base.nodes[0];
  if (statement === undefined) throw new Error("The canonical fixture has no statement.");
  const node = (id: string, kind: string, parentId: string, text: string): OutlineNode => ({
    ...statement,
    block_id: undefined,
    document: undefined,
    id,
    kind,
    made_at: TIME,
    parent: { id: parentId, kind: parentId === issue.key ? "issue" : "block" },
    supertag: kind,
    text,
  });
  const target = view === "plan" ? TASK : view === "decisions" ? DECISION : STATEMENT;
  return {
    ...base,
    nodes: [
      {
        ...statement,
        document: { artifact_id: "spec-id", slug: "spec" },
        made_at: TIME,
        parent: { id: CRITERION, kind: "criterion" },
      },
      node(POST, "comment", issue.key, "Canonical post."),
      node(CRITERION, "criterion", POST, "A canonical criterion."),
      {
        ...node(DECISION, "block", issue.key, "A canonical decision."),
        author: [{ id: "planner", kind: "session" }],
        block_id: "decision",
        decision: {
          block_id: "decision",
          decided_by: { id: "planner", kind: "session" },
          heading: "A canonical decision.",
          ref: `dispatch://${issue.key}/spec#b-decision`,
        },
        document: { artifact_id: "spec-id", slug: "spec" },
        supertag: "decision",
      },
      {
        ...node("canonical-reading", "reading", DECISION, "The agent's recorded reading."),
        author: [
          { id: "alice", kind: "person" },
          { id: "reader-agent", kind: "session", origin: { session_title: "Reading agent" } },
        ],
      },
      {
        ...node(TASK, "block", issue.key, "The canonical plan task."),
        block_id: "task",
        document: { artifact_id: "plan-id", slug: "plan-md" },
        supertag: "plan_task",
      },
      {
        ...node(CHILD_TASK, "block", "CHILD-2", "A descendant child plan task."),
        issue: "CHILD-2",
        supertag: "plan_task",
      },
      {
        ...node("canonical-lens", "lens", STATEMENT, "The stored lens verdict."),
        attributes: { verdict: "The stored lens verdict." },
      },
      {
        ...node("test-lens-kind", "lens_kind", issue.key, "Inspect the canonical node."),
        attributes: { words: "Inspect the canonical node." },
        role: "context",
      },
      {
        ...node("canonical-constraint", "constraint", issue.key, "RFC 9110"),
        attributes: { standard: "RFC 9110", reference: "Section 9.2.2" },
      },
      {
        ...node("canonical-thread", "comment", target, "A canonical text thread."),
        anchor: {
          artifact_id: "spec-id",
          block_id: "r1",
          container_node_id: target,
          mark_id: "canonical-mark",
          orphaned: false,
          quote: "canonical",
          version: 1,
        },
      },
      node("canonical-thread-reply", "comment", "canonical-thread", "The held thread reply."),
      {
        ...node("author-only", "block", issue.key, "Private canonical words."),
        block_id: "private",
        document: { artifact_id: "spec-id", slug: "spec" },
        supertag: "requirement",
        visibility: "author",
      },
      node("CHILD-2", "issue", issue.key, "Child issue words."),
    ],
    tuples: [
      {
        from: { id: "canonical-lens", kind: "lens" },
        kind: "has_kind",
        to: { id: "test-lens-kind", kind: "lens_kind" },
      },
      {
        from: { id: STATEMENT, kind: "block" },
        kind: "constrained_by",
        to: { id: "canonical-constraint", kind: "constraint" },
      },
      {
        from: { id: CHILD_TASK, kind: "block" },
        kind: "serves",
        to: { id: STATEMENT, kind: "block" },
      },
      {
        from: { id: DECISION, kind: "block" },
        kind: "shaped",
        to: { id: CRITERION, kind: "criterion" },
      },
      {
        from: { id: "canonical-thread", kind: "comment" },
        kind: "anchored_to",
        to: { id: target, kind: "block" },
      },
      {
        from: { id: "canonical-thread-reply", kind: "comment" },
        kind: "replies_to",
        to: { id: "canonical-thread", kind: "comment" },
      },
    ],
  };
}

for (const view of [
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "graph",
] as const) {
  test(`the live ${view} surface draws canonical text threads exactly once`, async () => {
    const fetch = spyOn(api, "fetch").mockResolvedValue(featureAnswer(view));
    stubs.push(fetch);
    const route: IssueRoute = { key: issue.key, kind: view };
    const drawn = draw(route);
    await waitFor(() =>
      expect(drawn.container.querySelector('[data-margin-item="canonical-thread"]')).not.toBeNull()
    );
    const request = new URL(fetch.mock.calls[0]?.[0] ?? "", "https://dispatch.test");
    expect(request.searchParams.get("view")).toBe(view);
    expect(drawn.container.querySelectorAll('[data-margin-item="canonical-thread"]')).toHaveLength(
      1
    );
    expect(drawn.container.querySelector("[data-inline-threads]")).not.toBeNull();
    expect(drawn.container.querySelector("[data-margin-column]")).toBeNull();
    expect(
      drawn.container.querySelector('[data-node-row][data-node-id="canonical-thread"]')
    ).toBeNull();
    expect(
      drawn.container.querySelector('[data-margin-item="canonical-thread"]')
    ).toHaveTextContent("The held thread reply.");
    expect(drawn.container.querySelector("[data-node-editor], [data-staged-document]")).toBeNull();
  });
}

test("live Spec draws criteria, readings, child tasks and lenses", async () => {
  stubs.push(spyOn(api, "fetch").mockResolvedValue(featureAnswer("spec")));
  const view = draw({ key: issue.key, kind: "spec" });
  await waitFor(() => expect(view.container.querySelector("[data-criterion-item]")).not.toBeNull());
  const criterion = view.container.querySelector("[data-criterion-item]");
  expect(criterion).toHaveTextContent("A canonical criterion.");
  expect(criterion?.querySelector(`[data-node-id="${STATEMENT}"]`)).not.toBeNull();
  expect(view.container.querySelector("[data-reading-item]")).toHaveTextContent("Reading agent");
  expect(view.container.querySelector("[data-child-plan-task]")).toHaveTextContent(
    "A descendant child plan task."
  );
  expect(
    view.container.querySelector('[data-lens-list] [data-node-id="canonical-lens"]')
  ).toHaveTextContent("The stored lens verdict.");
  expect(view.container.querySelector("[data-constrained-by]")).toHaveTextContent("RFC 9110");
  expect(view.queryByRole("button", { name: /^Write a criterion$/ })).toBeNull();
});

test("live Graph offers Lens alone and focuses its refreshed result", async () => {
  const catalogue = {
    id: "test-lens-kind",
    ref: "dispatch://lens_kind/test-lens-kind",
    sources: [],
    words: "Inspect the canonical node.",
  };
  const lens: LensRead = {
    address: "dispatch://lens/new-canonical-lens",
    author: null,
    created_at: TIME,
    findings: [],
    kind: catalogue,
    on: `dispatch://${STATEMENT}`,
    risks: [],
    state: "live",
    triggered: [],
    triggered_by: [],
    verdict: "The new lens verdict.",
    visibility: "project",
  };
  const fetch = spyOn(api, "fetch").mockResolvedValue(featureAnswer("graph"));
  const kinds = spyOn(defaultLensApi, "listLensKinds").mockResolvedValue({
    items: [catalogue],
    limit: 1,
    offset: 0,
    total: 1,
  });
  const read = spyOn(defaultLensApi, "getNodeLenses").mockResolvedValue({
    chains: [],
    lens: null,
    lenses: [lens],
    on: {
      address: `dispatch://${STATEMENT}`,
      kind: "block",
      state: "live",
      visibility: "project",
    },
  });
  const invoke = spyOn(defaultLensApi, "invokeLens").mockResolvedValue({
    address: lens.address,
    author: null,
    created_at: TIME,
    findings: [],
    id: "new-canonical-lens",
    kind: catalogue.id,
    on: `dispatch://${STATEMENT}`,
    state: "live",
    triggered_by: null,
    verdict: lens.verdict,
    visibility: "project",
  });
  stubs.push(fetch, kinds, read, invoke);
  const view = draw({ key: issue.key, kind: "graph" });
  const row = await waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${STATEMENT}"]`
    );
    if (row === null) throw new Error("Graph has no statement row.");
    return row;
  });
  const user = userEvent.setup();
  expect(kinds).not.toHaveBeenCalled();
  await user.click(within(row).getByRole("button", { name: "Node menu" }));
  expect(kinds).not.toHaveBeenCalled();
  expect(view.getAllByRole("menuitem").map((item) => item.textContent)).toEqual(["Lens"]);
  await user.click(view.getByRole("menuitem", { name: /^Lens$/ }));
  await user.click(await view.findByRole("menuitem", { name: catalogue.words }));
  await waitFor(() =>
    expect(view.container.querySelector('[data-node-id="new-canonical-lens"]')).toHaveFocus()
  );
  expect(read).toHaveBeenCalledTimes(1);
  expect(invoke).toHaveBeenCalledTimes(1);
  expect(fetch.mock.calls.length).toBeGreaterThan(1);
  expect(within(row).getByRole("link", { name: "Open in Graph" })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/graph?node=${encodeURIComponent(STATEMENT)}`
  );
  expect(view.container.querySelector('[contenteditable="true"], [data-node-editor]')).toBeNull();
});

test("the live margin uses the allocated BodyFrame rather than the browser width", async () => {
  const rectangle = HTMLElement.prototype.getBoundingClientRect;
  stubs.push(
    spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement
    ) {
      return this.hasAttribute("data-body-frame")
        ? new DOMRect(0, 0, 900, 900)
        : rectangle.call(this);
    })
  );
  stubs.push(spyOn(api, "fetch").mockResolvedValue(featureAnswer("graph")));
  const view = draw({ key: issue.key, kind: "graph" });
  await waitFor(() => expect(view.container.querySelector("[data-margin-column]")).not.toBeNull());
  expect(view.container.querySelector("[data-body-frame]")).toHaveAttribute(
    "data-margin-placement",
    "side"
  );
  expect(view.container.querySelector("[data-inline-threads]")).toBeNull();
});

function selectSurface(words: HTMLElement): void {
  const text = document.createTreeWalker(words, NodeFilter.SHOW_TEXT).nextNode();
  if (text === null) throw new Error("The canonical text surface has no text.");
  const range = document.createRange();
  range.setStart(text, 0);
  range.setEnd(text, Math.min(5, text.textContent?.length ?? 0));
  Object.defineProperty(range, "getClientRects", {
    value: () => ({ item: () => new DOMRect(10, 20, 100, 20), length: 1 }),
  });
  act(() => {
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  });
}

test("live selected-text Comment excludes author-only nodes and child issues", async () => {
  stubs.push(spyOn(api, "fetch").mockResolvedValue(featureAnswer("graph")));
  const view = draw({ key: issue.key, kind: "graph" });
  await waitFor(() =>
    expect(view.container.querySelector("[data-canonical-node-threads]")).not.toBeNull()
  );
  for (const id of ["author-only", "CHILD-2"]) {
    const words = view.container.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${id}"] [data-node-words]`
    );
    if (words === null) throw new Error(`No words for excluded canonical node ${id}.`);
    selectSurface(words);
    expect(view.queryByRole("button", { name: /^Comment$/ })).toBeNull();
  }
  const words = view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${STATEMENT}"] [data-node-words]`
  );
  if (words === null) throw new Error("The canonical statement's words are absent.");
  selectSurface(words);
  const user = userEvent.setup();
  await user.click(await view.findByRole("button", { name: /^Comment$/ }));
  expect(view.getAllByRole("form", { name: "Comment composer" })).toHaveLength(1);
  await user.click(view.getByRole("button", { name: /^Cancel$/ }));
  expect(view.container.querySelector('[contenteditable="true"], [data-node-editor]')).toBeNull();
});

test("live selected-text sends use the supported keyed comment writer", async () => {
  const create = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "The canonical comment was refused." })
  );
  stubs.push(create, spyOn(api, "fetch").mockResolvedValue(featureAnswer("graph")));
  const view = draw({ key: issue.key, kind: "graph" });
  await waitFor(() =>
    expect(view.container.querySelector("[data-canonical-node-threads]")).not.toBeNull()
  );
  const words = view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${STATEMENT}"] [data-node-words]`
  );
  if (words === null) throw new Error("The canonical statement's words are absent.");
  selectSurface(words);
  const user = userEvent.setup();
  await user.click(await view.findByRole("button", { name: /^Comment$/ }));
  const form = view.getByRole("form", { name: "Comment composer" });
  const field = within(form).getByRole("textbox");
  await user.type(field, "Please clarify these words.");
  await user.click(within(form).getByRole("button", { name: /^Send$/ }));
  await view.findByText("The canonical comment was refused.");
  expect(create).toHaveBeenCalledTimes(1);
  expect(create.mock.calls[0]).toEqual([
    issue.key,
    {
      anchor: { artifact: "spec-id", quote: "The c" },
      body: "Please clarify these words.",
    },
    expect.objectContaining({ key: expect.any(String) }),
  ]);
  expect(field).toHaveValue("Please clarify these words.");
});

test("Graph mounts NodeEditor only for an explicitly bound native owner", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  stubs.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" })
  );
  const reads: string[] = [];
  const settled: string[] = [];
  const transport: NodeEditorTransport = {
    readNode: async (id) => {
      reads.push(id);
      return { content: "Native node words.", kind: "read", revision: "native-1" };
    },
    saveNode: async () => ({ kind: "saved", revision: "native-2" }),
  };
  const source = projectOutline([answer("graph")], "graph");
  const body = (ownerMode: "document" | "node", bound: NodeEditorTransport | undefined) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <BodyFrame>
          <GraphViewBody
            allocatedFrameWidthPx={900}
            issueKey={issue.key}
            nodeEditorTransport={bound}
            onSettled={(id) => settled.push(id)}
            ownerMode={ownerMode}
            source={source}
          />
        </BodyFrame>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(body("document", transport));
  expect(view.container.querySelector("[data-node-editor]")).toBeNull();
  view.rerender(body("node", undefined));
  expect(view.container.querySelector("[data-node-editor]")).toBeNull();
  view.rerender(body("node", transport));
  expect(view.container.querySelector("[data-node-editor]")).not.toBeNull();
  expect(reads).toEqual([]);
  expect(settled).toEqual([]);
});
