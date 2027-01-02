import { afterEach, expect, spyOn } from "bun:test";
import type { AskRead, CommentRead, CommentThreadPage, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import {
  askThreadQuery,
  handoffsQuery,
  inboxQuery,
  issueQuery,
  myRepliesOwnerQuery,
  userStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import { PanelShown } from "../../components/KeptPanel";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, type KeymapScope, useKeymapScope } from "../../hooks/keymap";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import askBody from "../issue-page/threads/fixtures/ask.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import { parseIssuePath } from "../refs/page-routes";
import { askQuery, commentQuery } from "../refs/reference-target";
import ThreadsTab from "./ThreadsTab";
import { threadEventsQuery } from "./thread-events";
import {
  issueAskThreadsQuery,
  issueCommentThreadsQuery,
  issueMessageThreadsQuery,
} from "./useIssueThreads";

const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Synthetic threads",
};

const viewport = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

const startWidth = viewport.innerWidth;

const boxWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");

const undo: (() => void)[] = [];

afterEach(() => {
  for (const step of undo.splice(0).reverse()) step();
  if (boxWidth !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", boxWidth);
  viewport.happyDOM.setViewport({ width: startWidth });
});

function page<T>(threads: readonly T[]) {
  return { pageParams: [null], pages: [{ before: null, remaining: 0, threads: [...threads] }] };
}

const COMMENT = (() => {
  const first = ((commentsBody as unknown as CommentThreadPage).threads ?? [])[0];
  if (first === undefined) throw new Error("the recorded page holds no comment thread");
  return {
    ...first,
    comment: {
      ...first.comment,
      author: { id: "alice", kind: "user" as const },
      body: "Synthetic words",
      id: "c-1",
    },
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, 5)).toISOString(),
  };
})();

function commentRead(): CommentRead {
  const read = commentBody as unknown as CommentRead;
  return { ...read, comment: { ...read.comment, id: "c-1", issue_key: ISSUE.key } };
}

function openAsk() {
  const read = askBody as unknown as AskRead;
  const options = [{ label: "Leave them out" }, { label: "Keep them" }];
  const ask = {
    ...read.ask,
    approval: undefined,
    author: { id: "bob", kind: "user" as const },
    block_artifact: undefined,
    id: "ask-1",
    issue_key: ISSUE.key,
    options,
  };
  return {
    ...ask,
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, 6)).toISOString(),
    last_reply: null,
    thread: { ...read, ask, replies: [] },
  };
}

function absent(): ApiError {
  return new ApiError(404, { error: "not found" });
}

function drawThreadsTab(width: number) {
  viewport.happyDOM.setViewport({ width });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? width : (boxWidth?.get?.call(this) ?? 0);
    },
  });
  const ask = openAsk();
  const askRead = { ...ask.thread, ask } as unknown as AskRead;
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  undo.push(() => client.clear());
  const replies = { as_of: "2026-11-26T12:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
  client.setQueryData(issueCommentThreadsQuery(ISSUE.key).queryKey, page([COMMENT]));
  client.setQueryData(issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey, page([]));
  client.setQueryData(issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey, page([]));
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([ask]));
  client.setQueryData(handoffsQuery(ISSUE.key).queryKey, []);
  client.setQueryData(myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey, replies);
  client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, replies);
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userStateQuery().queryKey, {
    [ISSUE.key]: { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
  });
  client.setQueryData(["events", ISSUE.key, "head"], []);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 1], []);
  client.setQueryData(threadEventsQuery(ISSUE.key).queryKey, { pageParams: [null], pages: [[]] });
  client.setQueryData(issueQuery(ISSUE.key).queryKey, {
    artifacts: [],
    closed_at: null,
    key: ISSUE.key,
    title: ISSUE.title,
  } as unknown as IssueDetails);
  client.setQueryData(["subscribers", ISSUE.key], []);
  client.setQueryData(commentQuery("c-1").queryKey, commentRead());
  client.setQueryData(askThreadQuery("ask-1").queryKey, askRead);
  client.setQueryData(askQuery("ask-1").queryKey, askRead);
  const reads = [
    spyOn(api, "listCommentThreads").mockResolvedValue(
      page([COMMENT]).pages[0] as CommentThreadPage
    ),
    spyOn(api, "listMessageThreads").mockRejectedValue(absent()),
    spyOn(api, "listAskThreads").mockResolvedValue(page([ask]).pages[0] as never),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "getIssue").mockImplementation(
      async () => client.getQueryData(issueQuery(ISSUE.key).queryKey) as IssueDetails
    ),
    spyOn(api, "getComment").mockResolvedValue(commentRead()),
    spyOn(api, "getAsk").mockResolvedValue(askRead),
    spyOn(api, "getMessage").mockRejectedValue(absent()),
    spyOn(api, "getHandoff").mockRejectedValue(absent()),
  ];
  undo.push(() => {
    for (const read of reads) read.mockRestore();
  });
  render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <PanelShown value={true}>
            <IssueScopes />
            <IssueThreads />
          </PanelShown>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { user: userEvent.setup() };
}

