import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { userOnFakeClock } from "../../__tests__/user";
import { DispatchQueryClient } from "../../api/query-client";
import type { Artifact, ArtifactText, DecisionEntry, IssueDecisions } from "../../api/types";
import type { ReplyTarget } from "../conversation/composer-model";
import { MentionComposer } from "../conversation/MentionComposer";
import { AskCard } from "../inbox/AskCard";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import {
  AskClarificationWritesContext,
  AskReplyWritesContext,
  useOutstandingAnswerWrites,
} from "../inbox/outstanding-answers";
import { DecisionActions } from "../issue-page/DecisionActions";
import { DecisionCard } from "../margin/DecisionCard";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { writesOf } from "./write-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  cleanup();
  realClock();
});

const WORDS = "Ship it on Friday.";
const QUOTE = "The presets are queries over the one tree.";
const DECISION_TEXT = `:::decision{#d1}\n${QUOTE}\n:::\n`;

const spec: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-spec",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "artifact:artifact-spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const decision: DecisionEntry = {
  answer: null,
  answer_state: null,
  answered_at: null,
  answered_by: null,
  changed_at: "2026-11-05T00:00:00Z",
  changed_version: 1,
  decided_by: { id: "planner", kind: "session" },
  declined: false,
  declined_note: null,
  document: {
    artifact_id: spec.id,
    block: `${spec.ref_key}#d1`,
    block_id: "d1",
    ref: "dispatch://CORE-1/spec",
  },
  from_ask: [],
  kept: null,
  kept_by: null,
  kept_text_sum: null,
  kind: "agent",
  multiple: null,
  node: { id: `${spec.ref_key}#d1`, kind: "block" },
  options: null,
  question: null,
  readings: [],
  ref: "dispatch://CORE-1/spec#b-d1",
  replaced: false,
  resolution: null,
  selected: null,
  shaped: [],
  text: DECISION_TEXT,
  text_sha256: "sum",
  uncertainty: null,
  uncertainty_reason: null,
  urgency: null,
  waiting_review: true,
};

const decisions: IssueDecisions = {
  decisions: [],
  document: null,
  entries: [decision],
  open_questions: [],
};

const change = { anchor: { artifact: spec.id, occurrence: 0, quote: QUOTE }, body: WORDS };

const first: ReplyTarget = {
  actor: { id: "bob", kind: "user" },
  excerpt: "When does it ship?",
  id: "comment-1",
  parentKind: "comment",
};

const composer = (replyTo: ReplyTarget | null) => (
  <MentionComposer
    box="conversation-composer"
    onClose={() => {}}
    onSent={() => {}}
    owner={{ issueKey: "CORE-1", kind: "issue" }}
    replyTo={replyTo}
  />
);

const answered = answeredAsk();
const open = answeredAsk({ answer: null, state: "open" });

const reply = {
  body: { ask_id: answered.id, body: WORDS },
  field: /^Reply$/,
  page: <AskCard ask={answered} initialThread={thread(answered)} />,
  sends: "Reply",
};

const questionBack = {
  body: { ask_id: open.id, body: WORDS },
  field: /^Ask a question back$/,
  page: <AskCard ask={open} initialThread={thread(open, [])} />,
  sends: "Ask back",
};

function InboxWrites({ children }: { children: ReactNode }): ReactNode {
  return (
    <AskClarificationWritesContext value={useOutstandingAnswerWrites()}>
      <AskReplyWritesContext value={useOutstandingAnswerWrites()}>{children}</AskReplyWritesContext>
    </AskClarificationWritesContext>
  );
}

interface CommentPost {
  readonly body: object;
  readonly field: RegExp;
  readonly opens?: string;
  readonly page: ReactNode;
  readonly sends: string;
}

const COMMENT_POSTS: readonly [string, CommentPost][] = [
  [
    "a composer's comment",
    { body: { body: WORDS }, field: /^Comment$/, page: composer(null), sends: "Send" },
  ],
  [
    "a composer's reply",
    {
      body: { body: WORDS, reply_to: first.id },
      field: /^Comment$/,
      page: composer(first),
      sends: "Send",
    },
  ],
  ["a reply on an answered question", reply],
  [
    "a reply on an answered question in the Inbox",
    { ...reply, page: <InboxWrites>{reply.page}</InboxWrites> },
  ],
  ["a question back", questionBack],
  [
    "a question back in the Inbox",
    { ...questionBack, page: <InboxWrites>{questionBack.page}</InboxWrites> },
  ],
  [
    "a decision's change from the issue page",
    {
      body: change,
      field: /^Your change/,
      opens: "Change",
      page: <DecisionActions document={spec} isClosed={false} nodeReference={decision.ref} />,
      sends: "Send change",
    },
  ],
  [
    "a decision's change from its card",
    {
      body: change,
      field: /^Your change/,
      opens: "Change",
      page: (
        <DecisionCard
          isClosed={false}
          issueKey="CORE-1"
          item={{
            blockId: "p-plan",
            decision,
            documentId: spec.id,
            id: "decision-1",
            kind: "decision",
          }}
          onSelect={() => {}}
          selected={false}
          statementExcerpt={() => ({})}
        />
      ),
      sends: "Send change",
    },
  ],
];

function signedIn(): DispatchQueryClient {
  const client = new DispatchQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["decisions", "CORE-1"], decisions);
  return client;
}

test.each(COMMENT_POSTS)("%s that got no answer goes out again after a reload, as the same request under its key", async (_name, {
  body,
  field,
  opens,
  page,
  sends,
}) => {
  const posts: { body: unknown; key: string | null; path: string }[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(((
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const path = String(input);
    if (init?.method === "POST") {
      posts.push({
        body: JSON.parse(String(init.body)),
        key: new Headers(init.headers).get("Idempotency-Key"),
        path,
      });
    } else if (path === `/api/v1/artifacts/${spec.id}/text`) {
      const text: ArtifactText = {
        markdown: DECISION_TEXT,
        markdown_tree: displayTree(DECISION_TEXT),
        token: "token",
        unsettled: false,
        version: 1,
      };
      return Promise.resolve(Response.json(text));
    }
    return new Promise<Response>(() => {});
  }) as typeof globalThis.fetch);
  const before = signedIn();
  const after = signedIn();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={before}>{page}</QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const user = userOnFakeClock();
    if (opens !== undefined) await user.click(screen.getByRole("button", { name: opens }));
    await user.click(screen.getByLabelText(field));
    await user.paste(WORDS);
    await user.click(screen.getByRole("button", { name: sends }));
    await tick(1_000, 100);
    const pressed = [...posts];
    expect(pressed).toEqual([
      { body, key: expect.any(String), path: "/api/v2/issues/CORE-1/comments" },
    ]);

    reloadKeepingWrites(() => {
      view.unmount();
      before.clear();
    });
    writesOf(after).resume("alice");
    await tick(1_000, 100);
    expect(posts.slice(pressed.length)).toEqual(pressed);
  } finally {
    view.unmount();
    before.clear();
    after.clear();
    fetch.mockRestore();
  }
});
