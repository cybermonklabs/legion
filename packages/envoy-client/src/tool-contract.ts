import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  EnvelopeSchema,
  EXPECTS_REPLY_VALUES,
  type ExpectsReply,
  type SchemaApi,
  type SchemaNode,
  SESSION_LIVE_WINDOW_MS,
  SHORT_TOPIC_NAMESPACES,
  SLACK_POST_TEXT_MAX,
  type ToolArgumentsShape,
  zodSchemaApi,
} from "@legion/contracts";
import { z } from "zod";
import { STORED_TOPIC_KINDS } from "./stream-topics";
import { formatZodIssues, ToolInputError } from "./tool-input-errors";
import {
  type KeyTakenResult,
  type MessageMetadataInput,
  type PublishResult,
  type SendTargetState,
  type SessionInfo,
  type SessionState,
  UNRESPONSIVE_RULE,
} from "./transport";

const SESSION_STATE_GUIDE =
  `By default, a session is \`live\` for ${SESSION_LIVE_WINDOW_MS / 60_000} minutes after \`last_seen\`, its last registration. ` +
  "It is then `unresponsive` through one hour after `last_seen`. " +
  `It is \`gone\` after more than an hour or if it has no registration. ${UNRESPONSIVE_RULE}`;

const DELIVERY_CONTRACT =
  "Ignore repeated deliveries only when they share a known `id`. Use `at` for freshness, not to order deliveries across topics.";

const PUBLISH_COUNTS =
  "`recipients` counts other subscribed sessions, including stopped sessions. " +
  "`recipients_connected` counts recipients with live registrations, not checked connections. Missing counts mean unknown, not zero.";

/**
 * Describe storage and what it means for a subscribed session.
 */
const storedDelivery = (stored: string, kinds: readonly string[]): string =>
  `${stored} (${kinds.join(", ")}). A session subscribed when a message is published can receive it ` +
  "after it returns or restarts. Storage does not confirm that anyone read the message.";

/** What a subscription reaches, in envoy_subscribe's text: every kind of topic the stream stores. */
export const STORED_DELIVERY = storedDelivery(
  "Envoy stores messages on these notification topics",
  STORED_TOPIC_KINDS
);

// The listener's publish route refuses these topics by name (`publishHandler`): the agent topics,
// Dispatch's and GitHub's lanes, which no NATS grant can refuse an HTTP caller of a listener whose
// own user holds one, every Legion wake subject, and the
// listener's own lanes (`bus.ListenerOwnLaneOf`). So the publish tool lists none of them as stored.
const PUBLISH_REFUSED_KINDS: readonly string[] = ["agent", "dispatch", "github"];

/** What a publish reaches, in envoy_publish's text: the topics it refuses, and every other kind
 *  of topic the stream stores. */
export const PUBLISHED_DELIVERY =
  "Use `envoy_send` to message a session directly. " +
  "Envoy refuses publishes under `notifications.agent.`, `notifications.dispatch.`, `notifications.github.` and `notifications.ci.`. " +
  "It also refuses `notifications.legion.wake`, `notifications.legion.<project>.wake` and `notifications.legion.<project>.reports`. " +
  "It refuses the `notifications.envoy.kept.`, `notifications.envoy.resume.` and `notifications.envoy.takeover.` prefixes. " +
  `${storedDelivery(
    "Envoy stores messages on the other topics it captures",
    STORED_TOPIC_KINDS.filter((kind) => !PUBLISH_REFUSED_KINDS.includes(kind))
  )}`;

// A final attempt can fail before sending even if an earlier attempt went out.
export const NOT_SENT_GUIDE =
  "Retry later if the error says the message was not sent and does not report an uncertain earlier attempt. " +
  "An earlier attempt can store the message even if the last attempt did not send it.";

