import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../__tests__/document-runtime";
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
import { EarlierApproval } from "../features/ask-body/EarlierApproval";
import { ApprovalChip } from "../features/doc/ApprovalChip";
import type { CreateEditor } from "../features/doc/editor";
import { DocumentRuntime } from "../features/doc/runtime";
import { ApprovalRequestReview, RequestAwaits } from "../features/inbox/ApprovalRequestReview";
import { AskCard } from "../features/inbox/AskCard";
import { answeredAsk, installAskCardApiMocks, thread } from "../features/inbox/ask-card-fixture";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { DocumentPane } from "../features/inbox/PaneDocument";
import { ThreadBody } from "../features/inbox/ThreadBody";
import { ThreadPane } from "../features/inbox/ThreadPane";
import { MarginProvider } from "../features/margin/margin-context";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import { loadedEngine, warmMarkdownRenderer } from "../features/refs/markdown-engine";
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

/** Draws `pane`, which holds the Inbox's pane (`#inbox-pane`), under an open's generation, runs
 *  `open` on that pane, and unmounts it. */
async function drawPane(
  queries: QueryClient,
  pane: ReactNode,
  open: (result: HTMLElement) => Promise<void>
): Promise<void> {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <InboxOpenGenerationContext value="1">{pane}</InboxOpenGenerationContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const result = view.container.querySelector<HTMLElement>("#inbox-pane");
    if (result === null) throw new Error("no result drawn");
    await open(result);
  } finally {
    view.unmount();
    queries.clear();
  }
}

/** Waits until `drawn` holds in `result`, with no Markdown still parsing, and holds that the
 *  elements the application tagged with an open's identifier are the elements the shared list's
 *  candidate selectors name in the result. */
async function listedAsTagged(
  result: HTMLElement,
  drawn: (result: HTMLElement) => void
): Promise<void> {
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
}

/** Draws `owner` in the selected result's scope, as the Inbox's column draws an owner that draws
 *  no scope of its own, and holds, once `drawn` holds, that the list names what the application
 *  tags there (`listedAsTagged`). */
