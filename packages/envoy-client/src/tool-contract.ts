import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  ENVELOPE_URGENCIES,
  EXPECTS_REPLY_VALUES,
  type ExpectsReply,
  type SchemaApi,
  type SchemaNode,
  SESSION_LIVE_WINDOW_MS,
  SHORT_TOPIC_NAMESPACES,
  SLACK_POST_TEXT_MAX,
  type ToolArgumentsShape,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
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
import { realZodSchemaApi } from "./zod-schema-api";

export const heldRoleText = (role: string, released: string | undefined): string =>
  released === undefined
    ? `Now holding role: ${role}`
    : `Now holding role: ${role} (released role ${released})`;

export const lostRoleText = (role: string, holder: string): string =>
  `This session no longer has the role ${role}: ${holder} holds it.`;

export const legionRoleStaysText = (role: string): string =>
  `Legion gave this agent the role ${role}, and it stays`;

const SESSION_STATE_GUIDE =
  `By default, a session is \`live\` for ${SESSION_LIVE_WINDOW_MS / 60_000} minutes after \`last_seen\`, its last registration. ` +
  "It is then `unresponsive` through one hour after `last_seen`. " +
  "It is `gone` after more than an hour or if it has no registration. " +
  "The listener can return `unresponsive` past that hour if the session's plugin answers its probe. " +
  `Use the session status the listener returns, not your own age calculation from \`last_seen\`. ${UNRESPONSIVE_RULE}`;

const DELIVERY_CONTRACT = "Use `at` for freshness, not to order deliveries across topics.";

const PUBLISH_COUNTS =
  "`recipients` counts other subscribed sessions, including stopped sessions. " +
  "`recipients_connected` counts recipients with live registrations, not checked connections. Missing counts mean unknown, not zero.";

const storedDelivery = (stored: string, kinds: readonly string[]): string =>
  `${stored} (${kinds.join(", ")}). A session subscribed when a message is published can receive it ` +
  "after it returns or restarts. Storage does not confirm that anyone read the message.";

export const STORED_DELIVERY = storedDelivery(
  "Envoy stores messages on these notification topics",
  STORED_TOPIC_KINDS
);

const PUBLISH_REFUSED_KINDS: readonly string[] = ["agent", "dispatch", "github"];

export const PUBLISHED_DELIVERY =
  "Use `envoy_send` to message a session directly. " +
  "Envoy refuses publishes under `notifications.agent.`, `notifications.dispatch.`, `notifications.github.` and `notifications.ci.`. " +
  "It refuses `notifications.team.program.`, which is kept for programs. " +
  "It also refuses `notifications.legion.wake`, `notifications.legion.<project>.wake`, `notifications.legion.<project>.reports` " +
  "and `notifications.legion.<project>.input.v1.`. " +
  "It refuses every topic under `notifications.envoy.`, where Envoy's own programs write. " +
  "It refuses a topic in which a part between two dots is empty or holds `*`, `>`, white space or a control character. " +
  `${storedDelivery(
    "Envoy stores messages on the other topics it captures",
    STORED_TOPIC_KINDS.filter((kind) => !PUBLISH_REFUSED_KINDS.includes(kind))
  )}`;

export const NOT_SENT_GUIDE =
  "Retry later if the error says the message was not sent and does not report an uncertain earlier attempt. " +
  "An earlier attempt can store the message even if the last attempt did not send it.";