const TOPIC_GUIDE =
  "\n\nTopic guide\n" +
  `- Start with \`notifications.\` or a literal namespace (${SHORT_TOPIC_NAMESPACES.join(", ")}). ` +
  "Envoy adds the missing prefix. Use `*` for one token and `>` for one or more trailing tokens. " +
  "Use a literal first token. Patterns that reach private topics you cannot read may stay local without a warning. " +
  "A trailing `>` does not match the base. Envoy adds `<subject>` for a literal `<subject>.>`.\n" +
  "- Team: subscribe to `notifications.team.<name>.>` before the publish. " +
  "Use `agent.<session_id>` only for your own inbox. To receive `notifications.role.<role>` messages, claim the role with `envoy_role_set`.\n" +
  "- GitHub: replace dots with `_` in owner, repository, branch, tag and workflow file names. " +
  "For example, use `github.acme.site_io` for `acme/site.io`.\n" +
  "- Pull request: subscribe to `github.<owner>.<repo>.pr.<n>.>`. " +
  "The base topic carries lifecycle events, such as `opened`, `synchronize`, `closed` and `dequeued`. " +
  "Read `merged`, `merge_commit_sha`, `merged_by` and `head_sha` on `closed`. " +
  "Read `reason` on `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`. " +
  "The other topics end in `.comment`, `.review`, `.mention`, `.checks` or `.merge_state`.\n" +
  "- Checks: wait for `.checks` with the commit's `sha`. For the same `sha`, an event with " +
  '`superseded_settlement: "true"` updates an earlier settlement. ' +
  "Read failing check names and URLs in the event and each latest run in `check_runs`. " +
  "A `skipped` run did not run on that commit. For each `statuses` context, keep the latest `created_at`. " +
  "Keep a context when the next settlement omits it. " +
  "Read `references/check-settlement.md` in the Envoy skill for the check and status fields.\n" +
  "- Merge conflicts: subscribe to the pull request family above. Envoy sends `.merge_state` to your inbox once per conflicting head. " +
  "Read `head_sha` and `base_ref` to identify the conflict.\n" +
  "- Other GitHub topics end in `issue.<n>`, `issue.<n>.comment`, `issue.<n>.mention`, `mention`, " +
  "`push.branch.<name>`, `push.tag.<name>` or `workflow.<file>.<action>`. Pull-request runs normally appear in checks instead. " +
  "`ci-results.yaml` and `ci-results-push.yaml` also get workflow events for pull-request runs. " +
  "If the listener publishes raw CI copies, use `github.<owner>.<repo>.ci.>` or `github.<owner>.<repo>.ci.<event>.<token>`. " +
  "The last token is the action, or the state for a `status` event. A repository-wide wildcard alone does not receive raw CI copies.\n" +
  "- Dispatch: use `dispatch.issue.<PROJECT>.<KEY>.>` for issue events, `dispatch.document.<PROJECT>.<slug>.>` " +
  "for document events and `dispatch.project.<PROJECT>.>` for project events. " +
  "`dispatch.record.<PROJECT>.<KEY>.>` carries `plan.recorded` and `step.recorded`, not issue events. " +
  "Only the Legion controller displays these quiet deliveries. Read `GET /api/v2/issues/<KEY>/steps` for the run state.\n" +
  "- Other topics: `slack.<team>.<channel>.message|mention`, " +
  "`slack.<team>.<channel>.thread.<ts>.message|mention`, `ghostwispr.<session>.<kind>`, " +
  "`whatsapp.<phone>.<jid>.<kind>` and `envoy.exceptions.<original-topic>`. " +
  "Replace the dot in a Slack thread timestamp with `_` in the topic only.";

export type { SchemaApi, ToolArgumentsShape } from "@legion/contracts";

const URGENCY_VALUES = EnvelopeSchema.shape.urgency.unwrap().options as unknown as readonly [
  "low",
  "med",
  "high",
  "blocking",
];

/** What each reply mode asks of the recipient, keyed by every value of EXPECTS_REPLY_VALUES. */
const EXPECTS_REPLY_MEANINGS: Readonly<Record<`${ExpectsReply}`, string>> = {
  false: "no reply wanted",
  optional: "reply if useful, but nothing waits",
  required: "the sender waits for an answer",
};

