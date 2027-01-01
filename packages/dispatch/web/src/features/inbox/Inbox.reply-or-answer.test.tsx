import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { AnswerAskInput, Ask, Comment, CreateCommentInput, InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import { inboxIssue, mockIssueReads, renderInbox, setInboxViewport } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const OSSV_WORDS = [
  "> Then the provider has a request that is not in the log.",
  "",
  "yeah, but so what? Nobody receives the reply.",
  "",
  "> - An attacker can use this only if he can stop the gateway immediately after his request.",
  "",
  "Explain",
].join("\n");

const OPTIONS = [
  { label: "Add a setting, off by default" },
  { label: "Log first for all customers" },
  { label: "Keep the order" },
];

interface Sent {
  readonly answers: AnswerAskInput[];
  readonly replies: CreateCommentInput[];
}

function reply(input: CreateCommentInput): Comment {
  return {
    anchor: null,
    ask_id: input.ask_id ?? null,
    author: { id: "alice", kind: "user" },
    body: input.body ?? "",
    created_at: "2026-09-11T02:00:00Z",
    edited_at: null,
    id: "reply-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: "agent",
    ...commentDeliveryFields(),
  };
}

async function inReadingPane(
  row: InboxRow,
  run: (pane: HTMLElement, user: UserEvent, sent: Sent) => Promise<void>
): Promise<Sent> {
  const restoreWidth = setInboxViewport({ width: 1440 });
  const sent: Sent = { answers: [], replies: [] };
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([row]),
    mockAskReads([row]),
    mockIssueReads(),
    answerIssueComments().mockImplementation(async (_key, input) => {
      sent.replies.push(input);
      return reply(input);
    }),
    answerAskAnswers().mockImplementation(async (_id, input) => {
      sent.answers.push(input);
      return {
        ...row,
        answer: {
          at: "2026-09-11T02:00:00Z",
          selected: input.selected,
          text: input.text ?? null,
          user: "alice",
        },
        state: "answered",
      } as Ask;
    }),
  ];
  const { unmount } = renderInbox(`/?group=none&item=${row.id}`);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await within(pane).findByTestId(`ask-${row.id}`);
    await run(pane, userEvent.setup(), sent);
  } finally {
    unmount();
    restoreWidth();
    for (const mock of mocks) mock.mockRestore();
  }
  return sent;
}

function box(pane: HTMLElement): HTMLTextAreaElement {
  const field = pane.querySelector<HTMLTextAreaElement>("textarea[data-ask-answer]");
  if (field === null) throw new Error("no answer box in the pane");
  return field;
}

async function writeWords(user: UserEvent, pane: HTMLElement, words: string): Promise<void> {
  await user.click(box(pane));
  await user.paste(words);
}

async function oneWrite(sent: Sent): Promise<void> {
  await waitFor(() => expect(sent.answers.length + sent.replies.length).toBe(1));
}

const oneChoice = () =>
  inboxIssue("ask-a", "CORE-1", "Must a request be in the log first?", { options: OPTIONS });

test("OSSV-472: with Other picked on a one-choice ask, quoted words sent with Ctrl+Enter go as a reply and record no answer", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user, sent) => {
    await user.click(within(pane).getByRole("radio", { name: "Other" }));
    await writeWords(user, pane, OSSV_WORDS);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await oneWrite(sent);
  });
  expect(sent.answers).toEqual([]);
  expect(sent.replies).toHaveLength(1);
  expect(sent.replies[0]).toMatchObject({ ask_id: "ask-a", body: OSSV_WORDS });
});

test("OSSV-472: with Other picked, Reply shows beside Answer and posts the words as a reply", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user, sent) => {
    await user.click(within(pane).getByRole("radio", { name: "Other" }));
    await writeWords(user, pane, OSSV_WORDS);
    expect(within(pane).getByRole("button", { name: "Answer" })).toBeTruthy();
    await user.click(within(pane).getByRole("button", { name: "Reply" }));
    await oneWrite(sent);
  });
  expect(sent.answers).toEqual([]);
  expect(sent.replies[0]).toMatchObject({ ask_id: "ask-a", body: OSSV_WORDS });
});

test("the box is named for both uses: Reply or answer", async () => {
  await inReadingPane(oneChoice(), async (pane) => {
    expect(within(pane).getByRole("textbox", { name: "Reply or answer" })).toBe(box(pane));
  });
});

test("with Other picked, pressing Answer records the words as the answer", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user, sent) => {
    await user.click(within(pane).getByRole("radio", { name: "Other" }));
    await writeWords(user, pane, "Log it after the provider call.");
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await oneWrite(sent);
  });
  expect(sent.replies).toEqual([]);
  expect(sent.answers[0]).toMatchObject({ selected: [], text: "Log it after the provider call." });
});

test("on a free-text ask, Ctrl+Enter posts a reply", async () => {
  const sent = await inReadingPane(
    inboxIssue("ask-a", "CORE-1", "When do we ship?"),
    async (pane, user, sent) => {
      await writeWords(user, pane, "After the freeze.");
      await user.keyboard("{Control>}{Enter}{/Control}");
      await oneWrite(sent);
    }
  );
  expect(sent.answers).toEqual([]);
  expect(sent.replies[0]).toMatchObject({ ask_id: "ask-a", body: "After the freeze." });
});

test("on a free-text ask, Reply shows beside Answer, and Answer records the answer", async () => {
  const sent = await inReadingPane(
    inboxIssue("ask-a", "CORE-1", "When do we ship?"),
    async (pane, user, sent) => {
      await writeWords(user, pane, "After the freeze.");
      expect(within(pane).getByRole("button", { name: "Reply" })).toBeTruthy();
      await user.click(within(pane).getByRole("button", { name: "Answer" }));
      await oneWrite(sent);
    }
  );
  expect(sent.replies).toEqual([]);
  expect(sent.answers[0]).toMatchObject({ selected: [], text: "After the freeze." });
});

test("with an option picked, Ctrl+Enter posts the words as a reply and keeps the pick", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user, sent) => {
    const keep = within(pane).getByRole("radio", { name: /Keep the order/ });
    await user.click(keep);
    await writeWords(user, pane, "What does the setting cost?");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await oneWrite(sent);
    expect(keep).toBeChecked();
  });
  expect(sent.answers).toEqual([]);
  expect(sent.replies[0]).toMatchObject({ ask_id: "ask-a", body: "What does the setting cost?" });
});

test("with an option picked, Ctrl+Shift+Enter sends the pick and the words as the answer", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user, sent) => {
    await user.click(within(pane).getByRole("radio", { name: /Keep the order/ }));
    await writeWords(user, pane, "It is fast enough.");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await oneWrite(sent);
  });
  expect(sent.replies).toEqual([]);
  expect(sent.answers[0]).toMatchObject({
    selected: ["Keep the order"],
    text: "It is fast enough.",
  });
});

test("with no option picked, Answer says to pick one and sends nothing", async () => {
  const sent = await inReadingPane(oneChoice(), async (pane, user) => {
    await writeWords(user, pane, "Not sure yet.");
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    expect(await within(pane).findByText("Pick an option first.")).toBeTruthy();
  });
  expect(sent.answers).toEqual([]);
  expect(sent.replies).toEqual([]);
});
