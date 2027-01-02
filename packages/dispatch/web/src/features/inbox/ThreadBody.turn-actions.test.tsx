import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { Comment, IssueDetails, MyReplyThreadRow } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { InHeldFoot } from "../threads/held-foot-context";
import { ThreadBody, type TurnActions } from "./ThreadBody";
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

const THREAD: MyReplyThreadRow = {
  issue: { key: "CORE-1", title: "Fix the thing" },
  kind: "comment",
  priority_from: null,
  read_through: "2026-10-12T02:00:00Z",
  ref: "/issues/CORE-1/comments/comment-1",
  reply: {
    author: { id: "bob", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
    first_line: "Agreed.",
    id: "comment-2",
    kind: "reply",
  },
  resolved_priority: null,
  subject: "The retry budget is too small.",
  thread_id: "comment-1",
  unread: false,
  unread_count: 0,
  version: 1,
};

function serveThread(): void {
  restores.push(
    spyOn(api, "getComment").mockResolvedValue({
      comment: comment("comment-1", "The retry budget is too small."),
      replies: [
        comment("comment-2", "Agreed.", {
          author: { id: "bob", kind: "user" },
          created_at: "2026-10-12T01:00:00Z",
          reply_to: "comment-1",
        }),
      ],
    } as never),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
}

function client(): QueryClient {
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queries.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return queries;
}

async function drawnBody(turnActions?: TurnActions): Promise<HTMLElement> {
  serveThread();
  const tree: ReactNode = (
    <MemoryRouter>
      <QueryClientProvider client={client()}>
        {turnActions === undefined ? (
          <ThreadBody thread={THREAD} />
        ) : (
          <ThreadBody thread={THREAD} turnActions={turnActions} />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { container } = render(tree);
  await screen.findByText("Agreed.", { selector: "[data-inbox-thread-turn] *" });
  return container;
}

function markup(container: HTMLElement): string {
  return container.innerHTML
    .replace(/«[^»]*»|:r[0-9a-z]+:|_r_[0-9a-z]+_/g, "«id»")
    .replace(/data-block-id="[^"]*"/g, 'data-block-id="«id»"');
}

test("a turn action stands at the right end of its turn's byline, for every turn", async () => {
  const container = await drawnBody((turn) => <button type="button">Edit {turn.id}</button>);

  const lines = [...container.querySelectorAll<HTMLElement>("[data-inbox-thread-turn] > p")];
  expect(
    lines.map((line) =>
      line.closest("[data-inbox-thread-turn]")?.getAttribute("data-inbox-thread-turn")
    )
  ).toEqual(["comment-1", "comment-2"]);
  for (const line of lines) {
    const last = line.lastElementChild;
    expect(last?.hasAttribute("data-inbox-turn-actions")).toBe(true);
    expect(last?.className).toContain("ml-auto");
    expect(line.firstElementChild?.textContent).toContain("·");
  }
  expect(lines.map((line) => line.lastElementChild?.textContent)).toEqual([
    "Edit comment-1",
    "Edit comment-2",
  ]);
});

test("without turn actions the thread draws the markup it drew before the prop existed", async () => {
  const without = markup(await drawnBody());
  cleanup();
  const nothing = markup(await drawnBody(() => null));
  cleanup();
  const withActions = await drawnBody(() => <button type="button">Edit</button>);
  for (const actions of withActions.querySelectorAll("[data-inbox-turn-actions]")) actions.remove();
  const stripped = markup(withActions);

  expect(without).not.toContain("data-inbox-turn-actions");
  expect(without).toContain('data-inbox-thread-turn="comment-2"');
  expect(nothing).toBe(without);
  expect(stripped).toBe(without);
});

test("the pane hands its turn actions to the thread it draws", async () => {
  serveThread();
  const { container } = render(
    <MemoryRouter>
      <QueryClientProvider client={client()}>
        <ThreadPane thread={THREAD} turnActions={(turn) => <span>Pin {turn.id}</span>} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const line = await waitFor(() => {
    const drawnLine = container.querySelector<HTMLElement>(
      '[data-foot-conversation="line"] [data-foot-line]'
    );
    if (drawnLine === null) throw new Error("the pane draws no closed conversation line");
    return drawnLine;
  });
  await userEvent.setup().click(line);
  expect(await screen.findByText("Pin comment-2")).toBeTruthy();
  expect(screen.getByText("Pin comment-1").closest("[data-inbox-turn-actions]")).not.toBeNull();
});

async function drawnOnPage(inHeldFoot = false): Promise<HTMLElement> {
  serveThread();
  const { container } = render(
    <MemoryRouter>
      <QueryClientProvider client={client()}>
        <NoTooltips>
          <InHeldFoot value={inHeldFoot}>
            <ThreadBody thread={THREAD} />
          </InHeldFoot>
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findByText("Agreed.", { selector: "[data-inbox-thread-turn] *" });
  return container;
}

function turnOf(container: HTMLElement, id: string): HTMLElement {
  const turn = container.querySelector<HTMLElement>(`[data-inbox-thread-turn="${id}"]`);
  if (turn === null) throw new Error(`the thread draws no turn ${id}`);
  return turn;
}

function replyOf(container: HTMLElement, id: string): HTMLElement {
  return within(turnOf(container, id)).getByRole("button", { name: "Reply" });
}

function footBox(container: HTMLElement): HTMLTextAreaElement {
  const field = within(container).getByRole("textbox", { name: "Reply" });
  if (!(field instanceof HTMLTextAreaElement))
    throw new Error("the box at the foot is no textarea");
  return field;
}

function answered(container: HTMLElement): string {
  const quote = [...container.querySelectorAll("form span")].find((span) =>
    (span.textContent ?? "").startsWith("Replying to ")
  );
  return (quote?.textContent ?? "").trim();
}

test("the Inbox draws no Reply on the posts of a thread", async () => {
  const container = await drawnBody();

  expect(within(container).queryAllByRole("button", { name: "Reply" })).toHaveLength(0);
});

test("on the one page a post's Reply makes the box answer that post, and a second press or Escape takes it back to the first post", async () => {
  const container = await drawnOnPage();
  const user = userEvent.setup();
  expect(replyOf(container, "comment-1").hasAttribute("aria-label")).toBe(false);
  expect(replyOf(container, "comment-1").hasAttribute("title")).toBe(false);
  expect(answered(container)).toBe("Replying to alice");

  await user.click(replyOf(container, "comment-2"));
  expect(document.activeElement).toBe(footBox(container));
  await waitFor(() => expect(answered(container)).toBe("Replying to bob"));
  await user.click(replyOf(container, "comment-2"));
  await waitFor(() => expect(answered(container)).toBe("Replying to alice"));

  await user.click(replyOf(container, "comment-2"));
  await waitFor(() => expect(answered(container)).toBe("Replying to bob"));
  await user.click(footBox(container));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(answered(container)).toBe("Replying to alice"));

  const createComment = spyOn(api, "createComment").mockResolvedValue(
    comment("comment-3", "Thanks.", { answers: "comment-2", reply_to: "comment-1" }) as never
  );
  restores.push(createComment);
  await user.click(replyOf(container, "comment-2"));
  await user.type(footBox(container), "Thanks.");
  await user.click(within(container).getByRole("button", { name: "Send" }));
  await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
  expect(createComment.mock.calls[0]?.[1]).toMatchObject({
    body: "Thanks.",
    reply_to: "comment-2",
  });
  await waitFor(() => expect(answered(container)).toBe("Replying to alice"));
  expect(footBox(container).value).toBe("");
});

test("in the held foot the box names a chosen post alone, and a refused send keeps the choice and the words", async () => {
  const container = await drawnOnPage(true);
  const user = userEvent.setup();
  expect(answered(container)).toBe("");

  await user.click(replyOf(container, "comment-2"));
  expect(document.activeElement).toBe(footBox(container));
  await waitFor(() => expect(answered(container)).toBe("Replying to bob"));
  await user.click(replyOf(container, "comment-2"));
  await waitFor(() => expect(answered(container)).toBe(""));

  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(400, { code: "COMMENT_INPUT", error: "the comment was refused" })
  );
  restores.push(createComment);
  await user.click(replyOf(container, "comment-2"));
  await user.type(footBox(container), "Thanks.");
  await user.click(within(container).getByRole("button", { name: "Send" }));
  await screen.findByText("Couldn't send — the comment was refused");
  expect(createComment.mock.calls[0]?.[1]).toMatchObject({ reply_to: "comment-2" });
  expect(answered(container)).toBe("Replying to bob");
  expect(footBox(container).value).toBe("Thanks.");
});