/** Each value of EXPECTS_REPLY_VALUES as JSON, then its meaning: `false (no reply wanted), ...`. */
const EXPECTS_REPLY_GUIDE = EXPECTS_REPLY_VALUES.map(
  (value) => `${JSON.stringify(value)} (${EXPECTS_REPLY_MEANINGS[`${value}`]})`
).join(", ");

/** Message metadata arguments shared by envoy_send and envoy_publish, built on the host's Zod. */
export function messageMetadataShape<Element extends SchemaNode<Element>>(
  schema: SchemaApi<Element>
): ToolArgumentsShape {
  // Every described Envoy tool field describes last: Oh My Pi's `pi.zod` facade drops a
  // description attached before `.optional()` on an enum or on a field widened to `unknown` (as
  // `expects_reply` is there, `zodSchemaApi`'s `literal`), and a model reading the tool's schema
  // would see no value it may send.
  return {
    in_reply_to: schema.string().optional(),
    supersedes: schema.string().optional(),
    urgency: schema
      .enum(URGENCY_VALUES)
      .optional()
      .describe(
        "How soon the recipient should act: low, med, high or blocking. This does not change delivery order or speed."
      ),
    expects_reply: schema
      .literal(EXPECTS_REPLY_VALUES)
      .optional()
      .describe(`Choose one JSON value: ${EXPECTS_REPLY_GUIDE}.`),
    expires_at: schema.number({ int: true }).optional(),
  };
}

export const MessageMetadataSchema = z.object(
  messageMetadataShape(zodSchemaApi(z)) as z.ZodRawShape
);

export type MessageMetadataArguments = {
  readonly in_reply_to?: string;
  readonly supersedes?: string;
  readonly urgency?: (typeof URGENCY_VALUES)[number];
  readonly expects_reply?: ExpectsReply;
  readonly expires_at?: number;
};

/** Converts validated tool-wire metadata into the Envoy client's camel-case input. */
export function toMessageMetadata(args: MessageMetadataArguments): MessageMetadataInput {
  return {
    ...(args.in_reply_to === undefined ? {} : { inReplyTo: args.in_reply_to }),
    ...(args.supersedes === undefined ? {} : { supersedes: args.supersedes }),
    ...(args.urgency === undefined ? {} : { urgency: args.urgency }),
    ...(args.expects_reply === undefined ? {} : { expectsReply: args.expects_reply }),
    ...(args.expires_at === undefined ? {} : { expiresAt: args.expires_at }),
  };
}

function messageArguments<Element extends SchemaNode<Element>>(
  schema: SchemaApi<Element>
): ToolArgumentsShape {
  return { message: schema.string(), ...messageMetadataShape(schema) };
}

export const EnvoyToolOperation = {
  subscribe: "subscribe",
  unsubscribe: "unsubscribe",
  listInterests: "listInterests",
  inbox: "inbox",
  send: "send",
  publish: "publish",
  setRole: "setRole",
  getRole: "getRole",
  whoami: "whoami",
  listSessions: "listSessions",
  slackPost: "slackPost",
} as const;

export type EnvoyToolOperation = (typeof EnvoyToolOperation)[keyof typeof EnvoyToolOperation];

/**
 * What each operation's arguments parse to. The shapes above validate on the host's Zod and
 * come back untyped, so this is the typed view a host reads after `parse`; keep it in step
 * with the builders.
 */
