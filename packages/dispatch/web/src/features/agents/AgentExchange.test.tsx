import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Message, MessageRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { agentRow } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { quotableSelection, quoteSelection } from "../threads/quote-reply";
import { type AgentQuoteReply, AgentTargetedMessage } from "./AgentExchange";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  cleanup();
});

const deleted = {
  body: "",
  deleted_at: "2026-09-14T02:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
} as const;

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-09-14T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner-session",
    ...overrides,
  };
}

function exchange(asked: Partial<Message> = {}, answered: Partial<Message> = {}): MessageRead {
  return {
    message: message("message-1", "Can **this** ship?", asked),
    replies: [
      message("reply-1", "Yes, `it` can.", {
        author: { id: "planner-session", kind: "session" },
        in_reply_to: "message-1",
        ...answered,
      }),
    ],
  };
}

function drawExchange(read: MessageRead, onQuoteReply: AgentQuoteReply | undefined): HTMLElement {
  const agent = plannerAgent();
  spyOn(api, "listAgents").mockResolvedValue([agent]);
  return render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <AgentTargetedMessage
          agent={agent}
          document={undefined}
          holdThroughRead={() => Promise.resolve()}
          liveAgents={[agent]}
          onQuoteReply={onQuoteReply}
          onReply={() => {}}
          read={agentRow(read)}
          replyDisabled={false}
        />
      </QueryClientProvider>
    </MemoryRouter>
  ).container;
}

async function selectParagraph(page: HTMLElement, opening: string): Promise<void> {
  const paragraph = await waitFor(() => {
    const found = [...page.querySelectorAll("p, [data-post-deleted]")].find((item) =>
      item.textContent?.startsWith(opening)
    );
    if (found === undefined) throw new Error(`no paragraph opens with "${opening}"`);
    return found;
  });
  const range = document.createRange();
  range.selectNodeContents(paragraph);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

test("the selected words of a message and of its reply each answer their own post", async () => {
  const quoted: { answers: string; blocks: readonly string[] }[] = [];
  const page = drawExchange(exchange(), (reply, blocks) =>
    quoted.push({ answers: reply.target.id, blocks })
  );

  await selectParagraph(page, "Can this ship?");
  expect(quoteSelection()).toBe(true);
  await selectParagraph(page, "Yes, it can.");
  expect(quoteSelection()).toBe(true);
  expect(quoted).toEqual([
    { answers: "message-1", blocks: ["Can **this** ship?"] },
    { answers: "reply-1", blocks: ["Yes, `it` can."] },
  ]);
});

test("a deleted message offers no words to quote, and its standing reply does", async () => {
  const page = drawExchange(exchange(deleted), () => {});
  await selectParagraph(page, "Deleted by");
  expect(quotableSelection()).toBeNull();
  await selectParagraph(page, "Yes, it can.");
  expect(quotableSelection()?.blocks).toEqual(["Yes, `it` can."]);
});

test("a deleted reply offers no words to quote, and the message it answers does", async () => {
  const page = drawExchange(exchange({}, deleted), () => {});
  await selectParagraph(page, "Deleted by");
  expect(quotableSelection()).toBeNull();
  await selectParagraph(page, "Can this ship?");
  expect(quotableSelection()?.blocks).toEqual(["Can **this** ship?"]);
});

test("a row that takes no message offers no words to quote", async () => {
  const page = drawExchange(exchange(), undefined);
  await selectParagraph(page, "Can this ship?");
  expect(quotableSelection()).toBeNull();
  await selectParagraph(page, "Yes, it can.");
  expect(quotableSelection()).toBeNull();
});
