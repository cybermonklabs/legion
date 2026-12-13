import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { ApiError, api } from "../../../api/client";
import { issueQuery, referenceTargetsQuery } from "../../../api/queries";
import type { AuthenticatedUser, MyRepliesResponse, MyReplyRow } from "../../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { parseIssuePath } from "../../refs/page-routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { replyRow } from "../../threads/replies-fixture";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { CanonicalOutlineProvider } from "../outline/CanonicalOutlineProvider";
import { canonicalOutlineKey } from "../outline/outline-client";
import type { CanonicalTreeRead, OutlineReadState } from "../outline/outline-source";
import { FILTER_SIGNAL_WORDS, PRESET_NAMES, PRESET_ORDER } from "../page-words";
import type { Filter } from "../presets";
import { ProvidersSlot } from "./providers";
import { ViewRowSlot } from "./view-row";

const issue = issueDetails();
const KEY = issue.key;
const TREE_KEY = canonicalOutlineKey(KEY, "conversation");
const clients: QueryClient[] = [];
const stubs: { mockRestore(): void }[] = [];
const viewports: (() => void)[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
  for (const stub of stubs.splice(0)) stub.mockRestore();
  for (const restore of viewports.splice(0).reverse()) restore();
});

/** Counts belong to the server's whole filtered views, not to Conversation's loaded rows. */
function canonicalAnswer(fields: Partial<CanonicalTreeRead> = {}): CanonicalTreeRead {
  return {
    comments_before: null,
    converted: false,
    counts: { decisions: 0, plan: 0, spec: 2, verification: 0 },
    cursor: null,
    document_nodes: [],
    documents: {},
    issue: KEY,
    nodes: [],
    remaining: 0,
    tuples: [],
    view: "conversation",
    ...fields,
  };
}

const ANSWERED_COUNTS: Readonly<Record<Filter, string>> = {
  decisions: "0",
  plan: "0",
  spec: "2",
  verification: "0",
};

// Plan is unavailable until its authoritative total is known; zero is an available total.
const NAMES_ALONE = PRESET_ORDER.filter((preset) => preset !== "plan")
  .map((preset) => PRESET_NAMES[preset])
  .join("");

function unreadReplies(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-12-10T12:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

function personThread(id: string): MyReplyRow {
  return replyRow(id, { root_author: { id: "bob", kind: "user" } });
}

const DAEMON_THREAD = replyRow("daemon-thread", {
  root_author: { id: `legion-daemon:${issue.project}`, kind: "session" },
});

function answerReads() {
  const tree = spyOn(api, "fetch").mockResolvedValue(canonicalAnswer());
  const replies = spyOn(api, "listMyReplies").mockResolvedValue(unreadReplies([]));
  const who = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const names = spyOn(api, "getReferenceTargets").mockRejectedValue(
    new Error("The count row must not request legacy names.")
  );
  const legacy = (
    [
      "getArtifactBlocks",
      "getIssueCoverage",
      "getIssueDecisions",
      "getIssueResults",
      "listComments",
      "listIssueAsks",
      "listIssueMessages",
    ] as const
  ).map((method) =>
    spyOn(api, method).mockRejectedValue(new Error("The count row must not request a legacy tree."))
  );
  stubs.push(tree, replies, who, names, ...legacy);
  return { legacy, names, replies, tree, who };
}

function newClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  clients.push(client);
  return client;
}

