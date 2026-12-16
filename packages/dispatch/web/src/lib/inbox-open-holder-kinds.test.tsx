import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { messageCorrectionFields } from "../__tests__/message-fixture";
import { statesOf } from "../__tests__/registry-states";
import { test } from "../__tests__/unmounting-test";
import { api } from "../api/client";
import { agentMessagesQuery, issueQuery } from "../api/queries";
import type {
  Agent,
  Artifact,
  Comment,
  InboxRow,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyThreadRow,
} from "../api/types";
import { ApprovalRequestReview } from "../features/inbox/ApprovalRequestReview";
import { AskCard } from "../features/inbox/AskCard";
import { answeredAsk, installAskCardApiMocks, thread } from "../features/inbox/ask-card-fixture";
import { ThreadBody } from "../features/inbox/ThreadBody";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import { plannerAgentRow } from "../features/threads/replies-fixture";
import {
  INBOX_OPEN_HOLDER_KINDS,
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  isInboxOpenIdentifier,
} from "./inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "./inbox-open-paint";

// The lab's insertion probe tags, on the candidate, the elements the shared list's candidate
// selectors name (`INBOX_OPEN_HOLDER_KINDS`). These rows draw real owners as the selected Inbox
// result's and hold that set equal to the one the application tagged with the open's identifier,
// so the list cannot name more, or less, than the application times.

beforeAll(warmMarkdownRenderer);
installAskCardApiMocks();

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

const planner: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

/** The agent registry's answer for `planner`. */
function registry(): void {
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([planner]))
  );
}

function client(): QueryClient {
  const made = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  made.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return made;
}

/** The elements of `result` named by what they are and the words they hold. */
const named = (elements: Iterable<Element>) =>
  [...elements].map(
    (element) =>
      `${element.localName}${element.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE) ? " (text box)" : ""}: ${(element.textContent ?? "").trim().slice(0, 40)}`
  );

/** Draws `owner` as the selected result's, waits until `drawn` holds, and holds that the elements
 *  the application tagged with the open's identifier are the elements the shared list's candidate
 *  selectors name in the result. */
async function listsWhatTheApplicationTags(
  queries: QueryClient,
  owner: ReactNode,
  drawn: (result: HTMLElement) => void
): Promise<void> {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <InboxOpenGenerationContext value="1">
          <section id="inbox-pane">
            <InboxOpenPaintScope threadId="result-1">{owner}</InboxOpenPaintScope>
          </section>
        </InboxOpenGenerationContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const result = view.container.querySelector<HTMLElement>("#inbox-pane");
    if (result === null) throw new Error("no result drawn");
    await waitFor(() => {
      expect(result.querySelector("[data-markdown-pending]")).toBeNull();
      drawn(result);
    });
    const tagged = [...result.querySelectorAll("[elementtiming]")].filter((element) =>
      isInboxOpenIdentifier(element.getAttribute("elementtiming") ?? "")
    );
    const listed = result.querySelectorAll(
      INBOX_OPEN_HOLDER_KINDS.map(({ candidate }) => candidate).join(", ")
    );
    expect(tagged.length).toBeGreaterThan(0);
    expect(named(listed)).toEqual(named(tagged));
  } finally {
    view.unmount();
    queries.clear();
  }
}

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

const commentRow: MyReplyThreadRow = {
  issue: { key: "CORE-1", title: "Fix the thing" },
  kind: "comment",
  priority_from: null,
  read_through: "2026-10-12T03:00:00Z",
  ref: "/issues/CORE-1?comment=comment-1",
  reply: {
    author: { id: "planner", kind: "session" },
    created_at: "2026-10-12T01:00:00Z",
    first_line: "Agreed.",
    id: "comment-2",
    kind: "reply",
  },
  resolved_priority: null,
  subject: "The retry budget",
  thread_id: "comment-1",
  unread: false,
  unread_count: 0,
  version: 1,
};

