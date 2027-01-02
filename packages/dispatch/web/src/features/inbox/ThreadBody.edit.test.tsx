import { afterEach, beforeAll, expect, type Mock, spyOn } from "bun:test";
import type { Comment, IssueDetails, MyReplyThreadRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import {
  newQueryClient,
  REFUSAL,
  REFUSED_NOTE,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { test } from "../../__tests__/unmounting-test";
import { api, commentBodyRequest } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { useThreadActions } from "../issue-threads/ThreadActions";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { ThreadPane } from "./ThreadPane";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  window.localStorage.clear();
});

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

function threadRow(id: string, subject: string): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "comment",
    priority_from: null,
    read_through: "2026-10-12T02:00:00Z",
    ref: `/issues/CORE-1/comments/${id}`,
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: `${id}-reply`,
      kind: "reply",
    },
    resolved_priority: null,
    subject,
    thread_id: id,
    unread: false,
    unread_count: 0,
    version: 1,
  };
}

const RETRY = threadRow("comment-1", "The retry budget is too small.");
const OTHER = threadRow("comment-9", "The cache warms too late.");

interface Served {
  readonly save: Mock<typeof api.saveCommentBody>;
}

function serve(): Served {
  const threads = new Map([
    [
      "comment-1",
      {
        comment: comment("comment-1", "The retry budget is too small."),
        replies: [
          comment("comment-1-reply", "Agreed.", {
            author: { id: "bob", kind: "user" },
            created_at: "2026-10-12T01:00:00Z",
            reply_to: "comment-1",
          }),
        ],
      },
    ],
    [
      "comment-9",
      {
        comment: comment("comment-9", "The cache warms too late.", {
          author: { id: "bob", kind: "user" },
        }),
        replies: [
          comment("comment-9-reply", "It waits for the first read.", {
            author: { id: "bob", kind: "user" },
            created_at: "2026-10-12T01:00:00Z",
            reply_to: "comment-9",
          }),
        ],
      },
    ],
  ]);
  const save = spyOn(api, "saveCommentBody").mockImplementation(async ({ body, path }) => {
    const saved = threads.get(path.split("/").at(-2) ?? "");
    if (saved !== undefined) {
      saved.comment = {
        ...saved.comment,
        body: (body as { body: string }).body,
        edited_at: "2026-10-12T03:00:00Z",
      };
    }
    return undefined as never;
  });
  restores.push(
    save,
    spyOn(api, "getComment").mockImplementation(async (id) => {
      const thread = threads.get(id);
      if (thread === undefined) throw new Error(`no thread ${id}`);
      return structuredClone(thread) as never;
    }),
    spyOn(api, "getCommentBody").mockImplementation(async (id) => ({
      answer: {
        blocks: [],
        body: threads.get(id)?.comment.body ?? "",
        id,
        indexed: false,
      },
      etag: '"0"',
    })),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  return { save };
}

function Pane({ thread }: { readonly thread: MyReplyThreadRow }): ReactNode {
  return <ThreadPane key={thread.thread_id} thread={thread} />;
}

function TabPane({ thread }: { readonly thread: MyReplyThreadRow }): ReactNode {
  const turnActions = useThreadActions("CORE-1", thread);
  return (
    <ThreadPane
      key={thread.thread_id}
      thread={thread}
      turnActions={turnActions}
      withinIssue="CORE-1"
    />
  );
}

function drawn(client: QueryClient, pane: ReactNode): ReturnType<typeof render> {
  client.setQueryData(userStateQuery().queryKey, {});
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{pane}</QueryClientProvider>
    </MemoryRouter>
  );
}

const turnOf = (id: string): HTMLElement => {
  const turn = document.querySelector<HTMLElement>(`[data-inbox-thread-turn="${id}"]`);
  if (turn === null) throw new Error(`the pane draws no turn ${id}`);
  return turn;
};

const editOf = (id: string) => within(turnOf(id)).queryByRole("button", { name: "Edit" });

const editorOf = (id: string) =>
  within(turnOf(id)).queryByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });

async function openReplies(user: UserEvent): Promise<void> {
  const line = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(
      '[data-foot-conversation="line"] [data-foot-line]'
    );
    if (found === null) throw new Error("the pane draws no closed conversation line");
    return found;
  });
  await user.click(line);
}

async function typeEdit(user: UserEvent, id: string, words: string): Promise<HTMLTextAreaElement> {
  const edit = await waitFor(() => {
    const found = editOf(id);
    if (found === null) throw new Error(`the turn ${id} offers no Edit`);
    return found;
  });
  await user.click(edit);
  const field = await waitFor(() => {
    const found = editorOf(id);
    if (found === null) throw new Error(`the turn ${id} draws no editor`);
    return found;
  });
  await user.click(field);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(words);
  return field;
}