export interface ToolArgumentsByOperation {
  readonly subscribe: { readonly topics: readonly string[] };
  readonly unsubscribe: { readonly topics?: readonly string[] };
  readonly listInterests: Record<string, never>;
  readonly inbox: Record<string, never>;
  readonly send: MessageMetadataArguments & {
    readonly session_id: string;
    readonly message: string;
    readonly idempotency_key?: string;
  };
  readonly publish: MessageMetadataArguments & { readonly topic: string; readonly message: string };
  readonly setRole: { readonly role: string };
  readonly getRole: { readonly role: string };
  readonly whoami: Record<string, never>;
  readonly listSessions: {
    readonly machine?: string;
    readonly dir?: string;
    readonly title?: string;
  };
  readonly slackPost: {
    readonly channel: string;
    readonly thread_ts?: string;
    readonly text: string;
  };
}

export type ToolSpec = {
  readonly name: string;
  readonly description: string;
  readonly arguments: <Element extends SchemaNode<Element>>(
    schema: SchemaApi<Element>
  ) => ToolArgumentsShape;
  readonly operation: EnvoyToolOperation;
};

export const envoyToolSpecs = [
  {
    name: "envoy_subscribe",
    description:
      "Subscribe this session to Envoy topics. Read warnings and refusals. A registered topic receives nothing until a stream captures it. " +
      "On a returned `registrationError`, the session retries registration for topics it still follows. A project refusal removes only the refused topics. " +
      "If registration throws in an Oh My Pi task subagent, the tool drops its new follows. " +
      "A thrown error does not confirm a follow. " +
      "A local follow is not proof of registration. " +
      `${STORED_DELIVERY} ${DELIVERY_CONTRACT}${TOPIC_GUIDE}`,
    arguments: (schema) => ({
      topics: schema.array(schema.string()).describe("Topic patterns. See the topic guide."),
    }),
    operation: EnvoyToolOperation.subscribe,
  },
  {
    name: "envoy_unsubscribe",
    description:
      "Remove subscriptions from this session. Use the same topic forms as `envoy_subscribe`. " +
      "Omit `topics` to remove all subscriptions you can remove. The result lists subscriptions held by another plugin as `kept`.",
    arguments: (schema) => ({ topics: schema.array(schema.string()).optional() }),
    operation: EnvoyToolOperation.unsubscribe,
  },
  {
    name: "envoy_list",
    description: "List this session's Envoy topic subscriptions and where each came from.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.listInterests,
  },
  {
    name: "envoy_inbox",
    description: "Read up to 50 recent Envoy deliveries for this session, newest first.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.inbox,
  },
  {
    name: "envoy_send",
    description:
      "Send a direct message to one Envoy session. Check `recipient` in the result. " +
      `Envoy queues the message for up to ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours if \`state\` is ` +
      "`stopped` (no receiving connection found) or `no_receiver` (the session advertises no way to receive messages in its conversation). " +
      "Wait for the recipient to accept messages instead of resending or choosing another recipient. " +
      "Do not redirect a stored send just because the recipient is unresponsive. " +
      "A queue result does not justify replacing a session or taking its claims. Check its registry state. " +
      "If `state` is `no_receiver`, the result has no `recipient_state`. " +
      "Otherwise the tool uses `live` if an older listener omits `recipient_state`. " +
      "If the send returns an error that leaves storage uncertain, follow the retry instructions in that error. A key in the error is not always safe to reuse. " +
      `${NOT_SENT_GUIDE} ${SESSION_STATE_GUIDE}`,
    arguments: (schema) => ({
      session_id: schema
        .string()
        .describe(
          "Recipient's Envoy address. Use `session_id` from the delivery's `reply_with` call, or find a session with `envoy_sessions`."
        ),
      ...messageArguments(schema),
      idempotency_key: schema
        .string()
        .optional()
        .describe(
          "Reuse the error's key only if it says it is safe. Retry with the same recipient and message " +
            `within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours. If Envoy cannot recognize a repeat, check with the recipient first. Omit for a new message.`
        ),
    }),
    operation: EnvoyToolOperation.send,
  },
  {
    name: "envoy_publish",
    description:
      "Publish to a full `notifications.` topic. Use `notifications.team.<name>.all` for a team's subscribers. " +
      "Use `notifications.role.<role>` for a role holder.\n" +
      `- Team or other stored topic: reach sessions subscribed when you publish. ${PUBLISH_COUNTS}\n` +
      "- Role: Envoy can store a copy for a live holder without naming that holder to you. " +
      "If the sender holds the role, Envoy skips delivery. If no live holder exists, Envoy can hand the message to Legion instead of keeping it.\n" +
      "- `kept` means Envoy stored the message for the role. The next live holder can receive it before `kept_until`, " +
      "normally one hour after storage. A named sending session can get an expiry notice. " +
      "Without a sending session, Envoy normally refuses to keep it.\n" +
      "- If storage is uncertain, check whether the message arrived before publishing again. " +
      "This includes a result of `Storage and recipient not confirmed`. " +
      "If Envoy confirms nothing was stored or handed off, use another authorized route if needed. " +
      "Each new publish uses a new key. Envoy refuses topics it confirms are uncaptured.\n" +
      `${PUBLISHED_DELIVERY} ${NOT_SENT_GUIDE}\n\n${SESSION_STATE_GUIDE}`,
    arguments: (schema) => ({ topic: schema.string(), ...messageArguments(schema) }),
    operation: EnvoyToolOperation.publish,
  },
  {
    name: "envoy_role_set",
    description:
      "Claim a named role for this session. Envoy routes `notifications.role.<role>` messages to the holder. " +
      "Envoy refuses a role change if another plugin holds subscriptions that depend on the current role.",
    arguments: (schema) => ({ role: schema.string() }),
    operation: EnvoyToolOperation.setRole,
  },
  {
    name: "envoy_role_get",
    description:
      "Find a role's holder. Read `holder_state` and `last_seen` when Envoy returns them. " +
      "A refusal may name a holder that is not live. Envoy can report `unclaimed` if you cannot see the holder. " +
      "A lookup never releases a claim. " +
      SESSION_STATE_GUIDE,
    arguments: (schema) => ({ role: schema.string() }),
    operation: EnvoyToolOperation.getRole,
  },
  {
    name: "envoy_whoami",
    description:
      "Get this session's address, machine and directory. Share a nonempty `session_id` for replies. Task subagents should follow `subagent.note` in the result.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.whoami,
  },
  {
    name: "envoy_sessions",
    description:
      "List live or unresponsive Envoy sessions. Filter by `machine`, `dir` or `title`, or omit the filters. " +
      "The list omits gone sessions. `last_seen` is in Unix milliseconds. " +
      SESSION_STATE_GUIDE,
    arguments: (schema) => ({
      machine: schema.string().optional(),
      dir: schema.string().optional(),
      title: schema.string().optional(),
    }),
    operation: EnvoyToolOperation.listSessions,
  },
  {
    name: "slack_post",
    description:
      "Post as the Legion Slack app. Slack returns the new message's `ts`. " +
      "If Slack returns `not_in_channel`, get the app added to the channel before you retry. " +
      "If Envoy reports a credential refusal, nothing was posted. Read the reason. " +
      "Envoy makes one post attempt. If Slack does not answer, check the channel or thread instead of retrying.",
    arguments: (schema) => ({
      channel: schema
        .string({ min: 1 })
        .describe("Slack channel ID, such as `C0123ABCD`. Use `channel_id` from a mention."),
      thread_ts: schema
        .string({ min: 1 })
        .optional()
        .describe(
          "Reply to the thread's root `ts`. For a mention, use its original `thread_ts` or, if absent, its `ts`. Omit for a new post."
        ),
      text: schema
        .string({ min: 1, max: SLACK_POST_TEXT_MAX })
        .describe(`Message in Slack mrkdwn, up to ${SLACK_POST_TEXT_MAX} characters.`),
    }),
    operation: EnvoyToolOperation.slackPost,
  },
] as const satisfies readonly ToolSpec[];