function IssueThreads(): ReactNode {
  const route = parseIssuePath(useLocation().pathname);
  return (
    <ThreadsTab
      issueKey={ISSUE.key}
      priorities={ISSUE}
      record={route?.kind === "threads" ? route.record : undefined}
      title={ISSUE.title}
    />
  );
}

function IssueScopes(): ReactNode {
  useKeymapScope("issue");
  useKeymapScope("threads");
  return null;
}

function pushedScopes(): Set<KeymapScope> {
  const drops = (["threads", "ask"] as const).map((scope) =>
    appKeymap.register(scope, [
      {
        effect: "moves nothing",
        id: `pushed-${scope}`,
        keys: "F19",
        label: `Scope ${scope} is pushed`,
        palette: true,
        run: () => undefined,
      },
    ])
  );
  try {
    return new Set(
      appKeymap
        .actions()
        .filter(({ id }) => id.startsWith("pushed-"))
        .map(({ scope }) => scope)
    );
  } finally {
    for (const drop of drops) drop();
  }
}

function acting(): readonly [rewrite: boolean, reply: boolean] {
  const pushed = pushedScopes();
  const described = appKeymap.describe();
  const live = (scope: KeymapScope, id: string) =>
    pushed.has(scope) &&
    described.some((each) => each.scope === scope && each.id === id && each.enabled);
  return [live("ask", "rewrite"), live("threads", "reply")];
}

async function rowDrawn(id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const found = document.querySelector<HTMLElement>(
      `ul[aria-label="Threads"] [data-inbox-row="${CSS.escape(id)}"]`
    );
    if (found === null) throw new Error(`the list draws no row ${id}`);
    return found;
  });
}

test("on the Threads tab beside the column, the question's Rewrite and the thread's Reply never both hold r, from a thread's row or the body, or from a question's row, its option or the body", async () => {
  const { user } = drawThreadsTab(1_440);
  const comment = await rowDrawn("reply:c-1");
  const ask = await rowDrawn("ask-1");
  const seen: [string, ReturnType<typeof acting>][] = [];

  await user.click(comment);
  await screen.findByText("Synthetic words", { selector: "[data-testid='inbox-pane-scroller'] *" });
  seen.push(["the thread's row", acting()]);
  act(() => comment.blur());
  seen.push(["the body, with the thread open", acting()]);
  await user.click(ask);
  const option = await screen.findByRole("radio", { name: "Keep them" });
  seen.push(["the question's row", acting()]);
  act(() => option.focus());
  seen.push(["an option of the question's card", acting()]);
  act(() => option.blur());
  seen.push(["the body, with the question open", acting()]);
  await afterFrameAndTasks();

  expect(seen).toEqual([
    ["the thread's row", [false, true]],
    ["the body, with the thread open", [false, true]],
    ["the question's row", [true, false]],
    ["an option of the question's card", [true, false]],
    ["the body, with the question open", [true, false]],
  ]);
});

test("on the Threads tab below the split width, the question's Rewrite and the thread's Reply never both hold r, from a thread's row, a question's row, or its reading view's option", async () => {
  const { user } = drawThreadsTab(900);
  const comment = await rowDrawn("reply:c-1");
  const ask = await rowDrawn("ask-1");
  const seen: [string, ReturnType<typeof acting>][] = [];

  act(() => comment.focus());
  seen.push(["the thread's row", acting()]);
  act(() => ask.focus());
  seen.push(["the question's row", acting()]);
  await user.keyboard("{Enter}");
  const option = await screen.findByRole("radio", { name: "Keep them" });
  await afterFrameAndTasks();
  act(() => option.focus());
  seen.push(["an option of the question's reading view", acting()]);

  expect(seen).toEqual([
    ["the thread's row", [false, true]],
    ["the question's row", [false, false]],
    ["an option of the question's reading view", [true, false]],
  ]);
});
