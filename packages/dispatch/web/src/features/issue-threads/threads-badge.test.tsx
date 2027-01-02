import { afterEach, expect, test } from "bun:test";
import type { Ask, InboxRow, MyRepliesResponse, MyReplyThreadRow } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { inboxQuery, whoAmIQuery } from "../../api/queries";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import { openAsk } from "../inbox/ask-card-fixture";
import { IssueTabs } from "../issue/IssueTabs";
import { issue } from "../margin/margin-fixture";
import { threadsTabOn } from "../refs/page-routes";

afterEach(() => {
  cleanup();
});

function reply(
  id: string,
  unread: boolean,
  rootAuthor: MyReplyThreadRow["root_author"],
  kind: MyReplyThreadRow["kind"] = "message"
): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Threads of one issue" },
    kind,
    priority_from: null,
    read_through: "2026-11-26T11:38:06Z",
    ref: `/issues/CORE-1/messages/${id}`,
    reply: {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-11-26T11:38:06Z",
      first_line: "Done.",
      id: `${id}-reply`,
      kind: "reply",
    },
    resolved_priority: null,
    root_author: rootAuthor,
    subject: "Is the mirror caught up?",
    thread_id: id,
    unread,
    unread_count: unread ? 1 : 0,
    version: 0,
  };
}

function inboxAsk(overrides: Partial<Ask>): InboxRow {
  return {
    ...openAsk(overrides),
    issue: { assignee: "alice", key: overrides.issue_key ?? "CORE-1", title: "Fix the thing" },
    last_reply: null,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    thread: {
      answers: null,
      claimant: null,
      edits: null,
      followers: null,
      replies: null,
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    },
  };
}

function seeded(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const rows = [
    reply("mine", true, { id: "alice", kind: "user" }),
    reply("read", false, { id: "alice", kind: "user" }),
    reply("daemon", true, { id: "legion-daemon:CORE", kind: "session" }),
    reply("both", true, { id: "session-1", kind: "session" }, "ask"),
  ];
  client.setQueryData(dashboardRepliesQuery("CORE-1").queryKey, {
    rows,
    total: rows.length,
  } as unknown as MyRepliesResponse);
  client.setQueryData(inboxQuery().queryKey, [
    inboxAsk({ id: "ask-mine" }),
    inboxAsk({ id: "both" }),
    inboxAsk({ id: "ask-bob", waiting_on_person: "bob" }),
    inboxAsk({ id: "ask-elsewhere", issue_key: "CORE-2" }),
  ]);
  return client;
}

function drawTabs(client: QueryClient, path: string) {
  const search = path.includes("?") ? path.slice(path.indexOf("?")) : "";
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <IssueTabs
          activeTab="spec"
          issue={{ ...issue, artifacts: [] }}
          onBeforeTabChange={() => {}}
          onSelect={() => {}}
          page={{
            asked: undefined,
            threads: threadsTabOn(search),
            tree: false,
            views: "today",
            works: false,
            written: true,
          }}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("behind ?threads=1 the Threads tab counts the threads that wait on the reader, each once, and without it the tab row reads nothing", () => {
  drawTabs(seeded(), "/issues/CORE-1/spec?threads=1");
  expect(screen.getByRole("tab", { name: "Threads 3" })).not.toBeNull();
  cleanup();

  const plain = new QueryClient();
  drawTabs(plain, "/issues/CORE-1/spec");
  expect(screen.queryByRole("tab", { name: /^Threads/u })).toBeNull();
  expect(
    plain
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.fetchStatus !== "idle" || query.state.dataUpdatedAt !== 0)
  ).toEqual([]);
});

test("the Threads tab draws no count when nothing waits on the reader", () => {
  const client = seeded();
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(dashboardRepliesQuery("CORE-1").queryKey, {
    rows: [],
    total: 0,
  } as unknown as MyRepliesResponse);
  drawTabs(client, "/issues/CORE-1/spec?threads=1");
  const tab = screen.getByRole("tab", { name: "Threads" });
  expect(tab.textContent?.trim()).toBe("Threads");
  expect(tab.querySelector("[data-count-room]")).toHaveAttribute("aria-hidden", "true");
});