test("a comment thread's turns, bodies, deleted line and composer: the list names what the application tags", async () => {
  registry();
  spies.push(spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as IssueDetails));
  const queries = client();
  queries.setQueryData(issueQuery("CORE-1").queryKey, { closed_at: null } as IssueDetails);
  queries.setQueryData(["comment", "comment-1"], {
    comment: comment(
      "comment-1",
      "# The retry budget\n\nIt is **too small**.\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```js\nconst n = 1;\n```"
    ),
    replies: [
      comment("comment-2", "Agreed, raise it.", {
        author: { id: "planner", kind: "session" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
      comment("comment-3", "", {
        created_at: "2026-10-12T02:00:00Z",
        deleted_at: "2026-10-12T02:30:00Z",
        deleted_by: { id: "alice", kind: "user" },
        reply_to: "comment-1",
      }),
    ],
  });
  await listsWhatTheApplicationTags(
    queries,
    <section data-inbox-thread="comment-1">
      <ThreadBody thread={commentRow} />
    </section>,
    (result) => {
      expect(result.textContent).toContain("Agreed, raise it.");
      expect(result.querySelector("[data-post-deleted]")).not.toBeNull();
      expect(
        result.querySelector(`[data-agent-name] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(
        result.querySelector(`button[type=submit] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
    }
  );
});

for (const [state, ask] of [
  ["open", answeredAsk({ answer: null, state: "open" })],
  ["answered", answeredAsk()],
] as const) {
  test(`a decision's card, ${state}, with its asker and its options: the list names what the application tags`, async () => {
    registry();
    await listsWhatTheApplicationTags(
      client(),
      <section data-inbox-thread={ask.id}>
        <AskCard ask={ask} initialThread={thread(ask)} />
      </section>,
      (result) => {
        expect(
          [...result.querySelectorAll("[data-inbox-open-body] p")].some(
            (paragraph) => paragraph.textContent === ask.question
          )
        ).toBe(true);
        expect(
          result.querySelectorAll(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`).length
        ).toBeGreaterThan(1);
      }
    );
  });
}

const SPEC = { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 };

const leadDocument: Artifact = {
  approval: { ask_id: "ask-a", carries_version: null, latest_version: 4, state: "awaiting" },
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const approvalRow = {
  answer: null,
  approval: {
    artifact_id: "artifact-1",
    documents: [SPEC],
    name: "spec.md",
    requested_version: 4,
    version: 4,
  },
  asked_by: { id: "alice", kind: "user" },
  body: "Approve spec.md at version 4?",
  created_at: "2026-10-02T09:00:00Z",
  edited_at: "2026-10-02T09:00:00Z",
  id: "ask-a",
  issue_key: "CORE-1",
  kind: "approval",
  options: [{ label: "Approve" }, { label: "Request changes" }],
  owner: { issue_key: "CORE-1", kind: "issue", title: "Ship it" },
  project: "CORE",
  ref: "/issues/CORE-1/docs/spec",
  state: "open",
  urgency: "normal",
} as unknown as InboxRow;

test("an approval's head, with its request documents and Approve, and its question: the list names what the application tags", async () => {
  await listsWhatTheApplicationTags(
    client(),
    <>
      <header>
        <ApprovalRequestReview
          artifact={leadDocument}
          ask={approvalRow}
          documents={[{ document: SPEC, state: "awaiting" }]}
          onAnswered={() => {}}
        />
      </header>
      <section data-inbox-pane-scroller="">
        <div data-inbox-approval-question="ask-a">
          <MarkdownBody
            markdown="Approve **spec.md** at version 4?"
            surface="approval-ask-question"
            taskComments={WHOLE_TEXT}
          />
        </div>
      </section>
    </>,
    (result) => {
      expect(
        result.querySelector(`[data-approval-request-approve] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(result.querySelector("[data-request-document]")).not.toBeNull();
      expect(result.querySelector("[data-inbox-approval-question] p")?.textContent).toContain(
        "spec.md"
      );
    }
  );
});

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

test("an Agent conversation's turns and composer: the list names what the application tags", async () => {
  registry();
  const queries = client();
  queries.setQueryData(agentMessagesQuery("planner").queryKey, [
    {
      message: message("message-1", "Have a **look** at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  await listsWhatTheApplicationTags(
    queries,
    <section data-inbox-thread="message-1">
      <ThreadBody thread={plannerAgentRow({ unread_reply_ids: [] })} />
    </section>,
    (result) => {
      expect(result.textContent).toContain("Looked at it.");
      expect(
        result.querySelector(`[data-agent-name] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(
        result.querySelector(`button[type=submit] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
    }
  );
});
