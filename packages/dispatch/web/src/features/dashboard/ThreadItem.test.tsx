import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../__tests__/shared-api";
import { userOnFakeClock } from "../../__tests__/user";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { issueCoverageQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import {
  openInteractiveScope,
  READ_SCOPE_QUIET_MS,
  readInBackground,
} from "../../api/read-purpose";
import type {
  AskRead,
  AskWithTrees,
  CommentRead,
  CommentWithTrees,
  MessageRead,
  MessageWithTrees,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import { composerNameOf } from "../conversation/composer-names";
import type { SentDraft } from "../conversation/send-request";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { NoTooltips } from "../issue-page/NoTooltips";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { AgentRegistryPoller, agentsQuery } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import { replySendKey, ThreadItem } from "./ThreadItem";

// A thread item of what waits (dispatch://INFRA-5702/spec#b-r-in-place): it reads its thread's
// own route, draws the first entry and each write the reader has not read, the reply control the
// Inbox draws for that kind of thread, and a link to the thread at its own address.

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const READER = "alice";
const KEY = "ACME-1";
const PLANNER = { id: "dashboard-planner", kind: "session" } as const;
const MARK = "2026-11-25T10:00:00Z";
const BEFORE = "2026-11-25T09:00:00Z";
const AFTER = "2026-11-25T11:00:00Z";
const COMMENT_BASE = changesBody[0] as unknown as CommentWithTrees;

function comment(id: string, body: string, at: string, author: CommentWithTrees["author"]) {
  return {
    ...COMMENT_BASE,
    anchor: null,
    author,
    body,
    body_tree: undefined,
    created_at: at,
    deleted_at: null,
    deleted_by: null,
    id,
    issue_key: KEY,
    reply_to: null,
  } as CommentWithTrees;
}

function message(id: string, body: string, at: string, author: MessageWithTrees["author"]) {
  return {
    author,
    body,
    created_at: at,
    deleted_at: null,
    edited_at: null,
    id,
    issue_key: KEY,
    target: null,
  } as unknown as MessageWithTrees;
}

/** `threadId`'s unread row of `kind`, whose reply came after the reader's mark. */
function row(kind: MyReplyThreadRow["kind"], threadId: string): MyReplyThreadRow {
  return replyRow(threadId, {
    kind,
    read_through: MARK,
    ref: `dispatch://${KEY}/${kind}/${threadId}`,
    reply: { ...replyRow(threadId).reply, author: PLANNER, created_at: AFTER },
  });
}

/** Draws `thread`'s item on `client`; `kept` is a reply the reader typed in the thread's reply box
 *  and never sent, which the box kept under the thread's send key. */
function draw(
  thread: MyReplyRow,
  kept?: SentDraft,
  client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  // The agents list as the shell's poll leaves it in the cache, read a while ago, and the shell's
  // poller (`app.tsx`), which reads it again as soon as anything drawn asks for live agents: the
  // names a thread draws come from the cache, and nothing on the item reads it again until the
  // reader reaches the reply control (R8).
  client.setQueryData(agentsQuery().queryKey, [], { updatedAt: 1 });
  if (kept !== undefined) {
    unsentDraftsOf(client).write(composerNameOf(replySendKey(thread.thread_id)), kept);
  }
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <AgentRegistryPoller />
        <NoTooltips>
          <ThreadItem closed={false} issueKey={KEY} row={thread} viewer={READER} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

test("a comment thread draws its root, the unread write and the reply box, reading its own route", async () => {
  const read: CommentRead = {
    comment: comment("c-root", "Does the count drop?", BEFORE, { id: READER, kind: "user" }),
    replies: [
      comment("c-old", "An old reply.", BEFORE, PLANNER),
      comment("c-new", "It drops when the write lands.", AFTER, PLANNER),
      comment("c-own", "My own later word.", AFTER, { id: READER, kind: "user" }),
    ],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(read);
  const listComments = spyOn(api, "listComments");
  spies.push(getComment, listComments);
  const view = draw(row("comment", "c-root"));
  try {
    await screen.findByText("It drops when the write lands.");
    expect(screen.getByText("Does the count drop?")).toBeTruthy();
    expect(screen.queryByText("An old reply.")).toBeNull();
    expect(screen.queryByText("My own later word.")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Reply" })).toBeTruthy();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/comments/c-root`);
    expect(getComment).toHaveBeenCalledWith("c-root");
    expect(listComments).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a message thread draws its root and the unread write, and links the message", async () => {
  const read = {
    message: message("m-root", "The tiles read the results.", BEFORE, PLANNER),
    replies: [message("m-new", "The children from the issue read.", AFTER, PLANNER)],
  } as unknown as MessageRead;
  const getMessage = spyOn(api, "getMessage").mockResolvedValue(read);
  const listIssueMessages = spyOn(api, "listIssueMessages");
  spies.push(getMessage, listIssueMessages);
  const view = draw(row("message", "m-root"));
  try {
    await screen.findByText("The children from the issue read.");
    expect(screen.getByText("The tiles read the results.")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/messages/m-root`);
    expect(getMessage).toHaveBeenCalledWith(KEY, "m-root");
    expect(listIssueMessages).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("an ask thread draws the ask body and the unread reply, and links the ask", async () => {
  const ask = { ...asksOpenBody[0], issue_key: KEY } as unknown as AskWithTrees;
  const read = {
    ask,
    replies: [comment("r-new", "Which thread do you mean?", AFTER, PLANNER)],
  } as unknown as AskRead;
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
  spies.push(getAsk);
  const view = draw(row("ask", ask.id));
  try {
    await screen.findByText("Which thread do you mean?");
    expect(view.container.querySelector("[data-ask-body]")).not.toBeNull();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/asks/${ask.id}`);
    expect(getAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a thread whose root its author deleted draws no reply box, only a kept draft for it", async () => {
  const root = {
    ...comment("c-gone", "", BEFORE, PLANNER),
    deleted_at: BEFORE,
    deleted_by: PLANNER,
  } as CommentWithTrees;
  const read: CommentRead = {
    comment: root,
    replies: [comment("c-after", "A reply before the delete.", AFTER, PLANNER)],
  };
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  const view = draw(row("comment", "c-gone"));
  try {
    await screen.findByText("A reply before the delete.");
    // `KeptReplyToDeleted` stands where the box would: it draws a draft kept for the root, and
    // nothing while none is kept.
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
  } finally {
    view.unmount();
  }
});

// A reply the reader kept for a deleted root stands in the box's place, naming the root's author
// from what the cache holds (`agentNames="cache"`): drawing it sends no agents read (R8), where
// `AgentName`'s live form would read the cache's stale list again.
test("a reply kept for a deleted root names its author from the cache and reads no agents", async () => {
  const author = {
    id: "dashboard-planner-titled",
    kind: "session",
    origin: { session_title: "Planner (dashboard)" },
  } as const;
  const root = {
    ...comment("c-kept", "", BEFORE, author),
    deleted_at: BEFORE,
    deleted_by: author,
  } as CommentWithTrees;
  spies.push(spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  spies.push(listAgents);
  const typed = "Raise it to five.";
  const view = draw(row("comment", "c-kept"), { body: typed, replacement: "" });
  try {
    const kept = await screen.findByRole("status");
    expect(kept.textContent).toBe(
      `The comment by Planner (dashboard) that your reply answered was deleted, so it takes no reply. Your reply is kept here:${typed}`
    );
    expect(screen.getByRole("button", { name: "Discard my draft" })).toBeTruthy();
    expect(listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("the reply control sends no agents read until the reader reaches it", async () => {
  const read: CommentRead = {
    comment: comment("c-reach", "Root words.", BEFORE, PLANNER),
    replies: [comment("c-reach-1", "A write to answer.", AFTER, PLANNER)],
  };
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  spies.push(listAgents);
  const view = draw(row("comment", "c-reach"));
  try {
    const box = await screen.findByRole("textbox", { name: "Reply" });
    expect(listAgents).not.toHaveBeenCalled();
    act(() => box.focus());
    await waitFor(() => expect(listAgents).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
  }
});

// A pointer that comes to rest on the reply control is a person's hover, which opens no scope of
// a person's read (`read-purpose.ts`). The agents read the hover enables is the person's all the
// same: the reach opens a scope before it enables the read.
test("the agents read a hover over the reply control enables is the person's", async () => {
  const read: CommentRead = {
    comment: comment("c-hover", "Root words.", BEFORE, PLANNER),
    replies: [comment("c-hover-1", "A write to answer.", AFTER, PLANNER)],
  };
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  // What each agents read named itself for.
  const named: (string | null)[] = [];
  answerRequests(
    http.get("/api/v1/agents", ({ request }) => {
      named.push(request.headers.get("Dispatch-Web-Read"));
      return Response.json([]);
    })
  );
  const view = draw(row("comment", "c-hover"));
  try {
    const box = await screen.findByRole("textbox", { name: "Reply" });
    expect(named).toEqual([]);
    await userEvent.setup().hover(box);
    await waitFor(() => expect(named).toHaveLength(1));
    expect(named).toEqual(["interactive"]);
  } finally {
    view.unmount();
  }
});

// A background read of the agents list can be out as the reader reaches the reply control: the
// shell's poll, or a refresh of the read an earlier reach enabled. With a budget that hands out no
// start it would wait as long as the page lives. A pointer that comes to rest on the control and
// a focus no press made open no scope of a person's read, so each reach asks for the read itself:
// it goes once, as the person's, the mentions offer what it answers, and the page's own unrelated
// read still waits.
for (const reach of ["first", "later"] as const) {
  test(`read ownership: the ${reach} reach of the reply control sends the agents read already out once, as the person's, while admission stays shut`, async () => {
    await onFakeClock(async () => {
      const read: CommentRead = {
        comment: comment("c-queued", "Root words.", BEFORE, PLANNER),
        replies: [comment("c-queued-1", "A write to answer.", AFTER, PLANNER)],
      };
      // Each request the item sends, by its path and the read it names. The agents list answers
      // only once the row says.
      const sent: { path: string; read: string | null }[] = [];
      const agentsAnswers: ((answer: Response) => void)[] = [];
      let claims = 0;
      const admission: ReadAdmission = {
        admit: ({ signal }) => {
          claims += 1;
          const { promise, reject } = Promise.withResolvers<never>();
          signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          return promise;
        },
      };
      const client = new DispatchQueryClient({
        api: createApiClient(
          async (input, init) => {
            const path = String(input);
            sent.push({ path, read: new Headers(init?.headers).get("Dispatch-Web-Read") });
            if (path === "/api/v1/agents") {
              const answer = Promise.withResolvers<Response>();
              agentsAnswers.push(answer.resolve);
              return answer.promise;
            }
            if (path === "/api/v1/comments/c-queued") return Response.json(read);
            if (path === "/api/v1/whoami") {
              return Response.json({ kind: "user", login: READER, scopes: ["person"] });
            }
            if (path === "/api/v1/users") return Response.json({ users: [] });
            if (path === `/api/v1/issues/${KEY}/collaborators`) {
              return Response.json({
                agents: [],
                issue_key: KEY,
                legion_registry: "ok",
                people: [],
              });
            }
            return Response.json(
              { code: "NOT_FOUND", error: `no route for ${path}` },
              { status: 404 }
            );
          },
          undefined,
          undefined,
          "initial",
          admission
        ),
        defaultOptions: { queries: { retry: false } },
      });
      const agentReads = () => sent.filter(({ path }) => path === "/api/v1/agents");
      const user = userOnFakeClock();
      // The item's own reads go as the person's, so the shut budget below holds back nothing it
      // draws.
      openInteractiveScope(client);
      const view = draw(row("comment", "c-queued"), undefined, client);
      const replyBox = () => screen.queryByRole("textbox", { name: "Reply" });
      try {
        await onRealTurns(() => replyBox() !== null, "the reply box drawn");
        // That scope, closed by its quiet wait.
        await tick(READ_SCOPE_QUIET_MS * 2);
        const box = replyBox() as HTMLElement;
        expect(agentReads()).toEqual([]);
        if (reach === "later") {
          // The first reach enables the list's read, which answers and stays enabled.
          await user.hover(box);
          await tick(0);
          expect(agentReads()).toEqual([{ path: "/api/v1/agents", read: "interactive" }]);
          await act(async () => {
            agentsAnswers[0]?.(Response.json([]));
          });
          await onRealTurns(
            () => client.getQueryState(agentsQuery().queryKey)?.fetchStatus === "idle",
            "the first reach's agents read answered"
          );
          await user.unhover(box);
          await tick(READ_SCOPE_QUIET_MS * 2);
          agentsAnswers.length = 0;
        }
        sent.length = 0;
        const asked = claims + 2;
        act(() => {
          readInBackground(client, () => {
            void client.prefetchQuery(issueCoverageQuery("ACME-2"));
            // The shell's poll of the list nothing enabled yet, or an event's refresh of the read
            // the earlier reach enabled.
            if (reach === "first") void client.prefetchQuery(agentsQuery());
            else void client.invalidateQueries({ exact: true, queryKey: agentsQuery().queryKey });
          });
        });
        await onRealTurns(() => claims === asked, "the background reads waiting for a start");
        expect(sent).toEqual([]);

        if (reach === "first") await user.hover(box);
        else act(() => box.focus());
        await tick(0);
        expect(agentReads(), "the reach sent no agents read as the person's").toEqual([
          { path: "/api/v1/agents", read: "interactive" },
        ]);

        // The mentions offer what that read answers. The read is still out as `@` opens them, so
        // the picker's own refresh of the list joins it.
        act(() => box.focus());
        await user.keyboard("@");
        await act(async () => {
          agentsAnswers[0]?.(Response.json([plannerAgent()]));
        });
        await onRealTurns(
          () =>
            screen
              .queryAllByRole("option")
              .some((option) => option.textContent?.includes("Planner") === true),
          "the mentions offering the agent the read answered"
        );
        expect(agentReads(), "the agents list was read more than once").toEqual([
          { path: "/api/v1/agents", read: "interactive" },
        ]);
        expect(sent.some(({ path }) => path.endsWith("/coverage"))).toBe(false);
        expect(client.getQueryState(issueCoverageQuery("ACME-2").queryKey)?.fetchStatus).toBe(
          "fetching"
        );
      } finally {
        await act(async () => {
          for (const answer of agentsAnswers) answer(Response.json([]));
          view.unmount();
          client.clear();
        });
      }
    });
  });
}
