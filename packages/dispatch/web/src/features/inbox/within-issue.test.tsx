import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import type { Comment, IssueDetails, MyReplyThreadRow } from "../../api/types";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { InboxAskWrites } from "./Inbox";
import { ThreadPane } from "./ThreadPane";
import { ThreadShortRow } from "./ThreadShortRow";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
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
    created_at: "2026-10-12T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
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

function drawn(tree: ReactNode): HTMLElement {
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queries.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queries}>{tree}</QueryClientProvider>
    </MemoryRouter>
  ).container;
}

function issueLinks(container: HTMLElement): string[] {
  return [...container.querySelectorAll("a")]
    .map((link) => link.textContent ?? "")
    .filter((text) => text.includes("CORE-1") || text.includes("Fix the thing"));
}

async function drawnPane(withinIssue?: string): Promise<HTMLElement> {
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
  const container = drawn(<ThreadPane thread={THREAD} withinIssue={withinIssue} />);
  await screen.findByText("Agreed.", { selector: "[data-inbox-thread-turn] *" });
  return container;
}

function drawnRow(withinIssue?: string): HTMLElement {
  return drawn(
    <InboxAskWrites>
      <ul>
        <ThreadShortRow
          group="threads"
          marked={false}
          onMark={() => {}}
          onSelect={() => {}}
          ordinal={undefined}
          phone={false}
          row={{ kind: "thread", thread: THREAD }}
          section="human"
          selected={false}
          thread={THREAD}
          titleOpensRow
          withinIssue={withinIssue}
        />
      </ul>
    </InboxAskWrites>
  );
}

test("a pane within its thread's issue names that issue neither in its head nor in a byline", async () => {
  const within = await drawnPane("CORE-1");

  expect(issueLinks(within)).toEqual([]);
  await userEvent.setup().click(screen.getByRole("button", { name: "More" }));
  expect(screen.getByRole("menuitem", { name: "Open page" })).toBeTruthy();
  expect(within.querySelectorAll("[data-inbox-thread-turn]")).toHaveLength(2);
});

test("a pane without the issue, or within another one, names the thread's issue as before", async () => {
  const plain = issueLinks(await drawnPane());
  cleanup();
  const other = issueLinks(await drawnPane("CORE-2"));

  expect(plain.length).toBeGreaterThan(2);
  expect(other).toEqual(plain);
});

test("a row within its thread's issue drops its whole second line and keeps its copy button on the first", () => {
  const row = drawnRow("CORE-1");

  expect(row.querySelector("[data-inbox-row-context]")).toBeNull();
  expect(issueLinks(row)).toEqual([]);
  const copy = row.querySelector(COPY_REF_SELECTOR);
  expect(copy?.closest("[data-inbox-row-head]")).not.toBeNull();
  expect(row.querySelector("[data-inbox-row-head]")?.lastElementChild?.contains(copy ?? null)).toBe(
    true
  );
});

test("a row without the issue, or within another one, keeps its second line with the copy button", () => {
  for (const withinIssue of [undefined, "CORE-2"]) {
    const row = drawnRow(withinIssue);
    const context = row.querySelector("[data-inbox-row-context]");
    expect(context).not.toBeNull();
    expect(context?.querySelector(COPY_REF_SELECTOR)).not.toBeNull();
    expect(issueLinks(row).length).toBeGreaterThan(0);
    cleanup();
  }
});