const TOPIC_GUIDE =
  "\n\nTopic guide\n" +
  `- Start with \`notifications.\` or a literal namespace (${SHORT_TOPIC_NAMESPACES.join(", ")}). ` +
  "Envoy adds the missing prefix. Use `*` for one token and `>` for one or more trailing tokens. " +
  "Use a literal first token. Patterns that reach private topics you cannot read may stay local without a warning. " +
  "A trailing `>` does not match the base. Envoy adds `<subject>` for a literal `<subject>.>`. " +
  "For a literal `github.<owner>.<repo>.pr.<n>.<kind>` or `github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>` topic, Envoy also adds `github.<owner>.<repo>.pr.<n>`, so the follow ends when the pull request closes.\n" +
  "- Team: subscribe to `notifications.team.<name>.>` before the publish. " +
  "Use `agent.<session_id>` only for your own inbox. Messages on `notifications.role.<role>` are routed to the role holder, set with `envoy_role_set`.\n" +
  "- GitHub: in owner, repository, branch, tag and workflow file names, write `_` for each dot, `*`, `>`, white space and control character. " +
  "For example, use `github.acme.site_io` for `acme/site.io`.\n" +
  "- Pull request: subscribe to `github.<owner>.<repo>.pr.<n>.>`. " +
  "You are shown its comments, reviews and mentions, a conflict with its base " +
  "(`.merge_state`, once per conflicting head; read `head_sha` and `base_ref`), " +
  "`closed` (read `merged`, `merge_commit_sha` and `merged_by`), `reopened`, `dequeued` (read `reason`), " +
  "and a short checks card for its newest commit each time the result changes. " +
  "Other lifecycle events are not shown. " +
  "After you are shown `closed`, this session no longer follows the pull request; subscribe again to follow it.\n" +
  "- Checks: the short card gives `sha`, `result` (`passed`, `failed`, `incomplete` or `unknown`), " +
  "the counts and `failing_checks`. Wait for a card whose `sha` is the head you pushed. " +
  "To see each run of every settlement, subscribe to `github.<owner>.<repo>.pr.<n>.checks` by that name; " +
  "you are then shown each full settlement. For the same `sha`, an event with " +
  '`superseded_settlement: "true"` updates an earlier settlement. ' +
  "Read each run by its own ID in `check_run_details`, same-named runs included, with its `group` and `disposition`. " +
  "`run_counts` counts them, `failing_checks` links the current failed ones and `superseded_run_ids` names replaced ones. " +
  "Report all passed only if that list is readable, not empty and holds only `current` runs in the `passed` group. " +
  "If the list is missing, empty or unreadable, the result is unknown. An `unresolved` run makes it incomplete. " +
  "Keep a run you hold for that commit until a settlement lists its ID or names it in `superseded_run_ids`. " +
  "`check_runs` and the status groups hold one run per name and can hide a failure. " +
  "A `skipped` run did not run on that commit. For each `statuses` context, keep the latest `created_at`. " +
  "Keep a context when the next settlement omits it. " +
  "Read `references/check-settlement.md` in the Envoy skill for the check and status fields.\n" +
  "- Other GitHub topics end in `issue.<n>`, `issue.<n>.comment`, `issue.<n>.mention`, `mention`, " +
  "`push.branch.<name>`, `push.tag.<name>` or `workflow.<file>.<action>`. Pull-request runs normally appear in checks instead. " +
  "To wait for one workflow run of a pull request, subscribe to `github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>` " +
  "and read `run_id`, `run_attempt`, `head_sha` and `conclusion`. " +
  "Only a topic that names `pr_workflow` receives these runs: the pull request family above and a repository-wide wildcard do not. " +
  "If the listener publishes CI copies, use `github.<owner>.<repo>.ci.>` or `github.<owner>.<repo>.ci.<event>.<token>`. " +
  "The last token is the action, or the state for a `status` event. A copy holds only the body fields Dispatch's CI intake reads. " +
  "A repository-wide wildcard alone does not receive CI copies.\n" +
  "- Dispatch: use `dispatch.issue.<PROJECT>.<KEY>.>` for issue events, `dispatch.document.<PROJECT>.<slug>.>` " +
  "for document events and `dispatch.project.<PROJECT>.>` for project events. " +
  "`dispatch.record.<PROJECT>.<KEY>.>` carries `plan.recorded`, `step.recorded`, and `milestone.recorded`. " +
  "Only the Legion controller displays these quiet deliveries. Read `GET /api/v2/issues/<KEY>/steps` for the run state " +
  "and `GET /api/v2/issues/<KEY>?include=milestones` for milestones.\n" +
  "- Other topics: `slack.<team>.<channel>.message|mention`, " +
  "`slack.<team>.<channel>.thread.<ts>.message|mention`, `ghostwispr.<session>.<kind>`, " +
  "`whatsapp.<phone>.<jid>.<kind>` and `envoy.exceptions.<original-topic>`. " +
  "Replace the dot in a Slack thread timestamp with `_` in the topic only.";

export type { SchemaApi, ToolArgumentsShape } from "@legion/contracts";