for (const [where, Host] of [
  ["the Inbox", Pane],
  ["the Threads tab", TabPane],
] as const) {
  test(`in ${where} the author edits their comment in the pane, saves it, and reads it back edited; another person's reply offers no Edit`, async () => {
    const served = serve();
    const user = userEvent.setup();
    const client = signedInAsReader(newQueryClient());
    const view = drawn(client, <Host thread={RETRY} />);
    await openReplies(user);
    await waitFor(() => expect(editOf("comment-1")).not.toBeNull());

    const acts = turnOf("comment-1").querySelector("[data-inbox-turn-actions]");
    expect(acts?.contains(editOf("comment-1"))).toBe(true);
    expect(editOf("comment-1-reply")).toBeNull();

    await typeEdit(user, "comment-1", "The retry budget is far too small.");
    await user.click(within(turnOf("comment-1")).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(served.save).toHaveBeenCalledWith(
        commentBodyRequest("comment-1", { body: "The retry budget is far too small." }, '"0"'),
        keyedAttempt
      )
    );
    await waitFor(() => expect(editorOf("comment-1")).toBeNull());
    await waitFor(() =>
      expect(turnOf("comment-1").textContent).toContain("The retry budget is far too small.")
    );
    expect(turnOf("comment-1").textContent).toContain("edited");
    view.unmount();

    const reread = signedInAsReader(newQueryClient());
    drawn(reread, <Host thread={RETRY} />);
    await waitFor(() =>
      expect(turnOf("comment-1").textContent).toContain("The retry budget is far too small.")
    );
  });
}

test("the typed words of an open edit survive a redraw of the pane in another column, a reply that arrives, and a move to another row and back", async () => {
  serve();
  const user = userEvent.setup();
  const client = signedInAsReader(newQueryClient());
  const Columns = ({ columns, thread }: { columns: boolean; thread: MyReplyThreadRow }) =>
    columns ? (
      <section>
        <Pane thread={thread} />
      </section>
    ) : (
      <div>
        <Pane thread={thread} />
      </div>
    );
  const view = drawn(client, <Columns columns thread={RETRY} />);
  const show = (columns: boolean, thread: MyReplyThreadRow) =>
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <Columns columns={columns} thread={thread} />
        </QueryClientProvider>
      </MemoryRouter>
    );
  const words = "The retry budget is too small for a cold start.";
  const field = await typeEdit(user, "comment-1", words);

  show(false, RETRY);
  await waitFor(() => expect(editorOf("comment-1")?.value, "one column").toBe(words));
  await user.click(editorOf("comment-1") ?? field);
  await user.keyboard("{Control>}{End}{/Control}");
  await user.paste(" And a warm one.");
  show(true, RETRY);
  await waitFor(() =>
    expect(editorOf("comment-1")?.value, "two columns again").toBe(`${words} And a warm one.`)
  );

  act(() => {
    client.setQueryData(commentQuery("comment-1").queryKey, (read: unknown) => {
      const shown = read as { comment: Comment; replies: Comment[] };
      return {
        ...shown,
        replies: [
          ...shown.replies,
          comment("comment-1-late", "A late reply.", {
            author: { id: "bob", kind: "user" },
            created_at: "2026-10-12T04:00:00Z",
            reply_to: "comment-1",
          }),
        ],
      };
    });
  });
  await afterFrameAndTasks();
  expect(editorOf("comment-1")?.value, "a reply that arrived").toBe(`${words} And a warm one.`);

  show(true, OTHER);
  await waitFor(() =>
    expect(document.querySelector('[data-inbox-thread-turn="comment-9"]')).not.toBeNull()
  );
  expect(editOf("comment-9"), "another person's comment").toBeNull();
  show(true, RETRY);
  await waitFor(() =>
    expect(editorOf("comment-1")?.value, "a move to another row and back").toBe(
      `${words} And a warm one.`
    )
  );
});

test("Escape closes the pane's editor as in the margin: it asks to discard, and the focus goes back to Edit", async () => {
  serve();
  const user = userEvent.setup();
  drawn(signedInAsReader(newQueryClient()), <Pane thread={RETRY} />);
  const field = await typeEdit(user, "comment-1", "An edit the reader closes");
  act(() => field.focus());
  await user.keyboard("{Escape}");
  const question = within(turnOf("comment-1")).getByText("Discard draft?")
    .parentElement as HTMLElement;
  act(() => within(question).getByRole("button", { name: "Discard" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(editorOf("comment-1")).toBeNull());
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(editOf("comment-1"));
  expect(turnOf("comment-1").textContent).toContain("The retry budget is too small.");
});

test("by keyboard alone, Enter on the pane's Edit puts the focus in the editor, and Save gives it back to Edit", async () => {
  const served = serve();
  const user = userEvent.setup();
  drawn(signedInAsReader(newQueryClient()), <Pane thread={RETRY} />);
  const edit = await waitFor(() => {
    const found = editOf("comment-1");
    if (found === null) throw new Error("the turn comment-1 offers no Edit");
    return found;
  });
  act(() => edit.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(document.activeElement).toBe(editorOf("comment-1")));
  await user.keyboard("{Control>}a{/Control}");
  await user.keyboard("Typed by keyboard alone");
  await user.tab();
  expect(document.activeElement).toBe(
    within(turnOf("comment-1")).getByRole("button", { name: "Save" })
  );
  await user.keyboard("{Enter}");
  await waitFor(() => expect(served.save).toHaveBeenCalled());
  await waitFor(() => expect(editorOf("comment-1")).toBeNull());
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(editOf("comment-1"));
});

test("a save Dispatch refuses keeps the pane's editor open with the words and says why", async () => {
  const served = serve();
  served.save.mockRejectedValue(REFUSAL);
  const user = userEvent.setup();
  drawn(signedInAsReader(newQueryClient()), <Pane thread={RETRY} />);
  const words = "The retry budget is too small, and Dispatch refuses this.";
  await typeEdit(user, "comment-1", words);
  await user.click(within(turnOf("comment-1")).getByRole("button", { name: "Save" }));
  await within(turnOf("comment-1")).findByText(REFUSED_NOTE);
  expect(editorOf("comment-1")?.value).toBe(words);
});
