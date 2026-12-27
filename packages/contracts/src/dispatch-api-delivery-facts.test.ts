import { expect, test } from "bun:test";

import { CommentDeliverySchema, WrittenCommentDeliverySchema } from "./dispatch-api-comments";
import { MessageDeliverySchema, WrittenMessageEventPayloadSchema } from "./dispatch-api-messages";

test("comment deliveries accept error_session_id and shown_as_comment and still read older rows", () => {
  const base = {
    comment_id: "11111111-1111-4111-8111-111111111111",
    target: "session:s1",
    attempt: 1,
    delivery: "btw",
    session_id: "s1",
    envelope_id: "env-1",
    duplicate: false,
    state: "sent",
    error: null,
    resolve_error: null,
    reply_id: null,
    created_at: "2026-12-27T00:00:00Z",
  } as const;

  for (const extra of [
    {},
    { error_session_id: null, shown_as_comment: false },
    { error_session_id: "s1", shown_as_comment: true },
  ]) {
    const shape = { ...base, ...extra };
    expect(WrittenCommentDeliverySchema.parse(shape)).toEqual(shape);
    expect(CommentDeliverySchema.parse(shape)).toEqual(shape);
  }

  expect(WrittenCommentDeliverySchema.safeParse({ ...base, error_session_id: 1 }).success).toBe(
    false
  );
  expect(
    WrittenCommentDeliverySchema.safeParse({ ...base, shown_as_comment: "yes" }).success
  ).toBe(false);
  expect(WrittenCommentDeliverySchema.safeParse({ ...base, unknown_field: true }).success).toBe(
    false
  );
});

test("message deliveries accept error_session_id and shown_as_comment and still read older rows", () => {
  const id = "22222222-2222-4222-8222-222222222222";
  const base = {
    message_id: id,
    attempt: 1,
    delivery: "btw",
    session_id: "s1",
    envelope_id: "env-1",
    duplicate: false,
    state: "sent",
    error: null,
    reply_id: null,
    created_at: "2026-12-27T00:00:00Z",
  } as const;

  for (const extra of [
    {},
    { error_session_id: null, shown_as_comment: false },
    { error_session_id: "s1", shown_as_comment: true },
  ]) {
    const shape = { ...base, ...extra };
    expect(MessageDeliverySchema.parse(shape)).toEqual(shape);
    expect(
      WrittenMessageEventPayloadSchema.parse({
        id,
        issue_key: "DSP-1",
        author: { kind: "user", id: "alice" },
        target: "session:s1",
        in_reply_to: null,
        deliveries: [shape],
        created_at: base.created_at,
      }).deliveries
    ).toEqual([shape]);
  }

  expect(MessageDeliverySchema.safeParse({ ...base, error_session_id: false }).success).toBe(false);
  expect(MessageDeliverySchema.safeParse({ ...base, shown_as_comment: 1 }).success).toBe(false);
});