/**
 * When a stopped session was last seen, from `last_seen` (unix milliseconds), as a UTC instant to
 * the second: `2026-11-02T09:15:00Z`. An instant rather than "4 minutes ago", so the line means
 * the same whenever it is read again, in a transcript a day later included, and a test pins it
 * without a clock.
 */
function lastSeenText(lastSeen: number): string {
  return `${new Date(lastSeen).toISOString().slice(0, 19)}Z`;
}

/**
 * What a send says when the listener already held it under this target and idempotency key: the
 * resend stored nothing, so one copy is there and no second one.
 */
const STORED_ONCE =
  "Envoy stored your first copy with this `idempotency_key`. It did not store another.";

/**
 * The envoy_send confirmation line both hosts show the model.
 *
 * A stopped target has no confirmed receiving connection. Envoy stored the message for the
 * session if it resumes and accepts messages within {@link DELIVERY_DUPLICATE_WINDOW_HOURS} hours.
 * The queued line says `queued`, not `sent`.
 *
 * A `no_receiver` target advertises no conversation delivery mode. The connection probe can time
 * out, so this state does not establish that the session answered. Show the queued result without
 * a registry state.
 *
 * When the result names an unresponsive recipient, show its last registration. Storage is
 * distinct from delivery to the recipient.
 *
 * A `duplicate` answer is a resend of a message the listener already stored under the same
 * idempotency key. It stored nothing this time. A current listener answers the stored copy, whose
 * event id is the first send's, but an older one answers the event id it minted for the resend,
 * which names no stored copy, and the answer does not say which listener wrote it, so the line
 * leaves the id out; the target's state still chooses the verb, because a queued target's one
 * stored copy is waiting rather than delivered.
 *
 * `confirmed` is false only for a listener too old to echo the recipient, which is also too old
 * to answer a state, so the unconfirmed note belongs to the connected line alone.
 */
