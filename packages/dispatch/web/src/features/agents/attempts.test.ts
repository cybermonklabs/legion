import { expect, test } from "bun:test";

import type { CommentDelivery } from "../../api/types";
import { withdrawnFromSession } from "./attempts";

const SESSION = "planner";

function attempt(overrides: Partial<CommentDelivery>): CommentDelivery {
  return {
    attempt: 1,
    comment_id: "post",
    created_at: "2026-10-12T01:00:00Z",
    delivery: "steer",
    duplicate: false,
    envelope_id: "envelope",
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: SESSION,
    state: "sent",
    target: `session:${SESSION}`,
    ...overrides,
  };
}

test("a post is withdrawn when the newest attempt that reached the session is, in whatever order the recipients are listed", () => {
  const first = attempt({});
  const stopped = attempt({
    created_at: "2026-10-12T01:05:00Z",
    target: "role:planner",
    withdrawn_at: "2026-10-12T01:06:00Z",
  });
  expect(withdrawnFromSession([stopped, first], SESSION)).toBe(true);

  const sentAgain = attempt({ attempt: 2, created_at: "2026-10-12T01:10:00Z" });
  expect(withdrawnFromSession([stopped, first, sentAgain], SESSION)).toBe(false);
  expect(withdrawnFromSession([stopped], "another session")).toBe(false);
});
