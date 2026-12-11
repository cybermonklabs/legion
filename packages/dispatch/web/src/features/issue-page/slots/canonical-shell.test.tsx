import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type IssueRoute, parseIssuePath } from "../../refs/page-routes";
import { BodyFrame } from "../body-frame/BodyFrame";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { CanonicalOutlineProvider } from "../outline/CanonicalOutlineProvider";
import { canonicalOutlineKey } from "../outline/outline-client";
import type { CanonicalTreeRead, OutlineNode, OutlineView } from "../outline/outline-source";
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
  const path = `/issues/${issue.key}/${route.kind}${search}`;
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
