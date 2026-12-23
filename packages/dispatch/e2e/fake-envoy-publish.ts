import { type ExpectsReply, ROLE_TOPIC_PREFIX } from "@legion/contracts";

export interface PublishedMessage {
  readonly topic: string;
  readonly source: string;
  readonly source_session?: string;
  readonly message: string;
  readonly payload: string;
  readonly idempotency_key: string;
  readonly urgency?: string;
  readonly expects_reply?: ExpectsReply;
  readonly keep?: boolean;
  readonly dispatch_post?: DispatchPost;
}

interface DispatchPost {
  readonly kind?: string;
  readonly id?: string;
}

interface AnsweredHolder {
  readonly session_id: string;
  readonly state: string;
  readonly last_seen?: number;
}

const DISPATCH_POST_FIELD = "dispatch_post";

const CANONICAL_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const NO_SOURCE_SESSION_NOT_KEPT =
  "; nothing was kept, because the publish names no source_session: " +
  "a kept copy that no session took within its hour would expire with no notice to its sender";

const ROLE_KEEP_WINDOW_MS = 3_600_000;

export function dispatchPostRefusal(published: PublishedMessage): Response | undefined {
  const post = published.dispatch_post;
  if (post === undefined) return undefined;
  let message: string;
  if (!published.topic.startsWith(ROLE_TOPIC_PREFIX)) {
    message = `${DISPATCH_POST_FIELD} is taken only on a publish to a role's topic (${ROLE_TOPIC_PREFIX}<role>)`;
  } else if (published.source !== "dispatch") {
    message = `${DISPATCH_POST_FIELD} is taken only on a publish whose source is dispatch`;
  } else if (published.source_session) {
    message = `${DISPATCH_POST_FIELD} is taken only on a publish that names no source_session`;
  } else if (
    (post.kind !== "comment" && post.kind !== "message") ||
    !CANONICAL_UUID.test(post.id ?? "")
  ) {
    message = `${DISPATCH_POST_FIELD} names no Dispatch post: its kind must be comment or message and its id a UUID in lower case, not kind ${JSON.stringify(post.kind ?? "")} and id ${JSON.stringify(post.id ?? "")}`;
  } else {
    return undefined;
  }
  return Response.json({ error: message, expected: [DISPATCH_POST_FIELD] }, { status: 400 });
}

export function roleHolderRefusal(
  role: string,
  holder: AnsweredHolder | undefined,
  { answering = false, suffix = "" }: { answering?: boolean; suffix?: string } = {}
): Response {
  const answers = answering ? { answering: true } : {};
  if (holder === undefined) {
    return Response.json(
      {
        ...answers,
        claim_revision: 0,
        error: `no holder for role ${role}${suffix}`,
        reason: "unclaimed",
      },
      { status: 404 }
    );
  }
  return Response.json(
    {
      ...answers,
      claim_released: false,
      error: `role ${role} holder ${holder.session_id} lapsed; claim retained (last seen ${holder.last_seen})${suffix}`,
      holder: holder.session_id,
      holder_state: holder.state,
      last_seen: holder.last_seen,
      reason: "holder_lapsed",
    },
    { status: 404 }
  );
}

export function noSourceSessionRefusal(role: string, holder: AnsweredHolder | undefined): Response {
  return roleHolderRefusal(role, holder, { suffix: NO_SOURCE_SESSION_NOT_KEPT });
}

export function keptAnswer(
  published: PublishedMessage,
  eventID: string,
  holder: AnsweredHolder | undefined
): Response {
  return Response.json(
    {
      event_id: eventID,
      kept: true,
      kept_reason: holder === undefined ? "unclaimed" : "holder_lapsed",
      kept_until: Date.now() + ROLE_KEEP_WINDOW_MS,
      topic: published.topic,
      ...(holder === undefined ? {} : { holder: holder.session_id, holder_state: holder.state }),
    },
    { status: 202 }
  );
}
