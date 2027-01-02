import { afterEach, expect, test } from "bun:test";
import type { CommentDelivery, MessageDelivery } from "@legion/contracts";
import { cleanup, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { AgentParts } from "../refs/AgentName";
import { StoredReplies, useUnsentReply } from "./reply-delivery";

afterEach(cleanup);

const TARGET = "role:implementer";

function attempt(fields: Partial<CommentDelivery> = {}): CommentDelivery {
  return {
    attempt: 1,
    comment_id: "reply-1",
    created_at: "2026-10-12T01:00:00Z",
    delivery: "steer",
    duplicate: false,
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: "",
    state: "sent",
    target: TARGET,
    ...fields,
  };
}

function reply(...attempts: Partial<CommentDelivery>[]) {
  return { deliveries: attempts.map(attempt), id: "reply-1" };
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

test("a reply to several agents reads as the newest attempt at each that is not sent, and names the agent of a failed one", () => {
  const failed = { error: "no holder for role", state: "failed" } as const;
  const other = "role:planner";
  expect(wordsOf(reply(failed, { target: other }))).toBe(`${TARGET}: Failed: no holder for role`);
  expect(wordsOf(reply(failed, { state: "pending", target: other }))).toBe(
    `${TARGET}: Failed: no holder for role · Sending to ${other} (Send)`
  );
  expect(wordsOf(reply(failed, { target: other }, { attempt: 2 }))).toBe("sent");
});

test("the thread's stored reply goes before the answer the send got", () => {
  expect(wordsOf(reply({ state: "pending" }), [reply({})])).toBe("sent");
  expect(wordsOf(reply({}), [reply({ error: "listener closed", state: "failed" })])).toBe(
    "Failed: listener closed"
  );
});

test.each([
  ["sent", {}, "sent"],
  ["failed", { error: "no holder for role", state: "failed" }, "Failed: no holder for role"],
  ["on its way", { state: "pending" }, `Sending to ${TARGET} (Send)`],
] as const)(
  "the message route's answer, which names the agent on the post alone, reads as %s",
  (_, fields, words) => {
    const { comment_id: messageId, target, ...sent } = attempt(fields);
    const delivery: MessageDelivery = {
      ...sent,
      accepted_as: sent.accepted_as ?? null,
      accepted_at: sent.accepted_at ?? null,
      message_id: messageId,
      requested_by: sent.requested_by ?? null,
      session_id: sent.session_id ?? "",
    };
    expect(wordsOf({ deliveries: [delivery], id: messageId, in_reply_to: "old-1", target })).toBe(
      words
    );
  }
);

test("a comment that goes to no agent and an answer Dispatch gave no body for name no attempt", () => {
  expect(wordsOf(reply())).toBe("sent");
  expect(wordsOf(null)).toBe("sent");
});
