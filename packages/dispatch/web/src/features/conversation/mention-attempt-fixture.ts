import type { CommentDelivery, DispatchEvent } from "@legion/contracts";

export const MARLIN = { session: "marlin-session", title: "Marlin" } as const;

export const MARLIN_TARGET = `session:${MARLIN.session}`;

export const GATE_REFUSAL = "refused by the test's gate";

export function mentionAttempt(
  comment: string,
  overrides: Partial<CommentDelivery> = {}
): CommentDelivery {
  const made = Date.now() - 5 * 60_000;
  return {
    attempt: 1,
    comment_id: comment,
    created_at: new Date(made).toISOString(),
    delivery: "steer",
    duplicate: false,
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: MARLIN.session,
    state: "sent",
    target: MARLIN_TARGET,
    ...overrides,
  };
}

export function refusedMention(
  comment: string,
  overrides: Partial<CommentDelivery> = {}
): CommentDelivery {
  const made = Date.now() - 5 * 60_000;
  return mentionAttempt(comment, {
    error: GATE_REFUSAL,
    first_tried_at: new Date(made + 1_000).toISOString(),
    state: "failed",
    stopped_at: new Date(made + 20_000).toISOString(),
    ...overrides,
  });
}

export const MARLIN_MENTION = `[@${MARLIN.title}](dispatch://agent/${MARLIN.session})`;

let lastDelivery = 0;

export function deliveryEvent(attempt: CommentDelivery, ask: string | null = null): DispatchEvent {
  lastDelivery += 1;
  const {
    attempt: number,
    comment_id,
    delivery,
    error,
    reply_id,
    session_id,
    state,
    target,
  } = attempt;
  return {
    actor: { id: "dispatch", kind: "session" },
    artifact_id: null,
    created_at: new Date().toISOString(),
    id: lastDelivery,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      ask_id: ask,
      attempt: number,
      comment_id,
      delivery,
      reply_id,
      session_id,
      state,
      target,
      ...(error === null ? {} : { error }),
    },
    project: "CORE",
    seq: lastDelivery,
    type: "comment.delivery",
  } as unknown as DispatchEvent;
}