export function sendConfirmationText(
  result: {
    readonly envelope: { readonly event_id: string };
    readonly recipient: string;
    readonly confirmed: boolean;
    readonly lastSeen?: number;
    readonly duplicate: boolean;
  } & SendTargetState
): string {
  if (result.state === "stopped" || result.state === "no_receiver") {
    const seen =
      result.lastSeen === undefined ? "" : ` (last seen ${lastSeenText(result.lastSeen)})`;
    const waits =
      result.state === "stopped"
        ? `Envoy found no receiving connection${seen}. The session can get the message if it resumes and accepts messages within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours of storage.`
        : `The session advertises no way to receive messages in its conversation. It can get the message if it accepts messages within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours of storage.`;
    if (result.duplicate) {
      return `queued once for ${result.recipient}. ${STORED_ONCE} ${waits}`;
    }
    return `queued ${result.envelope.event_id} for ${result.recipient}. ${waits}`;
  }
  if (result.duplicate) {
    return `sent to ${result.recipient} once. ${STORED_ONCE}`;
  }
  const lastSeen =
    result.lastSeen === undefined ? "" : `, last seen ${new Date(result.lastSeen).toISOString()}`;
  const unconfirmed = result.confirmed ? "" : " (recipient unconfirmed by listener)";
  if (result.recipientState === "unresponsive") {
    return `Stored ${result.envelope.event_id} for ${result.recipient} (unresponsive${lastSeen})${unconfirmed}. ${UNRESPONSIVE_RULE}`;
  }
  return `sent ${result.envelope.event_id} to ${result.recipient} (${result.recipientState})${unconfirmed}`;
}

/**
 * How the line for a taken key says to deliver the message after all, for each tool that can get
 * one: `envoy_send` mints a new idempotency_key when the call names none (its idempotency_key is
 * only for a send that was not confirmed), and `envoy_publish` takes none and mints one for every
 * publish.
 */
const KEY_TAKEN_AGAIN = {
  envoy_send: "Send it again without an `idempotency_key`. Envoy creates a new key.",
  envoy_publish: "Publish it again. Envoy creates a new key.",
} as const;