function renderViewRow(client: QueryClient, path = presetPath(KEY, "conversation")) {
  viewports.push(stubViewport(DESKTOP_WIDTH));
  const route = { key: KEY, kind: "conversation" } as const;
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProvidersSlot issue={issue} route={route}>
            <CanonicalOutlineProvider issue={issue} route={route}>
              <ViewRowSlot issue={issue} route={route} />
            </CanonicalOutlineProvider>
          </ProvidersSlot>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function drawnCounts(container: HTMLElement): Record<string, string> {
  return Object.fromEntries(
    [...container.querySelectorAll<HTMLElement>("[data-preset-count]")].map((count) => [
      count.dataset.presetCount ?? "",
      count.textContent ?? "",
    ])
  );
}

function AddressedViewRow(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const issue = useQuery(issueQuery(KEY)).data;
  if (route === undefined || issue === undefined) return null;
  return (
    <ProvidersSlot issue={issue} route={route}>
      <CanonicalOutlineProvider issue={issue} route={route}>
        <ViewRowSlot issue={issue} route={route} />
      </CanonicalOutlineProvider>
    </ProvidersSlot>
  );
}

test("canonical totals stay authoritative through preset and words changes, then follow a refreshed answer", async () => {
  viewports.push(stubViewport(DESKTOP_WIDTH));
  const user = userEvent.setup();
  const client = newClient();
  const reads = answerReads();
  let counts = { decisions: 0, plan: 1, spec: 2, verification: 0 };
  reads.tree.mockImplementation(async (path: string) => {
    const view = new URL(path, "https://dispatch.test").searchParams.get("view");
    return canonicalAnswer({
      counts,
      view: view === "plan" || view === "spec" || view === "conversation" ? view : "conversation",
    });
  });
  client.setQueryData(issueQuery(KEY).queryKey, issueDetails());
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "plan")]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AddressedViewRow />
          <Link to={`${presetPath(KEY, "spec")}?q=lanterns`}>Lanterns</Link>
          <Link to={`${presetPath(KEY, "spec")}?q=unmatched`}>Unmatched</Link>
          <Link to={presetPath(KEY, "spec")}>Clear words</Link>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({ ...ANSWERED_COUNTS, plan: "1" })
    );
    await user.click(view.getByRole("button", { name: PRESET_NAMES.spec }));
    expect(view.getByRole("button", { name: PRESET_NAMES.spec })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({ ...ANSWERED_COUNTS, plan: "1" })
    );
    for (const name of ["Lanterns", "Unmatched", "Clear words"]) {
      await user.click(view.getByRole("link", { name }));
      expect(drawnCounts(view.container)).toEqual({ ...ANSWERED_COUNTS, plan: "1" });
    }
    expect(reads.tree).toHaveBeenCalledTimes(2);

    counts = { ...counts, spec: 3 };
    await act(async () => client.invalidateQueries({ queryKey: canonicalOutlineKey(KEY) }));
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        ...ANSWERED_COUNTS,
        plan: "1",
        spec: "3",
      })
    );

    await user.click(view.getByRole("button", { name: PRESET_NAMES.plan }));
    expect(view.getByRole("button", { name: PRESET_NAMES.plan })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await user.keyboard("tp");
    expect(view.getByRole("button", { name: PRESET_NAMES.conversation })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads.names).not.toHaveBeenCalled();
    for (const legacy of reads.legacy) expect(legacy).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("the view row draws no totals or flags while the canonical read is out, then its authoritative totals", async () => {
  const reads = answerReads();
  const pending = Promise.withResolvers<unknown>();
  reads.tree.mockReturnValue(pending.promise);
  const client = newClient();
  const view = renderViewRow(client);
  await waitFor(() => expect(client.isFetching({ queryKey: TREE_KEY })).toBe(1));
  expect(drawnCounts(view.container)).toEqual({});
  expect(view.container.querySelector("[data-preset-flag]")).toBeNull();
  expect(view.getByRole("toolbar")).toHaveTextContent(NAMES_ALONE);
  await act(async () => pending.resolve(canonicalAnswer()));
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  expect(view.getByRole("button", { name: PRESET_NAMES.plan })).toHaveAccessibleDescription("0");
  expect(reads.tree).toHaveBeenCalledTimes(1);
  for (const legacy of reads.legacy) expect(legacy).not.toHaveBeenCalled();
});

test("Threads keeps its independent count while the canonical read is out, and hides zero or an unread count", async () => {
  const reads = answerReads();
  const pending = Promise.withResolvers<unknown>();
  reads.tree.mockReturnValue(pending.promise);
  reads.replies.mockResolvedValue(
    unreadReplies([personThread("a"), personThread("b"), DAEMON_THREAD, personThread("c")])
  );
  const counted = renderViewRow(newClient());
  await waitFor(() => expect(drawnCounts(counted.container)).toEqual({ threads: "3" }));
  expect(counted.getByRole("button", { name: PRESET_NAMES.threads })).toHaveAccessibleDescription(
    `3 ${FILTER_SIGNAL_WORDS.new_replies}`
  );
  await act(async () => pending.resolve(canonicalAnswer()));
  await waitFor(() =>
    expect(drawnCounts(counted.container)).toEqual({ ...ANSWERED_COUNTS, threads: "3" })
  );
  counted.unmount();
  for (const reply of [unreadReplies([DAEMON_THREAD]), undefined]) {
    if (reply === undefined) {
      reads.replies.mockReturnValue(Promise.withResolvers<MyRepliesResponse>().promise);
    } else {
      reads.replies.mockResolvedValue(reply);
    }
    const view = renderViewRow(newClient());
    await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
    expect(view.getByRole("toolbar")).not.toHaveTextContent(FILTER_SIGNAL_WORDS.new_replies);
    view.unmount();
  }
});

test("an initially failed canonical read keeps totals unknown until its own Retry answers", async () => {
  const reads = answerReads();
  reads.tree.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "Unavailable." }));
  const client = newClient();
  const view = renderViewRow(client);
  await waitFor(() =>
    expect(client.getQueryData<OutlineReadState>(TREE_KEY)?.failure?.status).toBe(503)
  );
  expect(drawnCounts(view.container)).toEqual({});
  expect(view.getByRole("toolbar")).toHaveTextContent(NAMES_ALONE);
  reads.tree.mockResolvedValue(canonicalAnswer());
  act(() => client.getQueryData<OutlineReadState>(TREE_KEY)?.failure?.retry());
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  expect(reads.tree).toHaveBeenCalledTimes(2);
});

