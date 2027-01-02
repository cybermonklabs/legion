import { afterEach, expect, test } from "bun:test";
import type {
  Ask,
  InboxRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDecisions,
  MyRepliesResponse,
  MyReplyThreadRow,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import {
  inboxQuery,
  issueCoverageQuery,
  standingResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { openAsk } from "../inbox/ask-card-fixture";
import { NewIssueTabs } from "../issue-page/NewIssueTabs";
import { issue } from "../margin/margin-fixture";

const { happyDOM, innerWidth } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

afterEach(() => {
  cleanup();
  act(() => happyDOM.setViewport({ width: innerWidth }));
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
  client.setQueryData(issueCoverageQuery("CORE-1").queryKey, {
    requirements: [],
  } as unknown as IssueCoverage);
  client.setQueryData(standingResultsQuery("CORE-1", false).queryKey, {
    checks: [],
  } as unknown as IssueCheckResults);
  client.setQueryData(issueDecisionsQuery("CORE-1", true).queryKey, {
    entries: [],
  } as unknown as IssueDecisions);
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

function drawTabs(client: QueryClient) {
  happyDOM.setViewport({ width: 1440 });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1/spec"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <NewIssueTabs
            activeTab="spec"
            issue={{ ...issue, artifacts: [] }}
            onBeforeTabChange={() => {}}
            onSelect={() => {}}
            page={{ asked: undefined, tree: false, views: "today", works: false, written: true }}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const threadsTab = () =>
  screen
    .getAllByRole("tab", { name: /^Threads/u })
    .filter((tab) => tab.closest("[inert]") === null);

test("the Threads tab counts the threads that wait on the reader, each once", () => {
  drawTabs(seeded());
  expect(threadsTab().map((tab) => tab.textContent)).toEqual(["Threads 3"]);
});

test("the Threads tab draws no count when nothing waits on the reader", () => {
  const client = seeded();
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(dashboardRepliesQuery("CORE-1").queryKey, {
    rows: [],
    total: 0,
  } as unknown as MyRepliesResponse);
  drawTabs(client);
  const [tab] = threadsTab();
  expect(threadsTab().map((one) => one.textContent?.trim())).toEqual(["Threads"]);
  expect(tab?.querySelector("[data-count-room]")).toHaveAttribute("aria-hidden", "true");
});