/**
 * The line both hosts show the model for a send or a publish whose idempotency key another
 * sender's message already holds ({@link KeyTakenResult}): nothing was delivered for this caller,
 * and the line names that message's event id so the model does not read the key as its own, and
 * says how `tool` delivers the message after all.
 */
export function keyTakenText(result: KeyTakenResult, tool: keyof typeof KEY_TAKEN_AGAIN): string {
  return `Not delivered. Another sender's message (${result.keyTaken.eventId}) holds this \`idempotency_key\`. Envoy stored no copy for you. ${KEY_TAKEN_AGAIN[tool]}`;
}

/** The fields of a key-taken result both hosts hand the model beside {@link keyTakenText}, under
 *  the listener's own snake_case names. */
export function keyTakenDetails(result: KeyTakenResult) {
  return {
    event_id: result.keyTaken.eventId,
    topic: result.keyTaken.topic,
    delivered: false,
    key_taken: true,
  } as const;
}

/**
 * The envoy_publish confirmation line both hosts show the model.
 *
 * A stored-topic response can count other matching sessions and those with live registrations.
 * A role response names the holder only if the caller can see it. Only a kept response with a
 * deadline and a sending session mentions an expiry notice. A bare success does not confirm storage.
 */
export function publishConfirmationText(
  result: {
    readonly envelope: { readonly event_id: string; readonly topic: string };
    readonly holder?: string;
    readonly holderState?: SessionState;
    readonly kept?: boolean;
    readonly keptReason?: PublishResult["keptReason"];
    readonly keptUntil?: number;
    readonly recipients?: number;
    readonly recipientsConnected?: number;
  },
  options: { readonly senderNamed: boolean }
): string {
  const published = `published ${result.envelope.event_id}`;
  if (result.recipients === 0) {
    return `${published}. No other session was subscribed to ${result.envelope.topic}, so none gets the message.`;
  }
  if (result.recipients !== undefined) {
    // The subscriber and registration counts each have their own singular case.
    const sessions =
      result.recipients === 1 ? "1 other session" : `${result.recipients} other sessions`;
    const live =
      result.recipientsConnected === undefined
        ? ""
        : ` (${result.recipientsConnected} live registration${result.recipientsConnected === 1 ? "" : "s"})`;
    return `${published} to ${sessions}${live}`;
  }
  const sentences = [`${published}.`];
  // A kept answer is a success of its own: no live session holds the role, so the listener holds
  // the message on the role's kept lane and no holder received it. A holder that is not live is
  // named as one, never as the session that took the message.
  if (result.kept === true) {
    const lapsed = result.keptReason === "holder_lapsed";
    const holder = result.holder === undefined ? "" : ` ${result.holder}`;
    const why = lapsed
      ? `Holder${holder} is ${result.holderState ?? "not live"}.`
      : "No live session holds the role.";
    const until =
      result.keptUntil === undefined ? "" : ` until ${new Date(result.keptUntil).toISOString()}`;
    sentences.push(`Envoy kept the message for the role${until}. ${why}`);
    sentences.push(
      result.keptUntil === undefined
        ? "Envoy did not report an expiry time."
        : "A live holder can receive it before expiry."
    );
    if (result.keptUntil !== undefined && options.senderNamed) {
      sentences.push("If the message expires, Envoy attempts to send you an expiry notice.");
    }
    if (lapsed && result.holderState === "unresponsive") sentences.push(UNRESPONSIVE_RULE);
  } else if (result.holder !== undefined) {
    const state = result.holderState === undefined ? "" : ` (${result.holderState})`;
    sentences.push(
      `Role holder: ${result.holder}${state}. This does not confirm the holder read the message.`
    );
  } else {
    sentences.push("Storage and recipient not confirmed.");
  }
  return sentences.join(" ");
}

/** The fields of a publish answer both hosts hand the model beside its confirmation line
 *  (`publishConfirmationText`), under the listener's own snake_case names, each one only when the
 *  answer carries it. Each host adds its own fields around them. */