test("canonical totals do not wait for the separate login read", async () => {
  const reads = answerReads();
  reads.who.mockReturnValue(Promise.withResolvers<AuthenticatedUser>().promise);
  const client = newClient();
  const view = renderViewRow(client);
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  expect(client.isFetching({ queryKey: ["whoami"] })).toBe(1);
  expect(reads.tree).toHaveBeenCalledTimes(1);
});

test("a words filter never replaces canonical totals with counts of matched loaded nodes", async () => {
  const reads = answerReads();
  reads.tree.mockResolvedValue(
    canonicalAnswer({
      counts: { decisions: 3, plan: 17, spec: 99, verification: 5 },
    })
  );
  const view = renderViewRow(newClient(), `${presetPath(KEY, "conversation")}?q=lanterns`);
  await waitFor(() =>
    expect(drawnCounts(view.container)).toEqual({
      decisions: "3",
      plan: "17",
      spec: "99",
      verification: "5",
    })
  );
  expect(reads.names).not.toHaveBeenCalled();
  for (const legacy of reads.legacy) expect(legacy).not.toHaveBeenCalled();
});

test("a names-cache change cannot shorten or replace the held canonical totals", async () => {
  const reads = answerReads();
  const client = newClient();
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  await act(async () => {
    client.setQueryData(referenceTargetsQuery(["dispatch://CORE-7"]).queryKey, { targets: [] });
    await client.invalidateQueries({ queryKey: ["reference-targets"] });
  });
  expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS);
  expect(reads.names).not.toHaveBeenCalled();
  expect(reads.tree).toHaveBeenCalledTimes(1);
});

test("an auxiliary names read may fail without changing Plan's canonical total", async () => {
  const reads = answerReads();
  reads.tree.mockResolvedValue(
    canonicalAnswer({
      counts: { decisions: 0, plan: 17, spec: 2, verification: 0 },
    })
  );
  const client = newClient();
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  await waitFor(() =>
    expect(view.container.querySelector('[data-preset-count="plan"]')).toHaveTextContent("17")
  );
  await expect(client.fetchQuery(referenceTargetsQuery(["dispatch://CORE-7"]))).rejects.toThrow(
    "The count row must not request legacy names."
  );
  expect(view.container.querySelector('[data-preset-count="plan"]')).toHaveTextContent("17");
  expect(reads.tree).toHaveBeenCalledTimes(1);
});

test("an empty issue draws available zero totals only after the canonical answer arrives", async () => {
  const reads = answerReads();
  const pending = Promise.withResolvers<unknown>();
  reads.tree.mockReturnValue(pending.promise);
  const view = renderViewRow(newClient(), `${presetPath(KEY, "conversation")}?q=lanterns`);
  expect(drawnCounts(view.container)).toEqual({});
  await act(async () =>
    pending.resolve(
      canonicalAnswer({
        counts: { decisions: 0, plan: 0, spec: 0, verification: 0 },
      })
    )
  );
  await waitFor(() =>
    expect(drawnCounts(view.container)).toEqual({
      decisions: "0",
      plan: "0",
      spec: "0",
      verification: "0",
    })
  );
  expect(reads.names).not.toHaveBeenCalled();
});

test("a paged prefix keeps full canonical totals and never drains the walk for counts", async () => {
  const reads = answerReads();
  reads.tree.mockResolvedValue(
    canonicalAnswer({
      counts: { decisions: 3, plan: 17, spec: 99, verification: 5 },
      cursor: "server-next-page",
      remaining: 200,
    })
  );
  const view = renderViewRow(newClient());
  await waitFor(() =>
    expect(drawnCounts(view.container)).toEqual({
      decisions: "3",
      plan: "17",
      spec: "99",
      verification: "5",
    })
  );
  expect(reads.tree).toHaveBeenCalledTimes(1);
  expect(reads.names).not.toHaveBeenCalled();
});

test("a failed background refresh retains the last canonical totals beside the failed read", async () => {
  const reads = answerReads();
  const client = newClient();
  const view = renderViewRow(client);
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  reads.tree.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "Unavailable." }));
  await act(async () => client.invalidateQueries({ queryKey: canonicalOutlineKey(KEY) }));
  await waitFor(() =>
    expect(client.getQueryData<OutlineReadState>(TREE_KEY)?.failure).toBeDefined()
  );
  expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS);
});

test("Graph and Documents stay uncounted views in the canonical row", async () => {
  answerReads();
  const view = renderViewRow(newClient());
  await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
  for (const preset of ["graph", "documents"] as const) {
    expect(view.getByRole("button", { name: PRESET_NAMES[preset] })).toBeVisible();
    expect(view.container.querySelector(`[data-preset-count="${preset}"]`)).toBeNull();
  }
});
