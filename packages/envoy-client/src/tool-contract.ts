import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  EnvelopeSchema,
  EXPECTS_REPLY_VALUES,
  type ExpectsReply,
  type SchemaApi,
  type SchemaNode,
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
  "A session is live, unresponsive or gone, by how long ago it last registered: live within 5 " +
  "minutes, unresponsive after that and within an hour, gone past the hour or with no record at " +
  `all. ${UNRESPONSIVE_RULE} A session named with no state is live. A send answered with state ` +
  "stopped means that session is not running: the message is stored for it and reaches it if " +
  `it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, and nothing of its claims changes. ` +
  "A send answered with state no_receiver means that session runs but takes no message into its " +
  "conversation now, as a Claude Code terminal with no mod does: the message is stored for it and " +
  `reaches it if it takes messages within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours.`;

const DELIVERY_CONTRACT =
  "Delivery is at-least-once, possibly out of order across topics; use id for dedupe and at for freshness.";

const PUBLISH_COUNTS =
  "The answer counts who gets it: recipients is every session other than you that the message " +
  `goes to, one that is stopped and gets it when it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours included, and ` +
  "recipients_connected is how many of those are running now. A listener that counts neither " +
  "sends neither, and a role topic names its holder instead.";

const storedDelivery = (stored: string, kinds: readonly string[]): string =>
  `${stored} (${kinds.join(", ")}; a role message reaches its holder as a stored copy on the ` +
  "holder's agent topic), and reaches each subscribed session once from the durable consumer its " +
  "listener relays to it, also one that was away or restarted. A 200 means the stream stored " +
  "the message for each subscribed session's consumer, not that any recipient has read it.";

export const STORED_DELIVERY = storedDelivery(
  "Every notification topic is stored",
  STORED_TOPIC_KINDS
);

const PUBLISH_REFUSED_KINDS: readonly string[] = ["agent", "dispatch", "github"];

export const PUBLISHED_DELIVERY =
  "The listener refuses a publish to each of these topics by name, and stores nothing: an agent " +
  "topic, since envoy_send sends to one session; a topic under notifications.dispatch., since " +
  "only Dispatch publishes on Dispatch's lane; a topic under notifications.github., since only " +
  "the listener that receives GitHub's webhook publishes on GitHub's lane; " +
  "notifications.legion.wake and each project's notifications.legion.<project>.wake, since only " +
  "the listener reports a Legion pod wake; and a topic " +
  "under notifications.envoy.kept., notifications.envoy.resume. or notifications.envoy.takeover., " +
  `since those lanes are the listener's own. ${storedDelivery(
    "Every other topic the stream captures is stored",
    STORED_TOPIC_KINDS.filter((kind) => !PUBLISH_REFUSED_KINDS.includes(kind))
  )}`;

export const NOT_SENT_GUIDE =
  "An error that says the message was not sent means nothing was stored, so the same message may " +
  "be sent again later.";

