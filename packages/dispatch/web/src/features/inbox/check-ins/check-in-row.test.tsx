import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { MyReplyThreadRow } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { test } from "../../../__tests__/unmounting-test";
import { api } from "../../../api/client";
import { CheckInStanding } from "../../issue-page/timeline/check-in/CheckInStanding";
import { COPY_REF_SELECTOR } from "../../refs/CopyRefButton";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { InboxAskWrites } from "../InboxAskWrites";
import { ThreadShortRow } from "../ThreadShortRow";
import { CheckInStandingSlot } from "./check-in-chart-slots";
import type { InboxReplyRow } from "./report-line";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
});

const PLAIN: MyReplyThreadRow = {
  approval_gate: [
    { approval: { carries_version: null, latest_version: 1, state: "draft" }, artifact_id: "a1" },
  ],
  issue: { key: "CORE-1", title: "Fix the thing" },
  kind: "comment",
  priority_from: null,
  read_through: "2026-10-12T00:30:00Z",
  ref: "/issues/CORE-1/comments/comment-1",
  reply: {
    author: { id: "architect", kind: "session" },
    created_at: "2026-10-12T01:00:00Z",
    first_line: "**Overall:** the proxy runs on staging.",
    id: "comment-2",
    kind: "reply",
  },
  resolved_priority: null,
  subject: "How does the proxy stand?",
  thread_id: "comment-1",
  unread: true,
  unread_count: 1,
  version: 1,
};

const CHECK_IN = {
  ...PLAIN,
  check_in: {
    id: "check-in-1",
    mark: { kind: "", since: null },
    next_due_at: null,
    state: "active",
  },
} satisfies MyReplyThreadRow;

// The agent reported at 01:00; a person answered it at 06:00, so the thread's newest reply is the
// person's, and the agent's message comes on the row by itself (`agent_reply`).
const ANSWERED_BY_A_PERSON = {
  ...CHECK_IN,
  agent_reply: CHECK_IN.reply,
  reply: {
    author: { id: "bob@example.test", kind: "user" },
    created_at: "2026-10-12T06:00:00Z",
    first_line: "Thanks, go on.",
    id: "comment-3",
    kind: "reply",
  },
} satisfies MyReplyThreadRow & InboxReplyRow;

function drawnRow(thread: MyReplyThreadRow, phone: boolean) {
  const never = new Promise<never>(() => {});
  restores.push(
    spyOn(api, "getIssueTimeline").mockReturnValue(never),
    spyOn(api, "getIssueMilestones").mockReturnValue(never),
    spyOn(api, "getIssue").mockReturnValue(never)
  );
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queries.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const { container } = render(
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <InboxAskWrites>
          <CheckInStandingSlot.Provider value={CheckInStanding}>
            <ul>
              <ThreadShortRow
                group="threads"
                marked={false}
                onMark={() => {}}
                onSelect={() => {}}
                ordinal={undefined}
                phone={phone}
                row={{ kind: "thread", thread }}
                section="human"
                selected
                thread={thread}
                titleOpensRow
              />
            </ul>
          </CheckInStandingSlot.Provider>
        </InboxAskWrites>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const head = container.querySelector<HTMLElement>("[data-inbox-row-head]");
  if (head === null) throw new Error("the row draws no head line");
  return {
    approval: container.querySelector("[data-inbox-approval]")?.getAttribute("data-inbox-approval"),
    copy: container.querySelector(COPY_REF_SELECTOR),
    actions: container.querySelector("[data-inbox-row-actions]"),
    head,
    room: container.querySelectorAll("[data-inbox-row-context] [data-check-in-standing-room]"),
    age: container.querySelector("time")?.getAttribute("datetime"),
    text: container.querySelector<HTMLElement>("[data-inbox-row-text]"),
    waiting: container.querySelector('[data-check-in-standing="waiting-on-you"]'),
  };
}

test("a check-in row on a wide screen reads its newest report without the Overall label in place of the thread's subject, names no approval nobody asked for, and keeps its actions", () => {
  const row = drawnRow(CHECK_IN, false);
  const report = row.head.querySelector("[data-inbox-check-in-report]");
  expect(report?.textContent).toContain("the proxy runs on staging.");
  expect(report?.textContent).not.toContain("Overall");
  // One block box cuts the line with an ellipsis at the room the row gives it, the words inline
  // in it; an inline-flex box grows to the whole line and is cut flush, with no ellipsis.
  expect(report?.classList).toContain("block");
  expect(report?.classList).toContain("min-w-0");
  expect(report?.classList).toContain("truncate");
  expect(report?.querySelector("[data-markdown-preview]")?.classList).toContain("inline");
  expect(row.head.textContent).not.toContain(PLAIN.subject);
  expect(row.approval).toBeUndefined();
  expect(row.room).toHaveLength(1);
  expect(row.actions).not.toBeNull();
  expect(row.text).toBeNull();
});

test("a check-in row on a phone reads as a question's row does: the agent's name and the unread dot over the report, and no actions: its pane holds the Dismiss", () => {
  const row = drawnRow(CHECK_IN, true);
  expect(row.head.querySelector("[data-inbox-check-in-report]")).toBeNull();
  expect(row.head.querySelector("[data-agent-name]")).not.toBeNull();
  expect(row.head.querySelector('[role="img"][aria-label="Unread"]')).not.toBeNull();
  const report = row.text?.querySelector("[data-inbox-check-in-report]");
  expect(report?.textContent).toContain("the proxy runs on staging.");
  expect(report?.textContent).not.toContain("Overall");
  expect(row.actions).toBeNull();
  expect(row.copy).toBeNull();
  expect(row.approval).toBeUndefined();
});

test("a check-in row uses its From you flag before the thread is read", () => {
  const waiting = { ...CHECK_IN, check_in: { ...CHECK_IN.check_in, from_you: true } };
  expect(drawnRow(waiting, false).waiting?.textContent).toBe("Waiting on you");
  expect(drawnRow(CHECK_IN, false).waiting).toBeNull();
});

test("an ordinary comment row on a phone keeps its subject, its replied line, its approval and its actions", () => {
  const row = drawnRow(PLAIN, true);
  expect(row.head.textContent).toContain(PLAIN.subject);
  expect(row.text?.textContent).toContain("replied");
  expect(row.text?.querySelector("[data-inbox-check-in-report]")).toBeNull();
  expect(row.approval).toBe("not_requested");
  expect(row.actions).not.toBeNull();
  expect(row.room).toHaveLength(0);
});

test("after a person answers the agent's report, the row's author, its tooltip, its accessible name and its age are those of the agent's message whose sentence it shows", () => {
  const wide = drawnRow(ANSWERED_BY_A_PERSON, false);
  const report = wide.head.querySelector("[data-inbox-check-in-report]");
  expect(report?.textContent).toContain("the proxy runs on staging.");
  expect(report?.querySelector(".sr-only")?.textContent).toContain("architec");
  expect(report?.querySelector("[title]")?.getAttribute("title")).toContain("architec");
  expect(report?.textContent).not.toContain("bob");
  expect(wide.age).toBe(CHECK_IN.reply.created_at);
  cleanup();

  const phone = drawnRow(ANSWERED_BY_A_PERSON, true);
  expect(phone.head.querySelector("[data-agent-name]")?.textContent).toContain("architec");
  expect(phone.head.textContent).not.toContain("bob");
  expect(phone.text?.textContent).toContain("the proxy runs on staging.");
  expect(phone.age).toBe(CHECK_IN.reply.created_at);
});