export function publishResultDetails(
  result: Pick<
    PublishResult,
    | "holder"
    | "holderState"
    | "lastSeen"
    | "recipients"
    | "recipientsConnected"
    | "kept"
    | "keptReason"
    | "keptUntil"
  >
) {
  return {
    ...(result.holder === undefined ? {} : { holder: result.holder }),
    ...(result.holderState === undefined ? {} : { holder_state: result.holderState }),
    ...(result.lastSeen === undefined ? {} : { last_seen: result.lastSeen }),
    ...(result.recipients === undefined ? {} : { recipients: result.recipients }),
    ...(result.recipientsConnected === undefined
      ? {}
      : { recipients_connected: result.recipientsConnected }),
    ...(result.kept === undefined ? {} : { kept: result.kept }),
    ...(result.keptReason === undefined ? {} : { kept_reason: result.keptReason }),
    ...(result.keptUntil === undefined ? {} : { kept_until: result.keptUntil }),
  };
}

/**
 * The sessions an `envoy_sessions` call's `machine` argument names, which both hosts filter for
 * themselves: the listener's `/v1/sessions` takes no machine. A session answers for three
 * machines: `host`, where its process runs, `machine_id`, the listener it registered through, and
 * `machine_label`, the machine its launch named for people to find it under, where it named one.
 * A filter naming any one of them is that machine's filter, so a hub's id (`envoy-hub`, `gke`)
 * lists the sessions registered through it, and one owner's pod label lists that owner's pods. No
 * filter — the argument absent or empty — lists them all.
 */
export function sessionsOnMachine(
  sessions: readonly SessionInfo[],
  machine: string | undefined
): readonly SessionInfo[] {
  if (machine === undefined || machine === "") return sessions;
  return sessions.filter(
    (session) =>
      session.host === machine ||
      session.machine_id === machine ||
      session.machine_label === machine
  );
}

// The specs are frozen module constants, so each operation's schema is built once and shared;
// parsing never mutates it.
const envoyToolSchemas = new Map<EnvoyToolOperation, z.ZodType>();

/**
 * The idempotency key envoy_send takes: the transport's `crypto.randomUUID()`. The listener stores
 * a send once per target and key only for a key of this shape (`MINTED_DEDUPE_KEY_PATTERN`), so a
 * resend under any other key would be a second delivery.
 */
const SEND_IDEMPOTENCY_KEY = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/**
 * Validates an Envoy tool call on real zod in one pass and returns its typed arguments,
 * or throws a `ToolInputError` naming every problem. Hosts register the tools with
 * lenient argument validation, so this is the single place a bad call is refused.
 */
export function parseEnvoyToolArguments<Operation extends EnvoyToolOperation>(
  operation: Operation,
  parameters: Record<string, unknown>
): ToolArgumentsByOperation[Operation] {
  const spec = envoyToolSpecs.find((candidate) => candidate.operation === operation);
  if (spec === undefined) throw new Error(`missing Envoy tool specification for ${operation}`);
  let schema = envoyToolSchemas.get(operation);
  if (schema === undefined) {
    schema = z.object(spec.arguments(zodSchemaApi(z)) as z.ZodRawShape).strict();
    envoyToolSchemas.set(operation, schema);
  }
  const parsed = schema.safeParse(parameters, { reportInput: true });
  if (!parsed.success) {
    throw new ToolInputError(spec.name, formatZodIssues(parsed.error.issues, schema, spec.name));
  }
  const { data } = parsed;
  if (
    typeof data === "object" &&
    data !== null &&
    "idempotency_key" in data &&
    typeof data.idempotency_key === "string" &&
    !SEND_IDEMPOTENCY_KEY.test(data.idempotency_key)
  ) {
    throw new ToolInputError(spec.name, [
      `idempotency_key must be the key an unconfirmed send named, a lower-case UUID; got ${JSON.stringify(data.idempotency_key)}`,
    ]);
  }
  return data as ToolArgumentsByOperation[Operation];
}