const EXPECTS_REPLY_MEANINGS: Readonly<Record<`${ExpectsReply}`, string>> = {
  false: "no reply wanted",
  optional: "reply if useful, but nothing waits",
  required: "the sender waits for an answer",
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
      .enum(ENVELOPE_URGENCIES)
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

export const MessageMetadataSchema = /* @__PURE__ */ lazySchema("MessageMetadataSchema", () =>
  z.object(messageMetadataShape(realZodSchemaApi) as z.ZodRawShape)
);

export type MessageMetadataArguments = {
  readonly in_reply_to?: string;
  readonly supersedes?: string;
  readonly urgency?: (typeof ENVELOPE_URGENCIES)[number];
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
    description:
      "Subscribe this session to Envoy topics. The result lists the topics as `added`, `already` followed, or `refused` with a reason. Read the refusals and `warnings`. " +
      "A registered topic receives nothing until a stream captures it. " +
      "On a returned `registration_error`, the session retries registration for topics it still follows. A project refusal removes only the refused topics. " +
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
      "Removing `<subject>.>` also removes `<subject>`, unless you subscribed to `<subject>` by its own name. " +
      "Omit `topics` to remove all subscriptions you can remove. " +
      "The result lists the topics as `removed` or `kept`. The session's own inbox and the topics of its role are `kept`. " +
      "On a returned `registration_error`, the removal is saved and the session retries it.",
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
      "A session holds one role: a new role gives the older one back, and a role that Legion gave stays. " +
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
      "Post to Slack as the bot whose token is the secrets broker secret that `SLACK_POST_SECRET_NAME` names. The session's deployment sets that variable. " +
      "Where it is unset, empty or not an uppercase broker secret name, the tool posts nothing and asks the broker nothing; post with the Slack tool your deployment's instructions name. " +
      "The tool requests the token from the secrets broker. The session never receives the token. " +
      "The tool posts only in Slack channels and never sends a person a direct message. " +
      "`channel` must be a channel ID that starts with `C`. A direct message (`D...`), person (`U...` or `W...`) or `G...` ID is refused before anything is sent. " +
      "So is a conversation that Slack's `conversations.info` calls a direct message or a group direct message. " +
      "Slack returns the new message's `ts`. A Slack refusal includes its error code. " +
      "If Slack returns `not_in_channel`, get that bot added to the channel before you retry. " +
      "If Envoy reports a credential refusal, nothing was posted. Read the reason and the broker's state, such as waiting for approval or denied. " +
      "Envoy makes one post attempt. If Slack does not answer, it may have posted the message. Check the channel or thread instead of retrying.",
    arguments: (schema) => ({
      channel: schema
        .string({ min: 1 })
        .describe(
          "Slack channel ID that starts with `C`, such as `C0123ABCD`. Use `channel_id` from a mention. Never a direct message (`D...`), person (`U...`, `W...`) or `G...` ID."
        ),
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
  const forRecipient = result.recipient === "" ? "" : ` for ${result.recipient}`;
  const toRecipient = result.recipient === "" ? "" : ` to ${result.recipient}`;
  if (result.state === "stopped" || result.state === "no_receiver") {
    const seen =
      result.lastSeen === undefined ? "" : ` (last seen ${lastSeenText(result.lastSeen)})`;
    const waits =
      result.state === "stopped"
        ? `the session is stopped${seen}; if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, it gets the message`
        : `the session runs but takes no message into its conversation now; the message is stored, and if the session takes messages within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours, it gets the message`;
    if (result.duplicate) {
      return `queued once${forRecipient}: ${STORED_ONCE}; ${waits}`;
    }
    return `queued ${result.envelope.event_id}${forRecipient}: ${waits}`;
  }
  if (result.duplicate) {
    return `sent${toRecipient} once: ${STORED_ONCE}`;
  }
  const since =
    result.lastSeen === undefined ? "" : ` since ${new Date(result.lastSeen).toISOString()}`;
  const state =
    result.recipientState === "unresponsive"
      ? `unresponsive${since}, so it is stored until that session answers; ${UNRESPONSIVE_RULE}`
      : result.recipientState;
  return `sent ${result.envelope.event_id}${toRecipient} (${state})${result.confirmed ? "" : " (recipient unconfirmed by listener)"}`;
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

const EXPECTS_REPLY_SPELLINGS: ReadonlyMap<unknown, ExpectsReply> = new Map<unknown, ExpectsReply>([
  ["false", false],
  ["none", false],
  [true, "required"],
  ["true", "required"],
]);

export function withSpelledExpectsReply(parameters: unknown): unknown {
  if (typeof parameters !== "object" || parameters === null || !("expects_reply" in parameters)) {
    return parameters;
  }
  const value = EXPECTS_REPLY_SPELLINGS.get(parameters.expects_reply);
  return value === undefined ? parameters : { ...parameters, expects_reply: value };
}

export function parseEnvoyToolArguments<Operation extends EnvoyToolOperation>(
  operation: Operation,
  parameters: Record<string, unknown>
): ToolArgumentsByOperation[Operation] {
  const spec = envoyToolSpecs.find((candidate) => candidate.operation === operation);
  if (spec === undefined) throw new Error(`missing Envoy tool specification for ${operation}`);
  let schema = envoyToolSchemas.get(operation);
  if (schema === undefined) {
    schema = z.object(spec.arguments(realZodSchemaApi) as z.ZodRawShape).strict();
    envoyToolSchemas.set(operation, schema);
  }
  const parsed = schema.safeParse(withSpelledExpectsReply(parameters), { reportInput: true });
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
