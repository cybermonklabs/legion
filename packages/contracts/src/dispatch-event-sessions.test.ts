import { expect, test } from "bun:test";
import {
  CommentDeliveryEventPayloadSchema,
  CommentEventPayloadSchema,
  type DispatchEvent,
  MessageAcceptedEventPayloadSchema,
  MessageDeliverySchema,
  MessageWithdrawnEventPayloadSchema,
  SubscriptionRemovedEventPayloadSchema,
  WrittenMessageDeliveryEventPayloadSchema,
} from "./dispatch-api";

/**
 * Each path in T to text whose member names a session. The walk stops at an actor, the one shape with
 * both `act` and `kind`, because Dispatch replaces a hidden session actor whole wherever it stands.
 */
type SessionPath<T, Named extends boolean = false> = T extends string
  ? Named extends true
    ? ""
    : never
  : "act" | "kind" extends keyof T
    ? never
    : T extends readonly (infer Item)[]
      ? `[]${SessionPath<Item, Named>}`
      : T extends object
        ? {
            [Key in keyof T & string]: `.${Key}${SessionPath<
              T[Key],
              Key extends `${string}session${string}` ? true : false
            >}`;
          }[keyof T & string]
        : never;

type WithoutDot<Path> = Path extends `.${infer Rest}` ? Rest : never;

type EventSessionPath<Event> = Event extends {
  readonly type: infer Kind extends string;
  readonly payload: infer Payload;
}
  ? `${Kind} ${WithoutDot<SessionPath<Payload>>}`
  : never;

function each<const Kinds extends readonly string[], const Paths extends readonly string[]>(
  kinds: Kinds,
  ...paths: Paths
) {
  return kinds.flatMap((kind) =>
    paths.map((path) => `${kind} ${path}` as `${Kinds[number]} ${Paths[number]}`)
  );
}

const COMMENT_KINDS = [
  "comment.created",
  "comment.answered",
  "comment.edited",
  "comment.deleted",
  "comment.resolved",
  "comment.reopened",
  "comment.anchor_refreshed",
  "suggestion.accepted",
  "suggestion.rejected",
] as const;

// The sessions a post went to and those whose subscription ended. A reader who may not see one gets
// the shape of an event that names none (eventRecipients in Dispatch, keepOwnDelivery in the listener).
const RECEIVING = [
  ...each(
    ["message.delivery", "comment.delivery", "message.accepted", "message.withdrawn"],
    "session_id"
  ),
  ...each(["subscription.remove_requested", "subscription.removed"], "session_id"),
  ...each(COMMENT_KINDS, "deliveries[].session_id", "mentions[].session_id"),
  ...each(
    ["message.created", "message.answered", "message.edited", "message.deleted"],
    "deliveries[].session_id"
  ),
];

// The followers of an ask or a thread, projected by the rule for followers.
const FOLLOWING = [
  ...each(
    ["ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed"],
    "session_id"
  ),
  ...each(COMMENT_KINDS, "ask_sessions[]"),
];

// The sessions that acted: a controller change asks who sees each, a step leaves with its hidden issue,
// a mark reaches its own person alone, and the session a person answered through stays with that person.
const ACTING = [
  ...each(["project.controller_changed"], "session", "previous_session"),
  ...each(["step.recorded"], "session"),
  ...each(["user_agent_state.updated"], "session_id"),
  ...each(
    [
      "ask.opened",
      "ask.answered",
      "ask.edited",
      "ask.resolved",
      "ask.handed_back",
      "ask.asked_of",
      "ask.anchor_refreshed",
    ],
    "answer.act.session"
  ),
  ...each(["ask.answered"], "previous_answer.act.session"),
];

// INFRA-10019 takes hidden sessions out of holders and previous_holders on the event and REST reads
// (waits for INFRA-10019's packet).
const WAITS_FOR_INFRA_10019 = each(
  ["issue.role_holders_changed"],
  "holders[].session",
  "previous_holders[].session"
);

// No rule hides these: whoever reads the file reads them in its REST answer too.
const WITH_THE_ROW = each(
  ["artifact.created", "artifact.renamed", "artifact.removed", "artifact.restored"],
  "artifact.session_id"
);

// The published Project type is that of a write's answer, whose recipients no event is written with.
const IN_ANSWERS_ALONE = each(
  ["project.created", "project.updated"],
  "write_recipients.items[].session_id",
  "write_recipients.items[].attempts[].session_id"
);

const LISTED = [
  ...RECEIVING,
  ...FOLLOWING,
  ...ACTING,
  ...WAITS_FOR_INFRA_10019,
  ...WITH_THE_ROW,
  ...IN_ANSWERS_ALONE,
];
type Published = EventSessionPath<DispatchEvent>;
type Listed = (typeof LISTED)[number];

// The type check names each path that is published and on no list, or listed and no longer published.
const unlisted: Record<Exclude<Published, Listed>, never> = {};
const unpublished: Record<Exclude<Listed, Published>, never> = {};

test("each session that an event names is on exactly one list", () => {
  expect(Object.keys({ ...unlisted, ...unpublished })).toEqual([]);
  expect(LISTED.filter((path, index) => LISTED.indexOf(path) !== index)).toEqual([]);
});

const failure = "the delivery failed";
const attempt = { target: "role:reviewer", attempt: 1, delivery: "btw", state: "failed" };
const created = { duplicate: false, reply_id: null, created_at: "2026-12-27T10:00:00Z" };

test.each([
  [
    "message.delivery",
    WrittenMessageDeliveryEventPayloadSchema,
    { ...attempt, message_id: "m1", session_id: "", title: "", error: failure },
  ],
  [
    "comment.delivery",
    CommentDeliveryEventPayloadSchema,
    { ...attempt, comment_id: "c1", ask_id: null, session_id: null, error: failure, reply_id: null },
  ],
  [
    "message.accepted",
    MessageAcceptedEventPayloadSchema,
    { message_id: "m1", attempt: 1, session_id: "", accepted_as: "user_turn", target: "" },
  ],
  [
    "message.withdrawn",
    MessageWithdrawnEventPayloadSchema,
    { message_id: "m1", attempt: 1, session_id: "", target: "", turn_id: "turn-1" },
  ],
  [
    "a comment's deliveries and mentions",
    CommentEventPayloadSchema,
    {
      id: "c1",
      body: "Readable",
      mentions: [{ target: "role:reviewer", delivery: "btw", session_id: null }],
      deliveries: [
        {
          ...attempt,
          ...created,
          comment_id: "c1",
          session_id: null,
          envelope_id: null,
          error: failure,
          resolve_error: failure,
        },
      ],
    },
  ],
  [
    "a message's delivery",
    MessageDeliverySchema,
    {
      ...created,
      message_id: "m1",
      attempt: 1,
      delivery: "btw",
      state: "failed",
      session_id: "",
      envelope_id: null,
      error: failure,
    },
  ],
  [
    "subscription.removed",
    SubscriptionRemovedEventPayloadSchema,
    { by: { kind: "system", id: "dispatch" }, topics: [], request_event_id: 1 },
  ],
])("%s without its session still parses", (_name, schema, payload) => {
  expect<unknown>(schema.parse(payload)).toEqual(payload);
});