const TOPIC_GUIDE =
  `Topic guide: envoy_subscribe and envoy_unsubscribe add notifications. before a literal namespace (${SHORT_TOPIC_NAMESPACES.join(", ")}) when it is omitted; the listener registers the full name. A wildcard first token is not accepted. ` +
  "agent.<session_id> (subscribe: own inbox); notifications.role.<role> " +
  "(publish-to; holders claim via envoy_role_set). > matches one or more trailing tokens and does not " +
  "match the base subject. Envoy registers the concrete base when you subscribe to <subject>.>, so " +
  "the recommended default remains github.<owner>.<repo>.pr.<n>.>. <owner> and <repo> are one token " +
  "each, with every dot in the name written _ (sjawhar/.github is github.sjawhar._github; " +
  "acme/site.io is github.acme.site_io), and a topic spelled with the dot receives nothing. " +
  "Default PR subscription: " +
  "github.<owner>.<repo>.pr.<n>.> (it receives the quiet PR family): pr.<n> (lifecycle: " +
  "opened/synchronize/closed/dequeued; closed carries merged, merge_commit_sha, merged_by, head_sha; " +
  "dequeued carries reason, GitHub's word for why the PR left the merge queue, and auto_merge_enabled " +
  "and auto_merge_disabled carry GitHub's reason too), " +
  "pr.<n>.comment, pr.<n>.review, pr.<n>.mention, pr.<n>.checks (one settlement event per commit whose checks settle, the head or not, naming its sha: " +
  "check_run_details lists distinct current or unresolved runs, including same-named runs, with name, id, status, conclusion, group, disposition, " +
  "app_id, check_suite_id, url and recorded workflow name/path/run id/event/attempt; run_counts counts current outcomes and unresolved membership; " +
  "superseded_run_ids names the recorded runs that others replaced, and leaving a run out of both lists proves no replacement. " +
  "Derive counts from complete readable nonempty details; absent, empty or unreadable details mean unknown, even beside green legacy fields. " +
  "Unreadable run_counts does not discard readable details. Only successful current entries in a complete readable nonempty list support all passed. " +
  "failing_checks links current failed runs. check_runs and the status groups remain name-level compatibility data, not proof that every run passed. " +
  "check_runs names each check's latest run as {name, id, conclusion, app_id}; conclusion is GitHub's own word, including skipped and neutral, neither a pass. " +
  "statuses lists commit statuses separately as {context, state, created_at}, with state success, failure or error; absent contexts stay as recorded, " +
  'and later created_at wins per context. Re-fires with superseded_settlement: "true" when current results, membership, replaced runs, statuses or a name-level field alone change), pr.<n>.merge_state (the head conflicts with its base: ' +
  "one copy on your own inbox for each conflicting head, payload kind merge_state with repo, number, url, head_sha, base_ref, mergeable " +
  "and confirmed_at). Other GitHub: issue.<n>, issue.<n>.comment, " +
  "issue.<n>.mention, mention, push.branch.<name>, push.tag.<name>, workflow.<file>.<action> (only " +
  "runs without an associated PR), ci.<event>.<action> (a CI delivery's body whole, where the listener " +
  "publishes CI copies; only a topic that names ci receives one: github.<owner>.<repo>.> does not, " +
  "github.<owner>.<repo>.ci.> does); slack.<team>.<channel>.message|mention and " +
  "slack.<team>.<channel>.thread.<ts>.message|mention; ghostwispr.<session>.<kind>; " +
  "whatsapp.<phone>.<jid>.<kind>; envoy.exceptions.<original-topic>. Dispatch: " +
  "dispatch.issue.<PROJECT>.<KEY>.> (every event of one issue, each leaf its type: comments, asks, " +
  "documents, claims, status); dispatch.record.<PROJECT>.<KEY>.> (a Legion run's plan.recorded and " +
  "step.recorded, one per write of its plan or a step's run, with its result and returned_to; no " +
  "event of the issue, and quiet, so an agent's plugin shows them only to a Legion controller: read " +
  "a run's state at GET /api/v2/issues/<KEY>/steps); dispatch.document.<PROJECT>.<slug>.>; " +
  "dispatch.project.<PROJECT>.>.";

export type { SchemaApi, ToolArgumentsShape } from "@legion/contracts";

const URGENCY_VALUES = EnvelopeSchema.shape.urgency.unwrap().options as unknown as readonly [
  "low",
  "med",
  "high",
  "blocking",
];

const EXPECTS_REPLY_MEANINGS: Readonly<Record<`${ExpectsReply}`, string>> = {
  false: "no reply wanted",
  optional: "a reply is welcome; nothing waits on it",
  required: "the sender waits on the answer",
};

const EXPECTS_REPLY_GUIDE = EXPECTS_REPLY_VALUES.map(
  (value) => `${JSON.stringify(value)} (${EXPECTS_REPLY_MEANINGS[`${value}`]})`
).join(", ");

