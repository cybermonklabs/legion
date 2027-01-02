import { afterEach, expect, test } from "bun:test";
import { cleanup, render } from "@testing-library/react";
import type { ReactNode } from "react";

import type { MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { AgentParts } from "../refs/AgentName";
import { StoredReplies, useUnsentReply } from "./reply-delivery";

afterEach(cleanup);

const TARGET = "role:implementer";

function reply(fields: Partial<MessageDelivery>) {
  const attempt: MessageDelivery = {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: "2026-10-12T01:00:00Z",
    delivery: "steer",
    envelope_id: null,
    error: null,
    message_id: "reply-1",
    reply_id: null,
    session_id: "",
    state: "sent",
    ...fields,
  };
  return { deliveries: [attempt], id: "reply-1", in_reply_to: "message-1", target: TARGET };
}

function Words({ answer }: { answer: unknown }): ReactNode {
  const unsent = useUnsentReply(answer);
  return unsent === undefined ? "sent" : <AgentParts parts={unsent} />;
}

function wordsOf(answer: unknown, stored: ReturnType<typeof reply>[] = []): string | null {
  const view = render(
    <StoredReplies value={stored}>
      <Words answer={answer} />
    </StoredReplies>
  );
  const words = view.container.textContent;
  view.unmount();
  return words;
}

test.each([
  ["sent", {}, "sent"],
  ["taken as a turn", { accepted_as: "user_turn" }, "sent"],
  ["on its way", { state: "pending" }, `Sending to ${TARGET} (Send)`],
  [
    "kept for a role nobody holds by the listener",
    { deferred_by: "listener", state: "queued" },
    `Queued for ${TARGET}. No live session is its holder. The listener defers the message for its next holder, for one hour.`,
  ],
  [
    "kept for a role nobody holds by the role service",
    { deferred_by: "role_service", state: "queued" },
    `Queued for ${TARGET}. No live session is its holder. The role service defers the message for its next holder, for 72 hours.`,
  ],
  [
    "kept for a role nobody holds by a path that is not recorded",
    { state: "queued" },
    `Queued for ${TARGET}. No live session is its holder. The listener defers the message for its next holder.`,
  ],
  ["failed", { error: "no holder for role", state: "failed" }, "Failed: no holder for role"],
  [
    "withdrawn",
    { withdrawn_at: "2026-10-12T01:00:05Z" },
    "A stop withdrew this message before it ran.",
  ],
] as const)(
  "a reply to an agent whose attempt is %s reads as its stored state",
  (_, fields, words) => {
    expect(wordsOf(reply(fields))).toBe(words);
  }
);

test("the thread's stored reply goes before the answer the send got", () => {
  expect(wordsOf(reply({ state: "pending" }), [reply({})])).toBe("sent");
  expect(wordsOf(reply({}), [reply({ error: "listener closed", state: "failed" })])).toBe(
    "Failed: listener closed"
  );
});

test("a comment and an answer Dispatch gave no body for name no attempt", () => {
  expect(wordsOf({ deliveries: [], id: "comment-1", mentions: [] })).toBe("sent");
  expect(wordsOf(null)).toBe("sent");
});
