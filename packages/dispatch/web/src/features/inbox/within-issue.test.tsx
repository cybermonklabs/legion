import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { Comment, InboxRow, IssueDetails, MyReplyThreadRow } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskShortRow } from "./AskShortRow";
import { answeredAsk, openAsk } from "./ask-card-fixture";
import { InboxAskWrites } from "./InboxAskWrites";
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
  const line = await waitFor(() => {
    const drawnLine = container.querySelector<HTMLElement>(
      '[data-foot-conversation="line"] [data-foot-line]'
    );
    if (drawnLine === null) throw new Error("the pane draws no closed conversation line");
    return drawnLine;
  });
  await userEvent.setup().click(line);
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

for (const [withinIssue, named] of [
  ["CORE-1", false],
  ["CORE-2", true],
] as const) {
  test(`an answered question's thread within ${withinIssue} holds its status until its read lands, then shows the issue's status with no end word and ${named ? "names" : "does not name"} its issue`, async () => {
    const ask = answeredAsk({ id: "ask-1", issue_key: "CORE-1" });
    const read = Promise.withResolvers<Awaited<ReturnType<typeof api.getAsk>>>();
    restores.push(
      spyOn(api, "getAsk").mockReturnValue(read.promise),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
      spyOn(api, "getIssue").mockResolvedValue({
        closed_at: null,
        status: "todo",
      } as unknown as IssueDetails)
    );
    const container = drawn(
      <InboxAskWrites>
        <ThreadPane
          thread={{
            ...THREAD,
            issue_status: "todo",
            kind: "ask",
            ref: "/issues/CORE-1/asks/ask-1",
            thread_id: "ask-1",
          }}
          withinIssue={withinIssue}
        />
      </InboxAskWrites>
    );
    const status = () => container.querySelector("[data-ask-head-status]");
    expect(await screen.findByRole("status", { name: "Opening the thread" })).toBeTruthy();
    expect(status()).toBeNull();

    read.resolve({ ask, replies: [] } as unknown as Awaited<ReturnType<typeof api.getAsk>>);
    await waitFor(() =>
      expect(status()?.querySelector("[data-status-glyph]")).toHaveAttribute(
        "data-status-glyph",
        "todo"
      )
    );
    expect(status()?.querySelector("[data-ask-state]") ?? null).toBeNull();
    expect(status()?.textContent).not.toContain("Answered");
    expect(container.querySelector("[data-ask-head-issue]") !== null).toBe(named);
  });
}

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

const ASK: InboxRow = {
  ...openAsk({ question: "Ship the retry budget change today?", urgency: "high" }),
  approval_gate: [{ approval: null, artifact_id: "artifact-1" }],
  issue: { assignee: null, key: "CORE-1", title: "Fix the thing" },
  last_reply: null,
  priority: 1,
  priority_from: null,
  resolved_priority: 1,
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

function drawnAsk(
  withinIssue: string | undefined,
  onMark?: () => void,
  ask: InboxRow = ASK
): HTMLElement {
  return drawn(
    <InboxAskWrites>
      <ul>
        <AskShortRow
          age="2h"
          ask={ask}
          group="threads"
          onMark={onMark}
          onSelect={() => {}}
          ordinal={undefined}
          phone={false}
          row={{ ask, kind: "ask" }}
          section="human"
          selected={false}
          viewer="alice"
          withinIssue={withinIssue}
        />
      </ul>
    </InboxAskWrites>
  );
}

test("an ask's row within its issue drops the issue's key, title and priority, and keeps its own urgency and approval mark on its first line", () => {
  const row = drawnAsk("CORE-1");
  const head = row.querySelector("[data-inbox-row-head]");

  expect(row.querySelector("[data-inbox-row-context]")).toBeNull();
  expect(issueLinks(row)).toEqual([]);
  expect(row.querySelector("[data-inbox-priority]")).toBeNull();
  expect(head?.querySelector('[data-inbox-urgency="high"]')).not.toBeNull();
  expect(head?.querySelector("[data-inbox-approval]")).not.toBeNull();
});

test("an ask's row without the issue, or within another one, keeps the issue, its priority and its marks on its second line", () => {
  for (const withinIssue of [undefined, "CORE-2"]) {
    const row = drawnAsk(withinIssue);
    const context = row.querySelector("[data-inbox-row-context]");
    expect(issueLinks(row).length).toBeGreaterThan(0);
    expect(context?.querySelector('[data-inbox-priority="P1"]')).not.toBeNull();
    expect(context?.querySelector('[data-inbox-urgency="high"]')).not.toBeNull();
    expect(context?.querySelector("[data-inbox-approval]")).not.toBeNull();
    cleanup();
  }
});

test("an ask's row says all the words of its approval mark in the Inbox and in an issue, and only the Inbox has them as a tooltip", () => {
  const words = "Verification · Approved v1 · changed since";
  const gated: InboxRow = {
    ...ASK,
    approval_gate: [
      {
        approval: { carries_version: null, latest_version: 1, state: "approved", version: 1 },
        artifact_id: "artifact-1",
        step: "spec",
      },
      {
        approval: { carries_version: null, latest_version: 2, state: "stale", version: 1 },
        artifact_id: "artifact-2",
        step: "criteria",
      },
    ],
  };
  for (const [withinIssue, tooltip] of [
    [undefined, words],
    ["CORE-1", null],
    ["CORE-2", null],
  ] as const) {
    const mark = drawnAsk(withinIssue, undefined, gated).querySelector("[data-inbox-approval]");
    expect(mark?.textContent, `the words within ${withinIssue}`).toBe(words);
    expect(mark?.getAttribute("title"), `the tooltip within ${withinIssue}`).toBe(tooltip);
    cleanup();
  }
});

test("an ask's row draws its mark box only when it is given a way to mark it", () => {
  expect(drawnAsk("CORE-1").querySelector("input[type='checkbox']")).toBeNull();
  cleanup();
  expect(drawnAsk("CORE-1", () => {}).querySelector("input[type='checkbox']")).not.toBeNull();
});