export function messageMetadataShape<Element extends SchemaNode<Element>>(
  schema: SchemaApi<Element>
): ToolArgumentsShape {
  return {
    in_reply_to: schema.string().optional(),
    supersedes: schema.string().optional(),
    urgency: schema
      .enum(URGENCY_VALUES)
      .optional()
      .describe(
        "low | med | high | blocking: how soon the recipient should act, shown on its card. It does not deliver the message sooner or ahead of others."
      ),
    expects_reply: schema
      .literal(EXPECTS_REPLY_VALUES)
      .optional()
      .describe(`One of these JSON values: ${EXPECTS_REPLY_GUIDE}.`),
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
    description: `Subscribe this session to Envoy notification topics. If no stream subject captures a notifications. topic yet, the listener returns a warning for it. The warning tells if the listener registered the topic. You receive nothing on that topic until a stream subject captures it. To receive what agents publish, subscribe to a notifications.team.<name> topic. ${STORED_DELIVERY} ${TOPIC_GUIDE}`,
    arguments: (schema) => ({
      topics: schema.array(schema.string()).describe("NATS-style topic patterns to subscribe to."),
    }),
    operation: EnvoyToolOperation.subscribe,
  },
  {
    name: "envoy_unsubscribe",
    description:
      "Unsubscribe this session from Envoy topics, or remove all current subscriptions if topics are omitted. The same short and notifications.-prefixed forms accepted by envoy_subscribe are accepted here. A subscription another plugin holds for this session's role stays, and the result lists it as kept.",
    arguments: (schema) => ({ topics: schema.array(schema.string()).optional() }),
    operation: EnvoyToolOperation.unsubscribe,
  },
  {
    name: "envoy_list",
    description:
      "List the current Envoy topic subscriptions for this session so you can confirm the exact topic shapes that are active.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.listInterests,
  },
  {
    name: "envoy_inbox",
    description: "List this Pi session's 50 most recent rendered Envoy deliveries, newest first.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.inbox,
  },
  {
    name: "envoy_send",
    description: `Send an Envoy agent-to-agent message directly to another session by session ID. The confirmation names the recipient's state. A message to an unresponsive session is stored and reaches it when it answers again, so an unresponsive recipient is not a failed send and no reason to send to someone else instead. ${SESSION_STATE_GUIDE} ${DELIVERY_CONTRACT} A send that is not confirmed delivered errs naming its idempotency_key; send the same message again with that idempotency_key within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, and Envoy drops it as a repeat if the first copy arrived. ${NOT_SENT_GUIDE}`,
    arguments: (schema) => ({
      session_id: schema
        .string()
        .describe("Target session ID; find it with envoy_sessions or envoy_whoami."),
      ...messageArguments(schema),
      idempotency_key: schema
        .string()
        .optional()
        .describe(
          "Only to send again a message whose envoy_send was not confirmed delivered: the idempotency_key that error named. Omit it for a new message."
        ),
    }),
    operation: EnvoyToolOperation.send,
  },
  {
    name: "envoy_publish",
    description: `Publish an Envoy message to a notifications. topic. ${PUBLISHED_DELIVERY} A role or built-in topic is delivered as its guide says. A role message has three possible answers. First, a live session holds the role, and the stream stores the forward for that holder's consumer. Its 200 says the stream stored it. It does not say that the holder read it. It names the holder and the state the listener resolved the holder in. Second, no live session holds the role: nobody claims it, or its holder is unresponsive or gone. The listener then keeps the message for one hour. This is a success. The result says that the listener kept the message, and its kept_until is the time that hour ends. For a holder that is not live, the result also names that holder and its state. The next session to hold the role live before kept_until gets the message. That can be the same holder when it answers again. If no session takes the message by kept_until, Envoy drops it. If the publish named your session as its source, Envoy then sends your session a message that names the dropped message, unless it dropped it more than an hour late. Third, the listener keeps nothing and errs, which tells you to reach the agent some other way: the holder refuses the message, the forward is not stored within four seconds, or no live session holds the role and the publish names no session of yours as its source, so nothing could tell you that a kept copy expired. A team topic (such as notifications.team.deploy-squad.all) is stored like every other, so a session subscribed to it that was away still receives it when it returns, and one that subscribes after you publish does not. A notifications. topic no stream subject captures is refused by name: nothing would store it. ${NOT_SENT_GUIDE} ${PUBLISH_COUNTS} ${SESSION_STATE_GUIDE} ${DELIVERY_CONTRACT}`,
    arguments: (schema) => ({ topic: schema.string(), ...messageArguments(schema) }),
    operation: EnvoyToolOperation.publish,
  },
  {
    name: "envoy_role_set",
    description:
      "Set the current session as the holder of a named role. Messages published to notifications.role.<role> route to this session. Moving to a different role is refused while another plugin holds subscriptions that last only as long as this session keeps its current role.",
    arguments: (schema) => ({ role: schema.string() }),
    operation: EnvoyToolOperation.setRole,
  },
  {
    name: "envoy_role_get",
    description: `Get the holder of a named Envoy role, with its holder_state and the holder's last_seen. A holder that is only unresponsive still holds the role: nothing a lookup does releases its claim, and only a gone holder leaves the role unheld. ${SESSION_STATE_GUIDE}`,
    arguments: (schema) => ({ role: schema.string() }),
    operation: EnvoyToolOperation.getRole,
  },
  {
    name: "envoy_whoami",
    description:
      "Return this session's Envoy address, machine ID, and directory. Send direct messages to the value of session_id.",
    arguments: () => ({}),
    operation: EnvoyToolOperation.whoami,
  },
  {
    name: "envoy_sessions",
    description:
      "List the Envoy sessions that are live or unresponsive; a gone session is listed by neither. " +
      "Filter by optional machine, directory, or title. Each row carries its state and its " +
      `last_seen, the epoch milliseconds of its last registration. ${SESSION_STATE_GUIDE}`,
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
      "Post as the Legion Slack app. This tool and the app's token serve Legion's own pods (the daemon's controllers and workers); another session posts with the Slack secret and the tool its deployment's instructions name. With thread_ts, the call replies in that thread. Without thread_ts, it posts a new message in the channel. The tool asks the secrets broker for the app's bot token (LEGION_SLACK_BOT_TOKEN). The session never holds the token. channel is the Slack channel id (a mention's channel_id). thread_ts is the thread's root ts. For a mention, use its thread_ts, or its own ts when it has none. Answers the new message's ts. A refusal carries Slack's own error code (such as not_in_channel when the app is not in that channel). Broker refusals carry the broker's state (waiting for approval, denied). Sent once and never retried. After 'Slack did not answer', the message may already be posted, so do not post it again.",
    arguments: (schema) => ({
      channel: schema.string({ min: 1 }).describe("Slack channel id, such as C0123ABCD."),
      thread_ts: schema
        .string({ min: 1 })
        .optional()
        .describe(
          "The thread's root ts to reply in that thread. Leave it out to post a new message in the channel."
        ),
      text: schema
        .string({ min: 1, max: SLACK_POST_TEXT_MAX })
        .describe(`The message, in Slack mrkdwn, at most ${SLACK_POST_TEXT_MAX} characters.`),
    }),
    operation: EnvoyToolOperation.slackPost,
  },
] as const satisfies readonly ToolSpec[];