function listsWhatTheApplicationTags(
  queries: QueryClient,
  owner: ReactNode,
  drawn: (result: HTMLElement) => void
): Promise<void> {
  return drawPane(
    queries,
    <section id="inbox-pane">
      <InboxOpenPaintScope threadId="result-1">{owner}</InboxOpenPaintScope>
    </section>,
    (result) => listedAsTagged(result, drawn)
  );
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

test("a comment thread's turns, bodies, a link to a deleted post, deleted line and composer: the list names what the application tags", async () => {
  registry();
  spies.push(spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as IssueDetails));
  const queries = client();
  queries.setQueryData(issueQuery("CORE-1").queryKey, { closed_at: null } as IssueDetails);
  queries.setQueryData(["comment", "comment-1"], {
    comment: comment(
      "comment-1",
      "# The retry budget\n\nIt is **too small**, as dispatch://CORE-1/comment/comment-0 said.\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```js\nconst n = 1;\n```"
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
  // The root's reference reads the comment it names, which bob deleted.
  queries.setQueryData(["comment", "comment-0"], {
    comment: comment("comment-0", "", {
      created_at: "2026-10-11T00:00:00Z",
      deleted_at: "2026-10-11T01:00:00Z",
      deleted_by: { id: "bob", kind: "user" },
    }),
    replies: [],
  });
  await listsWhatTheApplicationTags(
    queries,
    <section data-inbox-thread="comment-1">
      <ThreadBody thread={commentRow} />
    </section>,
    (result) => {
      expect(result.textContent).toContain("Agreed, raise it.");
      expect(
        result.querySelector(`[data-post-deleted][${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(result.querySelector("p a [data-post-deleted]")?.textContent).toContain(
        "Deleted by bob"
      );
      expect(
        result.querySelector(`[data-agent-name] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(
        result.querySelector(`button[type=submit] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
    }
  );
});

/** A client holding the comment thread's reads: its issue, open, and its root with one reply of
 *  the Planner's reading `reply`. */
function threadReads(reply: string): QueryClient {
  spies.push(spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as IssueDetails));
  const queries = client();
  queries.setQueryData(issueQuery("CORE-1").queryKey, { closed_at: null } as IssueDetails);
  queries.setQueryData(["comment", "comment-1"], {
    comment: comment("comment-1", "The retry budget is too small."),
    replies: [
      comment("comment-2", reply, {
        author: { id: "planner", kind: "session" },
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      }),
    ],
  });
  return queries;
}

for (const [outcome, fails, drawn] of [
  [
    "as drawn before any load",
    false,
    (result: HTMLElement) => {
      expect(result.querySelector("[data-dispatch-picture] img")).not.toBeNull();
    },
  ],
  [
    "failed, in its fallback box",
    true,
    (result: HTMLElement) => {
      expect(result.querySelector("[data-dispatch-picture] img")).toBeNull();
      expect(
        result.querySelector(`[data-dispatch-picture] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
    },
  ],
] as const) {
  test(`a reply's Dispatch picture, ${outcome}: the list names what the application tags`, async () => {
    registry();
    await drawPane(
      threadReads("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"),
      <section id="inbox-pane">
        <InboxOpenPaintScope threadId="result-1">
          <section data-inbox-thread="comment-1">
            <ThreadBody thread={commentRow} />
          </section>
        </InboxOpenPaintScope>
      </section>,
      async (result) => {
        if (fails) {
          const image = await waitFor(() => {
            const found = result.querySelector("[data-dispatch-picture] img");
            if (found === null) throw new Error("the picture is not drawn yet");
            return found;
          });
          spies.push(
            // The summary lists no document, so the fallback's link asks the names read, which
            // finds nothing at the address.
            spyOn(api, "getIssueSummary").mockResolvedValue({
              documents: [],
              key: "CORE-1",
              project: "CORE",
              status: "in_progress",
              title: "Fix the thing",
            }),
            spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
              targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
            }))
          );
          // A failed load is the browser's own event, which no reader action stands for.
          act(() => {
            image.dispatchEvent(new Event("error"));
          });
        }
        await listedAsTagged(result, drawn);
      }
    );
  });
}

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

test("a resolved decision's card with its reason: the list names what the application tags", async () => {
  registry();
  const reason = "No longer needed after the rollback.";
  const ask = answeredAsk({
    answer: null,
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-08T02:00:00Z",
      kind: "resolved",
      reason,
    },
    state: "resolved",
  });
  await listsWhatTheApplicationTags(
    client(),
    <section data-inbox-thread={ask.id}>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </section>,
    (result) => expect(result.querySelector("[data-ask-record]")?.textContent).toContain(reason)
  );
});

/** The decision block `ship_it` as its document holds it. */
const SHIP_IT_BLOCK = ":::ask{#ship_it}\nShip behind a flag?\n\n- Ship: Release it\n- Hold\n:::\n";

/** The Inbox row of the decision `SHIP_IT_BLOCK` asks, in the issue's spec. */
const shipIt = issueAsk({
  author: { id: "planner", kind: "session" },
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "ship_it",
  options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  question: "Ship behind a flag?",
});

test("a decision's early form, its question and its card with their option rows drawn before the document places them: the list names what the application tags", async () => {
  registry();
  const node = loadedEngine()?.parse(SHIP_IT_BLOCK)?.firstChild;
  if (node?.type.name !== "ask") throw new Error("the engine parsed no decision block");
  const readiness: BlockReadiness = {
    admission: { state: "writable" },
    ask: null,
    document: `sha256:${"a".repeat(64)}`,
    node: node.toJSON(),
  };
  spies.push(
    spyOn(api, "blockReadiness").mockResolvedValue(readiness),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as IssueDetails),
    // The document is never read, so the decision stands in its early form for the whole row.
    spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getArtifactText").mockImplementation(() => new Promise(() => {}))
  );
  await drawPane(
    client(),
    <DocumentRuntime.Provider value={fakeDocumentRuntime().runtime}>
      <MarginProvider>
        <DocumentPane
          artifactId="artifact-1"
          blockId="ship_it"
          decision={{
            ask: shipIt,
            initialThread: { ask: shipIt, ...shipIt.thread },
            open: undefined,
            owner: undefined,
          }}
          head={() => null}
          issueKey="CORE-1"
          item={shipIt.id}
          loadingName="spec.md"
        />
      </MarginProvider>
    </DocumentRuntime.Provider>,
    (result) =>
      listedAsTagged(result, (drawn) => {
        const early = drawn.querySelector(
          `[data-inbox-pane-early] [data-inbox-decision="${shipIt.id}"]`
        );
        expect(early?.querySelector("[data-ask-question] p")?.textContent).toBe(
          "Ship behind a flag?"
        );
        const options = [
          ...(early?.querySelectorAll(`label > [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`) ?? []),
        ].map(({ textContent }) => textContent ?? "");
        expect(options.some((words) => words.startsWith("Ship"))).toBe(true);
        expect(options).toContain("Hold");
      })
  );
});

const SPEC = { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 };

/** The issue's spec, which the approval requests and the anchored thread is anchored in. */
const specDocument: Artifact = {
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

const leadDocument: Artifact = {
  ...specDocument,
  approval: { ask_id: "ask-a", carries_version: null, latest_version: 4, state: "awaiting" },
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

test("an approval's head, with its request documents and their states, Approve, the lead document's chip and the approval it follows, its question, and a phone's line of its state: the list names what the application tags", async () => {
  const verification = { ...SPEC, artifact_id: "artifact-v", name: "verification.md" };
  await listsWhatTheApplicationTags(
    client(),
    <>
      <header>
        <ApprovalRequestReview
          artifact={leadDocument}
          ask={approvalRow}
          documents={[
            { document: SPEC, state: "awaiting" },
            { document: verification, state: "approved" },
          ]}
          onAnswered={() => {}}
        />
        <ApprovalChip approve={false} artifact={leadDocument} variant="header" />
        <EarlierApproval
          approval={{
            approved: {
              at: "2026-10-01T00:00:00Z",
              by: { id: "alice", kind: "user" },
              carries_version: null,
              version: 3,
            },
            artifact_id: "artifact-1",
            documents: [SPEC],
            name: "spec.md",
            requested_version: 4,
            version: 4,
          }}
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
        <div data-inbox-request-state="ask-a">
          <RequestAwaits documents={[{ document: SPEC, state: "awaiting" }]} />
        </div>
      </section>
    </>,
    (result) => {
      expect(
        result.querySelector(`[data-approval-request-approve] [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).not.toBeNull();
      expect(
        [...result.querySelectorAll("[data-request-document]")].map(
          ({ textContent }) => textContent
        )
      ).toEqual(["spec.md v4 · Awaiting approval", "verification.md v4 · Approved"]);
      expect(result.querySelector("[data-approval-chip-label]")?.textContent).toBe(
        "Awaiting approval"
      );
      expect(result.querySelector("[data-earlier-approval]")?.textContent).toStartWith(
        "Approved at version 3 on"
      );
      expect(result.querySelector("[data-request-awaits]")?.textContent).toStartWith("Spec v4");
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

test("an Agent conversation's turns and composer, with its quote of the reply it answers: the list names what the application tags", async () => {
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
      expect(
        result.querySelector(`[data-markdown-preview][${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
          ?.textContent
      ).toBe("— Looked at it.");
    }
  );
});

test("a body that is one Dispatch reference, one that is a reference to a deleted post and one that is a GitHub issue, each with its card's title and preview or its deleted line: the list names what the application tags", async () => {
  const queries = client();
  queries.setQueryData(["issue-message", "CORE-1", "message-1"], {
    message: message("message-1", "Ship the release **behind a flag** first.", {
      issue_key: "CORE-1",
    }),
    replies: [],
  });
  queries.setQueryData(["comment", "comment-0"], {
    comment: comment("comment-0", "", {
      deleted_at: "2026-10-12T01:00:00Z",
      deleted_by: { id: "bob", kind: "user" },
    }),
    replies: [],
  });
  queries.setQueryData(["github", "/repos/acme/widgets/issues/7"], {
    body: "Steps: **open** it.",
    title: "The widget crashes",
  });
  await listsWhatTheApplicationTags(
    queries,
    <>
      <MarkdownBody markdown="dispatch://CORE-1/message/message-1" taskComments={WHOLE_TEXT} />
      <MarkdownBody markdown="dispatch://CORE-1/comment/comment-0" taskComments={WHOLE_TEXT} />
      <MarkdownBody markdown="https://github.com/acme/widgets/issues/7" taskComments={WHOLE_TEXT} />
    </>,
    (result) => {
      expect(
        [...result.querySelectorAll(`a > [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}].font-medium`)].map(
          ({ textContent }) => textContent
        )
      ).toEqual(["Ship the release behind a flag first.", "The widget crashes"]);
      expect(
        [...result.querySelectorAll("a > [data-markdown-preview]")].map(
          ({ textContent }) => textContent
        )
      ).toEqual(["Ship the release behind a flag first.", "Steps: open it."]);
      expect(
        result.querySelector(`a [data-post-deleted][${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
      ).toHaveTextContent("Deleted by bob");
    }
  );
});

/** Draws the thread's block, `budget`, as the editor draws the block a thread is anchored to: its
 *  node view, holding the slot the thread is placed in. */
function drawAnchoredBlock(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle = await inner(root, options);
    const schema = handle.view.state.schema;
    const paragraph = schema.node("paragraph", { blockId: "budget" }, [
      schema.text("Each lease gets three attempts."),
    ]);
    const nodeView = handle.view.props.nodeViews?.paragraph?.(
      paragraph,
      handle.view,
      () => 0,
      [],
      null as never
    );
    if (nodeView === undefined) throw new Error("no paragraph node view");
    root.replaceChildren(nodeView.dom);
    return handle;
  };
}

test("a comment thread alone in its early stage, then moved by its document under its block: the list names what the application tags", async () => {
  registry();
  const documentRead = Promise.withResolvers<Artifact>();
  spies.push(
    spyOn(api, "getArtifact").mockImplementation(() => documentRead.promise),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: false,
      version: null,
    })
  );
  const queries = threadReads("Agreed, raise it.");
  // The document's reads of its blocks and its issue's asks, answered under the document page's
  // keys.
  queries.setQueryData(["artifact", "artifact-1", "blocks"], []);
  queries.setQueryData(["asks", "CORE-1"], []);
  const documents = fakeDocumentRuntime();
  const threadIn = (stage: string) => (result: HTMLElement) => {
    expect(result.querySelector(`${stage} [data-inbox-thread="comment-1"]`)?.textContent).toContain(
      "Agreed, raise it."
    );
  };
  await drawPane(
    queries,
    <DocumentRuntime.Provider
      value={{
        ...documents.runtime,
        createEditor: drawAnchoredBlock(documents.runtime.createEditor),
      }}
    >
      <MarginProvider>
        <ThreadPane
          thread={{
            ...commentRow,
            anchor: {
              artifact_id: "artifact-1",
              block_id: "budget",
              mark_id: "mark-1",
              orphaned: false,
              quote: "three attempts",
              version: 1,
            },
          }}
        />
      </MarginProvider>
    </DocumentRuntime.Provider>,
    async (result) => {
      await listedAsTagged(result, threadIn("[data-inbox-pane-early]"));
      await act(async () => documentRead.resolve(specDocument));
      await waitFor(() => expect(documents.connections).toHaveLength(1));
      act(() => documents.sync());
      await listedAsTagged(result, (placed) => {
        threadIn("[data-dispatch-thread-slot]")(placed);
        expect(placed.querySelector("[data-inbox-pane-early]")).toBeNull();
      });
    }
  );
});