function lastSeenText(lastSeen: number): string {
  return `${new Date(lastSeen).toISOString().slice(0, 19)}Z`;
}

const STORED_ONCE =
  "an earlier attempt under the same idempotency_key was already stored, so this one stored no " +
  "second copy";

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
        ? `the session is stopped${seen}; if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, it gets the message`
        : `the session runs but takes no message into its conversation now; the message is stored, and if the session takes messages within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, it gets the message`;
    if (result.duplicate) {
      return `queued once for ${result.recipient}: ${STORED_ONCE}; ${waits}`;
    }
    return `queued ${result.envelope.event_id} for ${result.recipient}: ${waits}`;
  }
  if (result.duplicate) {
    return `sent to ${result.recipient} once: ${STORED_ONCE}`;
  }
  const since =
    result.lastSeen === undefined ? "" : ` since ${new Date(result.lastSeen).toISOString()}`;
  const state =
    result.recipientState === "unresponsive"
      ? `unresponsive${since}, so it is stored until that session answers; ${UNRESPONSIVE_RULE}`
      : result.recipientState;
  return `sent ${result.envelope.event_id} to ${result.recipient} (${state})${result.confirmed ? "" : " (recipient unconfirmed by listener)"}`;
}

const KEY_TAKEN_AGAIN = {
  envoy_send: "send it again without an idempotency_key; Envoy gives it a new one",
  envoy_publish: "publish it again; Envoy gives every publish a new idempotency_key",
} as const;

export function keyTakenText(result: KeyTakenResult, tool: keyof typeof KEY_TAKEN_AGAIN): string {
  return `not delivered: another sender's message (${result.keyTaken.eventId}) already holds this idempotency_key, so Envoy stored nothing for you; ${KEY_TAKEN_AGAIN[tool]}`;
}

export function keyTakenDetails(result: KeyTakenResult) {
  return {
    event_id: result.keyTaken.eventId,
    topic: result.keyTaken.topic,
    delivered: false,
    key_taken: true,
  } as const;
}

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
    return `${published}; no other session subscribes to ${result.envelope.topic}, so no other session gets it`;
  }
  if (result.recipients !== undefined) {
    const sessions =
      result.recipients === 1 ? "1 other session" : `${result.recipients} other sessions`;
    const running =
      result.recipientsConnected === undefined
        ? ""
        : ` (${result.recipientsConnected} running now)`;
    return `${published} to ${sessions}${running}`;
  }
  const sentences = [`${published}.`];
  if (result.kept === true) {
    const lapsed = result.keptReason === "holder_lapsed";
    const holder = result.holder === undefined ? "" : ` ${result.holder}`;
    const why = lapsed
      ? `its holder${holder} is ${result.holderState ?? "not live"}, so no live session holds the role now`
      : "no live session holds the role now";
    const until =
      result.keptUntil === undefined ? "" : ` until ${new Date(result.keptUntil).toISOString()}`;
    sentences.push(`Envoy kept it for the role${until}: ${why}.`);
    sentences.push(
      result.keptUntil === undefined
        ? "Envoy did not say until when it keeps it."
        : "The next session to hold the role before then gets it."
    );
    if (result.keptUntil !== undefined && options.senderNamed) {
      sentences.push(
        "If none does, Envoy drops it and sends you a message that names it, unless it drops it more than an hour late."
      );
    }
    if (lapsed && result.holderState === "unresponsive") sentences.push(UNRESPONSIVE_RULE);
  } else if (result.holder !== undefined) {
    const state = result.holderState === undefined ? "" : ` (${result.holderState})`;
    sentences.push(`Its role holder is ${result.holder}${state}.`);
  }
  return sentences.join(" ");
}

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

const envoyToolSchemas = new Map<EnvoyToolOperation, z.ZodType>();

const SEND_IDEMPOTENCY_KEY = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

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
