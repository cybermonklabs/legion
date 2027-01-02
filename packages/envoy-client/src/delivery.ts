import { isDeepStrictEqual } from "node:util";
import {
  ActorActSchema,
  ArtifactCreatedEventPayloadSchema as ArtifactCreatedPayloadSchema,
  ArtifactHumanEditedEventPayloadSchema as ArtifactHumanEditedPayloadSchema,
  ArtifactVersionEventPayloadSchema as ArtifactVersionPayloadSchema,
  AskEditedEventPayloadSchema as AskEditedPayloadSchema,
  AskFollowerEventPayloadSchema as AskFollowerPayloadSchema,
  AskEventPayloadSchema as AskPayloadSchema,
  ChildStatusEventPayloadSchema as ChildStatusPayloadSchema,
  CommentEventPayloadSchema as CommentPayloadSchema,
  type CommentRead,
  DELIVERY_DUPLICATE_WINDOW_MS,
  type DeliveryCapability,
  DISPATCH_DOCUMENT_TOPIC_PREFIX,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  DISPATCH_TOPIC_PREFIX,
  type InboundDispatchEvent as DispatchEvent,
  type DispatchPayloadReading,
  DispatchTargetedCommentPayloadSchema,
  DispatchTargetedMessagePayloadSchema,
  dedupeKeyNamesItsEvent,
  dispatchRecordSubjectParts,
  ENVELOPE_SOURCES,
  EXPECTS_REPLY_VALUES,
  type ExpectsReply,
  IssueEventPayloadSchema as IssuePayloadSchema,
  isCommentTargetedDelivery,
  isLegionDaemonSession,
  legacyAgentSubject,
  MessageDeliveryEventPayloadSchema as MessageDeliveryPayloadSchema,
  MessageEventPayloadSchema as MessagePayloadSchema,
  type MessageRead,
  type MessageReplyInput,
  InboundNodeChangedEventPayloadSchema as NodeChangedPayloadSchema,
  normalizeSubscriptionTopic,
  PRIVATE_PREFIX,
  parseRoleClaimKey,
  perSessionForm,
  publicForm,
  ROLE_TOPIC_PREFIX,
  readDispatchPayload,
  roleSubject,
  type SessionAnswerRelation,
  SubscriptionRemovedEventPayloadSchema as SubscriptionRemovedPayloadSchema,
  ThreadFollowerEventPayloadSchema as ThreadFollowerPayloadSchema,
  topicForms,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { encode, encodeLines, escapeString } from "@toon-format/toon";
import { z } from "zod";
import { deletedMark, editedMark } from "./actor-text";
import { askAnswerText, dispatchWordsText, textHead } from "./ask-answer";
import { commandLine } from "./dispatch-command";
import type { ActiveDispatchConfig } from "./dispatch-config";
import {
  type AsOfRead,
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchClient,
  type DispatchClientOptions,
} from "./dispatch-http";
import { dispatchChildRef, dispatchDocumentRef, dispatchIssueRef } from "./dispatch-owner";
import { pictureAddresses } from "./dispatch-pictures";
import { messageFor } from "./errors";
import { parseFrameJSON } from "./frame-json";
import { humanEditDiffBlock, humanEditHead } from "./human-edit";
import { isDirectPost } from "./inbound-card";
import { nodeChangeLines } from "./node-change";
import {
  type PullRequestChecksEvidence,
  type PullRequestLifecycle,
  type PullRequestMemory,
  pullRequestLabel,
  pullRequestMemoryOf,
  pullRequestView,
} from "./pull-request-view";
import { sessionAnswerRelationPhrase } from "./session-answer-relations";

const KNOWN_SOURCES: ReadonlySet<string> = new Set(ENVELOPE_SOURCES);
const PUBLISHER_NAME = new RegExp(
  `^[\\s\\u0085]*(?:${ENVELOPE_SOURCES.join("|")})[\\s\\u0085]*$`,
  "iu"
);
const FOREIGN_SESSION_ID = /\b01a0[0-9a-f]{4}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}\b/g;
const AskAuthorPayloadSchema = /* @__PURE__ */ lazySchema("AskAuthorPayloadSchema", () =>
  z.object({
    author: z.object({ kind: z.string(), id: z.string() }).passthrough(),
  })
);

const InboundSenderSchema = /* @__PURE__ */ lazySchema("InboundSenderSchema", () =>
  z.object({
    session_id: z.string().optional(),
    machine: z.string().optional(),
    cwd: z.string().optional(),
    title: z.string().optional(),
    roles: z.array(z.string()).optional(),
  })
);

export const InboundExpectsReplySchema = /* @__PURE__ */ lazySchema(
  "InboundExpectsReplySchema",
  () =>
    z
      .literal([...EXPECTS_REPLY_VALUES, "none"] as const)
      .transform((value): ExpectsReply => (value === "none" ? false : value))
);

const InboundEnvelopeSchema = /* @__PURE__ */ lazySchema("InboundEnvelopeSchema", () =>
  z
    .object({
      event_id: z.string().optional(),
      source: z.string(),
      source_event_id: z.string().optional(),
      source_session: z.string().optional(),
      topic: z.string().optional(),
      dedupe_key: z.string().optional(),
      issued_at: z.number().int().optional(),
      expires_at: z.number().int().optional(),
      kept_at: z.number().int().optional(),
      payload_summary: z.string().optional(),
      payload: z.string().optional(),
      sender: InboundSenderSchema.optional(),
      in_reply_to: z.string().optional(),
      supersedes: z.string().optional(),
      urgency: z.string().optional(),
      expects_reply: InboundExpectsReplySchema.optional(),
    })
    .passthrough()
);

function tolerantShape(shape: z.ZodRawShape): z.ZodRawShape {
  return Object.fromEntries(
    Object.entries(shape).map(([key, schema]) => [key, z.catch(schema, undefined)])
  );
}

const TolerantInboundEnvelopeSchema = /* @__PURE__ */ lazySchema(
  "TolerantInboundEnvelopeSchema",
  () =>
    z
      .object({
        ...tolerantShape(InboundEnvelopeSchema.shape),
        source: InboundEnvelopeSchema.shape.source.optional().catch(undefined),
        sender: z.object(tolerantShape(InboundSenderSchema.shape)).optional().catch(undefined),
      })
      .passthrough()
);

export type InboundEnvelope = z.infer<typeof InboundEnvelopeSchema>;

export type DispatchDelivery = {
  readonly resource: "message" | "comment";
  readonly id: string;
  readonly attempt: number;
  readonly mode: DeliveryCapability;
  readonly replyFields: Readonly<Record<string, string>>;
  readonly issueKey: string | null;
  readonly body: string;
  readonly bodyTruncated?: boolean;
  readonly broadcastId?: string;
  readonly direct?: true;
};

export type DeliveryReplyArgs = Readonly<Pick<MessageReplyInput, "command_outcome">> & {
  readonly body?: string;
  readonly error?: string;
  readonly followUp?: boolean;
  readonly key?: string;
};

export async function postDeliveryReply(
  config: Pick<ActiveDispatchConfig, "url" | "credential">,
  sessionId: string,
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  userAgent?: string,
  options: DispatchClientOptions = {}
): Promise<void> {
  const { followUp, key, ...reply } = result;
  const client = new DispatchClient(config.url, config.credential, fetch, {
    deadlineMs: DISPATCH_IN_PROCESS_DEADLINE_MS,
    userAgent,
    ...options,
  });
  await client.deliveryReply(
    delivery.resource,
    delivery.id,
    {
      actor: { kind: "session", id: sessionId },
      attempt: delivery.attempt,
      ...(delivery.direct === true ? {} : delivery.replyFields),
      ...reply,
    },
    {
      ...(followUp === undefined ? {} : { followUp }),
      ...(key === undefined ? {} : { key }),
      ...(delivery.direct === true ? { direct: true } : {}),
    }
  );
}

export const DedupeIdentitySchema = /* @__PURE__ */ lazySchema("DedupeIdentitySchema", () =>
  z.object({
    event_id: z.string().min(1).optional(),
    dedupe_key: z.string().min(1).optional(),
    source: z.string().optional(),
    source_event_id: z.string().optional(),
  })
);

export type DedupeIdentity = z.infer<typeof DedupeIdentitySchema>;

export interface DeliveryClaim {
  release(): void;
  settle(): void;
}

export interface DeliveryDedupe {
  claim(frame: DedupeIdentity | undefined): DeliveryClaim | undefined;
  pending(frame: DedupeIdentity): boolean;
}

export const DELIVERY_DEDUPE_KEY_LIMIT = 250_000;

const DELIVERY_EVENT_ID_LIMIT = 10_000;

export function createDeliveryDedupe(now: () => number = Date.now): DeliveryDedupe {
  const keys = new Map<string, number>();
  let events = new Map<string, number>();
  let olderEvents = new Map<string, number>();
  const pendingKeys = new Map<string, number>();
  const pendingEvents = new Map<string, number>();
  let claims = 0;
  return {
    claim(frame) {
      const eventId = frame?.event_id;
      if (eventId !== undefined && (events.has(eventId) || olderEvents.has(eventId))) {
        return undefined;
      }
      const key = frame?.dedupe_key;
      const named = frame !== undefined && key !== undefined && dedupeKeyNamesItsEvent(frame);
      const at = now();
      if (named) {
        const claimedAt = keys.get(key);
        if (claimedAt !== undefined && at - claimedAt < DELIVERY_DUPLICATE_WINDOW_MS) {
          return undefined;
        }
        for (const [oldest, deliveredAt] of keys) {
          if (at - deliveredAt < DELIVERY_DUPLICATE_WINDOW_MS) break;
          keys.delete(oldest);
        }
        keys.delete(key);
        if (keys.size >= DELIVERY_DEDUPE_KEY_LIMIT) {
          const oldest = keys.keys().next();
          if (oldest.done !== true) keys.delete(oldest.value);
        }
        keys.set(key, at);
      }
      const claim = ++claims;
      if (eventId !== undefined) {
        if (events.size >= DELIVERY_EVENT_ID_LIMIT / 2) {
          olderEvents = events;
          events = new Map();
        }
        events.set(eventId, claim);
        pendingEvents.set(eventId, claim);
      }
      if (named) pendingKeys.set(key, claim);
      let open = true;
      const close = () => {
        if (!open) return;
        open = false;
        if (eventId !== undefined && pendingEvents.get(eventId) === claim) {
          pendingEvents.delete(eventId);
        }
        if (named && pendingKeys.get(key) === claim) pendingKeys.delete(key);
      };
      let released = false;
      return {
        release() {
          close();
          if (released) return;
          released = true;
          if (named && keys.get(key) === at) keys.delete(key);
          if (eventId === undefined) return;
          if (events.get(eventId) === claim) events.delete(eventId);
          if (olderEvents.get(eventId) === claim) olderEvents.delete(eventId);
        },
        settle: close,
      };
    },
    pending(frame) {
      const eventId = frame.event_id;
      const key = frame.dedupe_key;
      return (
        (eventId !== undefined && pendingEvents.has(eventId)) ||
        (key !== undefined && dedupeKeyNamesItsEvent(frame) && pendingKeys.has(key))
      );
    },
  };
}

export type DeliveryEnvelope = Pick<
  InboundEnvelope,
  "source" | "source_session" | "payload" | "sender" | "event_id"
>;

export type RenderInboundResult = {
  readonly skip: boolean;
  readonly content: string;
  readonly startsTurn?: false;
  readonly envelope?: InboundEnvelope;
  readonly dispatchActor?: DispatchEvent["actor"];
  readonly dispatchNoticeActor?: DispatchEvent["actor"];
  readonly delivery?: DispatchDelivery;
  readonly rejectedDelivery?: DispatchDelivery;
  readonly malformedDelivery?: true;
  readonly pictures?: readonly string[];
  readonly cutItem?: CarriedItem;
  readonly payloadShownAsText?: string;
  readonly endsFollows?: readonly string[];
  readonly afterPullRequestCardShown?: () => readonly string[] | undefined;
  readonly shouldShowPullRequestCard?: () => boolean | Promise<boolean>;
  readonly pullRequestCardAtHandoff?: PullRequestCardHandoff;
  readonly releasePullRequestCard?: () => void;
  readonly discardPullRequestCard?: () => void;
  readonly pullRequestChecksEvidence?: (offered?: boolean) => PullRequestChecksEvidence | undefined;
  readonly closeWithoutFollowsWhenShown?: () => boolean;
  readonly pullRequestLifecycle?: PullRequestLifecycle;
};

export type PullRequestCardHandoff = (
  prepared: string
) => string | undefined | Promise<string | undefined>;

export function isUserTurnCandidate(
  rendered: RenderInboundResult
): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery } {
  const { delivery } = rendered;
  if (delivery === undefined) return false;
  const { target } = delivery.replyFields;
  return (
    rendered.envelope?.source === "dispatch" &&
    (delivery.resource === "message" ||
      (delivery.direct === true && target?.startsWith("session:") === true)) &&
    delivery.issueKey === null &&
    delivery.broadcastId === undefined &&
    rendered.dispatchActor?.kind === "user" &&
    (delivery.mode === "aside" || delivery.mode === "steer")
  );
}

export function isPersonsTurn(
  rendered: RenderInboundResult
): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery } {
  const isSideQuestion =
    rendered.envelope?.source === "dispatch" && rendered.delivery?.mode === "btw";
  return isSideQuestion || isUserTurnCandidate(rendered);
}

export function eventPictures(event: DispatchEvent): string[] {
  let text: string | null | undefined;
  if (event.type.startsWith("message.")) {
    const parsed = MessagePayloadSchema.safeParse(event.payload);
    text = parsed.success ? parsed.data.body : undefined;
  } else if (event.type.startsWith("comment.")) {
    const parsed = CommentPayloadSchema.safeParse(event.payload);
    text = parsed.success ? parsed.data.body : undefined;
  } else if (event.type.startsWith("ask.")) {
    const parsed = (
      event.type === "ask.edited" ? AskEditedPayloadSchema : AskPayloadSchema
    ).safeParse(event.payload);
    if (parsed.success) {
      switch (event.type) {
        case "ask.answered":
          text = parsed.data.answer?.text;
          break;
        case "ask.resolved":
          text = parsed.data.resolution?.reason;
          break;
        case "ask.opened":
        case "ask.edited":
          text = parsed.data.question;
          break;
      }
    }
  }
  return typeof text === "string" ? pictureAddresses(text) : [];
}

export interface CarriedItem {
  readonly resource: "comment" | "message";
  readonly id: string;
  readonly issueKey: string | null;
}

export function carriedItem(
  event: Pick<DispatchEvent, "type" | "issue_key"> & { readonly payload: unknown }
): CarriedItem | undefined {
  const resource =
    event.type.startsWith("comment.") || event.type.startsWith("suggestion.")
      ? ("comment" as const)
      : event.type.startsWith("message.")
        ? ("message" as const)
        : undefined;
  if (resource === undefined || !isObject(event.payload)) return undefined;
  const { id } = event.payload;
  if (typeof id !== "string" || id === "") return undefined;
  return { resource, id, issueKey: event.issue_key };
}

function payloadWasOmitted(payload: unknown): boolean {
  if (!isObject(payload)) return false;
  const { payload_omitted } = payload;
  return payload_omitted === true;
}

export function bodyWasCut(payload: unknown): boolean {
  if (!isObject(payload)) return false;
  const { body_truncated } = payload;
  return body_truncated === true || payloadWasOmitted(payload);
}

function wholeItemRoute(item: CarriedItem): string {
  return `GET /api/v1/${item.resource === "comment" ? "comments" : "messages"}/${item.id}`;
}

function carriedBodyNote(event: DispatchEvent): string | undefined {
  if (!bodyWasCut(event.payload)) return undefined;
  const what = payloadWasOmitted(event.payload)
    ? "this event carries no body: it was too large for the bus"
    : "the body is its first part only";
  const item = carriedItem(event);
  return item === undefined ? what : `${what}; read it whole with ${wholeItemRoute(item)}`;
}

export interface WholeBody {
  readonly body: string;
  readonly editedAt?: string;
  readonly mark?: string;
}

export async function wholeCarriedBody(
  client: DispatchClient,
  item: CarriedItem,
  session?: string,
  read: AsOfRead = {}
): Promise<WholeBody | undefined> {
  try {
    let posts: readonly (CommentRead["comment"] | MessageRead["message"])[];
    if (item.resource === "comment") {
      const answer = await client.getComment(
        item.id,
        read,
        undefined,
        item.issueKey === null ? session : undefined
      );
      posts = [answer.comment, ...(answer.replies ?? [])];
    } else {
      if (item.issueKey === null && session === undefined) return undefined;
      const answer =
        item.issueKey === null
          ? await client.getMessageThread(item.id, session, read)
          : await client.getMessage(item.issueKey, item.id, read);
      posts = [answer.message, ...(answer.replies ?? [])];
    }
    const post = posts.find((candidate) => candidate.id === item.id);
    if (post === undefined) return undefined;
    if (post.deleted_at != null) {
      return { body: "", mark: deletedMark(post.deleted_at, post.deleted_by) };
    }
    const body: string | undefined = post.body;
    if (body === undefined) return undefined;
    const { edited_at: editedAt } = post;
    return editedAt == null ? { body } : { body, editedAt, mark: editedMark(editedAt) };
  } catch {
    return undefined;
  }
}

export const WHOLE_BODY_TIMEOUT_MS = 10_000;

export async function renderWithWholeBody(
  rendered: RenderInboundResult,
  session: string,
  dispatch: (ms: number) => Promise<DispatchClient | undefined>,
  render: (whole: WholeBody) => RenderInboundResult
): Promise<RenderInboundResult> {
  const item = rendered.cutItem;
  if (item === undefined) return rendered;
  const client = await dispatch(WHOLE_BODY_TIMEOUT_MS).catch(() => undefined);
  const whole = client === undefined ? undefined : await wholeCarriedBody(client, item, session);
  return whole === undefined ? rendered : render(whole);
}

export function senderSession(
  envelope: Pick<DeliveryEnvelope, "source_session" | "sender">
): string | undefined {
  const stamped = envelope.sender?.session_id;
  return (
    envelope.source_session ??
    (stamped !== undefined && isLegionDaemonSession(stamped) ? stamped : undefined)
  );
}

export function senderName(
  envelope: Pick<DeliveryEnvelope, "source" | "source_session" | "sender">
): string {
  return senderSession(envelope) ?? (envelope.source || "agent");
}

export function senderLabel(envelope: DeliveryEnvelope): string {
  const sender = senderName(envelope);
  return envelope.sender?.title === undefined ? sender : `${sender} (${envelope.sender.title})`;
}

export type ReplyHint =
  | { readonly tool: string; readonly args: Readonly<Record<string, string>> }
  | { readonly command: string };

export function replyWith(envelope: DeliveryEnvelope): ReplyHint | undefined {
  if (envelope.source !== "agent" || envelope.source_session === undefined) return undefined;
  if (isLegionDaemonSession(envelope.source_session)) return undefined;
  return {
    tool: "envoy_send",
    args: {
      session_id: envelope.source_session,
      ...(envelope.event_id === undefined ? {} : { in_reply_to: envelope.event_id }),
      message: "...",
    },
  };
}

export function directReplyCommand(commentId: string): string {
  return commandLine("dispatch_comment", { reply_to: commentId, body: "..." });
}

export function messageReplyCommand(messageId: string, issueKey: string | null): string {
  return commandLine("dispatch_message", {
    ...(issueKey === null ? {} : { issue: issueKey }),
    in_reply_to: messageId,
    body: "...",
  });
}

const DISPATCH_PAYLOAD_SCHEMAS: Readonly<Record<string, z.ZodType>> = {
  "issue.created": IssuePayloadSchema,
  "issue.updated": IssuePayloadSchema,
  "issue.closed": IssuePayloadSchema,
  "artifact.created": ArtifactCreatedPayloadSchema,
  "artifact.version": ArtifactVersionPayloadSchema,
  "artifact.human_edited": ArtifactHumanEditedPayloadSchema,
  "ask.opened": AskPayloadSchema,
  "ask.anchor_refreshed": AskPayloadSchema,
  "ask.edited": AskEditedPayloadSchema,
  "ask.handed_back": AskPayloadSchema,
  "ask.asked_of": AskPayloadSchema,
  "ask.answered": AskPayloadSchema,
  "ask.resolved": AskPayloadSchema,
  "comment.created": CommentPayloadSchema,
  "comment.anchor_refreshed": CommentPayloadSchema,
  "comment.resolved": CommentPayloadSchema,
  "comment.reopened": CommentPayloadSchema,
  "comment.edited": CommentPayloadSchema,
  "comment.deleted": CommentPayloadSchema,
  "suggestion.accepted": CommentPayloadSchema,
  "suggestion.rejected": CommentPayloadSchema,
  "message.created": MessagePayloadSchema,
  "message.delivery": MessageDeliveryPayloadSchema,
  "message.answered": MessagePayloadSchema,
  "message.edited": MessagePayloadSchema,
  "message.deleted": MessagePayloadSchema,
  "child.status": ChildStatusPayloadSchema,
  "node.changed": NodeChangedPayloadSchema,
};
function topicDocument(
  topic: string | undefined
): { readonly project: string; readonly slug: string } | undefined {
  if (topic?.startsWith(DISPATCH_DOCUMENT_TOPIC_PREFIX) !== true) return undefined;
  const [project, slug] = topic.slice(DISPATCH_DOCUMENT_TOPIC_PREFIX.length).split(".", 3);
  return project !== undefined && project !== "" && slug !== undefined && slug !== ""
    ? { project, slug }
    : undefined;
}

function dispatchOwner(event: DispatchEvent, topic: string | undefined): string {
  if (event.issue_key !== null) return event.issue_key;
  const document = topicDocument(topic);
  if (document !== undefined) return `${document.project} / ${document.slug}`;
  return event.artifact_id ?? "unknown";
}

type CommentPayload = z.infer<typeof CommentPayloadSchema>;

function dispatchCommentReplyWith(
  event: DispatchEvent,
  topic: string | undefined,
  comment: CommentPayload | undefined
): ReplyHint | undefined {
  if (comment === undefined || comment.id === undefined) return undefined;

  const reply = comment.ask_id;
  const thread =
    reply === undefined || reply === null || reply === "" ? "reply_to" : "reply_to_ask";
  const threadID = thread === "reply_to" ? comment.id : String(reply);
  return threadReplyWith(
    event,
    topic,
    thread,
    threadID,
    comment.project_key,
    comment.artifact_slug
  );
}

function threadReplyWith(
  event: DispatchEvent,
  topic: string | undefined,
  thread: "reply_to" | "reply_to_ask",
  threadID: string,
  project: string | undefined,
  artifact: string | undefined
): ReplyHint | undefined {
  if (event.issue_key !== null) {
    return {
      command: commandLine("dispatch_comment", {
        issue: event.issue_key,
        [thread]: threadID,
        body: "...",
      }),
    };
  }

  if (project === undefined || project === "" || artifact === undefined || artifact === "") {
    const document = topicDocument(topic);
    [project, artifact] =
      document === undefined
        ? [event.project, event.artifact_id ?? undefined]
        : [document.project, document.slug];
  }
  if (project === undefined || project === "" || artifact === undefined || artifact === "")
    return undefined;
  return {
    command: commandLine("dispatch_comment", {
      project,
      artifact,
      [thread]: threadID,
      body: "...",
    }),
  };
}

function answerNaming(
  event: DispatchEvent,
  sessionID: string,
  envelopeTopic: string | undefined,
  topic: string | undefined
): { readonly party: string; readonly reply: ReplyHint | undefined } | undefined {
  if (event.type !== "ask.answered") return undefined;
  const ask = AskPayloadSchema.safeParse(event.payload);
  if (!ask.success || ask.data.id === undefined) return undefined;
  const named = ask.data.named_targets ?? [];
  const roles = (envelopeTopic === undefined ? [] : topicForms(envelopeTopic))
    .filter((form) => form.startsWith(ROLE_TOPIC_PREFIX))
    .map((form) => `role:${form.slice(ROLE_TOPIC_PREFIX.length)}`);
  const party = [`session:${sessionID}`, ...roles].find((candidate) => named.includes(candidate));
  if (party === undefined) return undefined;
  const document = ask.data.anchor_artifact;
  return {
    party,
    reply: threadReplyWith(
      event,
      topic,
      "reply_to_ask",
      ask.data.id,
      document?.project,
      document?.slug
    ),
  };
}

function ownsRepliedAsk(
  comment: CommentPayload | undefined,
  sessionID: string
): boolean | undefined {
  if (comment?.ask_id === undefined || comment.ask_id === null) return undefined;
  return comment.ask_sessions?.includes(sessionID);
}

function repliedAskRelation(
  event: DispatchEvent,
  comment: CommentPayload,
  owns: boolean,
  mentioned: boolean
): SessionAnswerRelation {
  if (owns) return "replied_on_your_ask";
  if (mentioned) return "mentioned_you";
  if (comment.reply_to !== undefined && comment.reply_to !== null) {
    return "replied_in_a_comment_thread";
  }
  if (
    (comment.artifact_id !== undefined && comment.artifact_id !== null) ||
    comment.anchor?.artifact_id !== undefined ||
    event.issue_key === null
  ) {
    return "commented_on_a_document";
  }
  return "commented_on_an_issue";
}

type CompactDispatchRecord = Readonly<Record<string, string | readonly string[]>>;
interface CompactDispatch {
  readonly record: CompactDispatchRecord;
  readonly askId: string | undefined;
}

function askResolutionText(
  resolution: z.infer<typeof AskPayloadSchema>["resolution"]
): string | undefined {
  if (resolution === null || resolution === undefined) return undefined;
  const kind = resolution.kind ?? "resolved";
  const reason = resolution.reason ?? "";
  const closed = reason === "" ? kind : `${kind}: ${reason}`;
  const words = dispatchWordsText(resolution.dispatch_words);
  return words === undefined ? closed : `${closed} · ${words}`;
}

function editTime(payload: unknown): { readonly edited_at?: string } {
  if (!isObject(payload)) return {};
  const { edited_at } = payload;
  return typeof edited_at === "string" ? { edited_at } : {};
}

function dispatchCompact(
  event: DispatchEvent,
  comment: CommentPayload | undefined,
  ownsAsk: boolean | undefined
): CompactDispatch | undefined {
  if (event.type === "artifact.human_edited") {
    const edit = ArtifactHumanEditedPayloadSchema.safeParse(event.payload);
    if (!edit.success) return undefined;
    return { askId: undefined, record: { edit: humanEditHead(edit.data) } };
  }
  if (event.type === "comment.created") {
    if (comment?.ask_id === undefined || comment.ask_id === null) return undefined;
    const question = dispatchAskQuestion(comment);
    return {
      askId: comment.ask_id,
      record: {
        ...(comment.id === undefined ? {} : { comment: comment.id }),
        ...editTime(comment),
        ...(question === undefined ? {} : { question }),
        reply: comment.body ?? "",
        ...(comment.ask_state === undefined ? {} : { state: comment.ask_state }),
        ...(comment.ask_waiting_on === undefined || ownsAsk === false
          ? {}
          : { waiting_on: comment.ask_waiting_on }),
      },
    };
  }
  if (!event.type.startsWith("ask.")) return undefined;
  const ask = (event.type === "ask.edited" ? AskEditedPayloadSchema : AskPayloadSchema).safeParse(
    event.payload
  );
  if (!ask.success) return undefined;
  let record: CompactDispatchRecord = { question: textHead(ask.data.question ?? "") };
  switch (event.type) {
    case "ask.opened":
    case "ask.edited": {
      const options = (ask.data.options ?? [])
        .map((option) => option.label ?? "")
        .filter((label) => label !== "");
      const quote = ask.data.anchor?.quote;
      const { project, slug } = ask.data.anchor_artifact ?? {};
      const document =
        project !== undefined && project !== "" && slug !== undefined && slug !== ""
          ? `${project}/${slug}`
          : undefined;
      const previous =
        "previous" in ask.data && ask.data.previous !== undefined
          ? textHead(ask.data.previous.question)
          : undefined;
      const under = event.type === "ask.opened" ? ask.data.under : undefined;
      record = {
        ...record,
        ...(options.length === 0 ? {} : { options }),
        ...(quote === undefined || quote === "" ? {} : { quote: textHead(quote) }),
        ...(document === undefined ? {} : { document }),
        ...(previous === undefined ? {} : { previous }),
        ...(under === undefined || under === "" ? {} : { under }),
      };
      break;
    }
    case "ask.answered": {
      const previousAnswer = ask.data.previous_answer;
      record = {
        ...record,
        answer: askAnswerText(ask.data.answer),
        ...(previousAnswer === null || previousAnswer === undefined
          ? {}
          : { previous_answer: askAnswerText(previousAnswer) }),
      };
      break;
    }
    case "ask.asked_of": {
      const handedOnBy = ask.data.asked_of_by;
      record = {
        ...record,
        asked_of: ask.data.asked_of ?? "the assignee of its issue",
        ...(handedOnBy === null || handedOnBy === undefined || handedOnBy === ""
          ? {}
          : { handed_on_by: handedOnBy }),
      };
      break;
    }
    case "ask.resolved": {
      const resolved = askResolutionText(ask.data.resolution);
      record = resolved === undefined ? record : { ...record, resolved };
      break;
    }
    default:
      break;
  }
  return { askId: ask.data.id, record };
}

function dispatchPayload(event: DispatchEvent): unknown {
  const schema = Object.hasOwn(DISPATCH_PAYLOAD_SCHEMAS, event.type)
    ? DISPATCH_PAYLOAD_SCHEMAS[event.type]
    : undefined;
  if (schema === undefined) return event.payload;
  const parsed = schema.safeParse(event.payload);
  return parsed.success ? parsed.data : event.payload;
}

const DISPATCH_BOOKKEEPING: ReadonlySet<string> = new Set([
  "deliveries",
  "mentions_decide_routes",
  "suppress_route",
  "suppressed_route",
  "suppressed_route_session_id",
  "suppressed_authors",
  "named_targets",
  "thread_logins",
  "scope_artifact_id",
  "references_changed",
  "references_changed_truncated",
  "references_changed_truncated_kinds",
  "rank",
]);

function dispatchPayloadForReader(
  event: DispatchEvent,
  sessionID: string,
  issuedAt: number | undefined,
  toReader: boolean
): unknown {
  const whole = dispatchPayload(event);
  let changedField: unknown;
  if (event.type !== "issue.created" && isObject(whole)) ({ changed: changedField } = whole);
  const changed = Array.isArray(changedField) ? changedField : [];
  const payload = withoutEmptyFields(
    whole,
    (key, item) =>
      changed.includes(key) ||
      ((key === "suggestion" || key === "forced") && item !== null && item !== undefined)
  );
  if (!isObject(payload) || Array.isArray(payload)) return payload;
  const { reply_to: replyTo, check } = payload;
  const actor: Readonly<Record<string, unknown>> = event.actor;
  const repeatsTheCard = (key: string, value: unknown): boolean => {
    switch (key) {
      case "issue_key":
        return value === event.issue_key;
      case "author":
      case "actor":
        return (
          isObject(value) &&
          Object.entries(value).every(([field, held]) => isDeepStrictEqual(held, actor[field]))
        );
      case "created_at": {
        if (typeof value !== "string") return false;
        const timestamp = Date.parse(value);
        return issuedAt !== undefined && Math.abs(timestamp - issuedAt) < 1_000;
      }
      case "thread_root_id":
      case "answers":
        return typeof replyTo === "string" && value === replyTo;
      case "target":
        return toReader && value === `session:${sessionID}`;
      case "checks":
        return event.type === "check.state_changed" && typeof check === "string";
      default:
        return DISPATCH_BOOKKEEPING.has(key);
    }
  };
  const shown: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(payload)) {
    if (!changed.includes(key) && repeatsTheCard(key, value)) continue;
    shown[key] = key === "target" && value === `session:${sessionID}` ? `you (${value})` : value;
  }
  return shown;
}

function withoutEmptyFields(
  value: unknown,
  keptWhole: (key: string, item: unknown) => boolean
): unknown {
  if (!isObject(value)) return value;
  const root = (Array.isArray(value) ? [] : {}) as Record<string, unknown>;
  const pending: [from: Readonly<Record<string, unknown>>, to: Record<string, unknown>][] = [
    [value, root],
  ];
  const placed: [holder: Record<string, unknown>, key: string, held: Record<string, unknown>][] =
    [];
  for (let next = pending.pop(); next !== undefined; next = pending.pop()) {
    const [from, to] = next;
    const inList = Array.isArray(from);
    for (const [key, item] of Object.entries(from)) {
      if (from === value && !inList && keptWhole(key, item)) {
        to[key] = item;
        continue;
      }
      const statesNothing =
        item === null ||
        item === undefined ||
        item === "" ||
        item === false ||
        (Array.isArray(item) && item.length === 0);
      if (!inList && statesNothing) continue;
      if (!isObject(item)) {
        to[key] = item;
        continue;
      }
      const copy = (Array.isArray(item) ? [] : {}) as Record<string, unknown>;
      pending.push([item, copy]);
      if (!inList && !Array.isArray(item)) placed.push([to, key, copy]);
      to[key] = copy;
    }
  }
  for (const [holder, key, held] of placed.reverse()) {
    if (Object.keys(held).length === 0) delete holder[key];
  }
  return root;
}

function dispatchAskQuestion(comment: CommentPayload | undefined): string | undefined {
  return comment?.ask_question !== undefined && comment.ask_question !== ""
    ? textHead(comment.ask_question)
    : undefined;
}

function dispatchReplyRef(
  event: DispatchEvent,
  topic: string | undefined,
  inReplyTo: string,
  comment: CommentPayload | undefined
): string {
  let kind: "ask" | "message";
  let document = topicDocument(topic);
  if (event.type.startsWith("ask.")) {
    kind = "ask";
  } else if (event.type.startsWith("message.")) {
    kind = "message";
  } else if (event.type === "comment.created") {
    if (comment === undefined || comment.ask_id === undefined || comment.ask_id === null) {
      return inReplyTo;
    }
    kind = "ask";
    const { project_key: project, artifact_slug: slug } = comment;
    if (project !== undefined && project !== "" && slug !== undefined && slug !== "") {
      document = { project, slug };
    }
  } else {
    return inReplyTo;
  }
  if (event.issue_key !== null) {
    return dispatchChildRef(dispatchIssueRef(event.issue_key), kind, inReplyTo);
  }
  if (document === undefined) return inReplyTo;
  return dispatchChildRef(dispatchDocumentRef(document.project, document.slug), kind, inReplyTo);
}

function followedThreadReason(payload: unknown): string | undefined {
  if (!isObject(payload)) return undefined;
  const { reply_to: thread } = payload;
  if (typeof thread !== "string") return undefined;
  return `you follow this thread; ${commandLine("dispatch_unfollow", { comment: thread })} leaves it`;
}

export type DispatchFrame =
  | {
      readonly event: DispatchEvent;
      readonly notify: unknown;
      readonly quiet: unknown;
      readonly followsThread: unknown;
      readonly delivery: Extract<DispatchPayloadReading, { readonly kind: "event" }>["delivery"];
    }
  | {
      readonly rejectedDelivery?: DispatchDelivery;
      readonly malformedDelivery?: true;
    };

export type DispatchEventFrame = Extract<DispatchFrame, { readonly event: DispatchEvent }>;

function isObject(value: unknown): value is Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null;
}

function withoutAttributionInputs(payload: unknown): unknown {
  if (!isObject(payload) || !("body_inputs" in payload)) return payload;
  const { body_inputs: _inputs, ...shown } = payload;
  return shown;
}

function withWholeBody(event: DispatchEvent, whole: WholeBody | undefined): DispatchEvent {
  if (whole === undefined || !isObject(event.payload)) return event;
  const { body_truncated: _cut, payload_omitted: _omitted, ...carried } = event.payload;
  const { body, editedAt } = whole;
  return {
    ...event,
    payload: { ...carried, body, ...(editedAt === undefined ? {} : { edited_at: editedAt }) },
  };
}

export function parseDispatchFrame(rawPayload: string, wholeBody?: WholeBody): DispatchFrame {
  let value: unknown;
  try {
    value = parseFrameJSON(rawPayload);
  } catch {
    return {};
  }
  const reading = readDispatchPayload(value);
  switch (reading.kind) {
    case "event": {
      const { notify, quiet, follows_thread: followsThread } = reading.wireEvent;
      return {
        event: withWholeBody(reading.event, wholeBody),
        notify,
        quiet,
        followsThread,
        delivery: reading.delivery,
      };
    }
    case "recovered": {
      const { delivery, event } = reading.failure;
      const commentDelivery = isCommentTargetedDelivery(delivery);
      const resource = commentDelivery ? "comment" : "message";
      const id = commentDelivery ? delivery.comment_id : event.payload.id;
      return {
        rejectedDelivery: {
          resource,
          id,
          attempt: delivery.attempt,
          mode: delivery.mode,
          replyFields: commentDelivery ? { target: delivery.target } : {},
          issueKey: event.issue_key,
          body: event.payload.body ?? "",
        },
        malformedDelivery: true,
      };
    }
    case "raw":
      return reading.targeted ? { malformedDelivery: true } : {};
  }
}

function privateRecordMatches(
  subject: string,
  envelope: Pick<InboundEnvelope, "source" | "topic">,
  frame: DispatchFrame
): boolean {
  const record = dispatchRecordSubjectParts(subject);
  return (
    record !== undefined &&
    envelope.source === "dispatch" &&
    (envelope.topic === subject || envelope.topic === publicForm(subject)) &&
    "event" in frame &&
    frame.delivery === undefined &&
    frame.event.project === record.project &&
    frame.event.issue_key === record.issueKey &&
    frame.event.type === record.eventType
  );
}

function tooLargeRecordNoticeMatches(subject: string, envelope: InboundEnvelope): boolean {
  if (
    dispatchRecordSubjectParts(subject) === undefined ||
    envelope.source !== "envoy" ||
    envelope.payload === undefined ||
    envelope.dedupe_key?.startsWith("envoy.too_large.") !== true
  ) {
    return false;
  }
  const names = (topic: unknown) => topic === subject || topic === publicForm(subject);
  const payload = parseFrameJSON(envelope.payload);
  if (!names(envelope.topic) || !isObject(payload)) return false;
  const { reason, original_topic: originalTopic } = payload;
  return reason === "too_large" && names(originalTopic);
}

export function inboundInterestSubject(raw: string, subject: string): string | undefined {
  if (!subject.startsWith(PRIVATE_PREFIX)) return subject;
  try {
    const envelope = InboundEnvelopeSchema.safeParse(parseFrameJSON(raw));
    if (!envelope.success || envelope.data.payload === undefined) return undefined;
    return tooLargeRecordNoticeMatches(subject, envelope.data) ||
      privateRecordMatches(subject, envelope.data, parseDispatchFrame(envelope.data.payload))
      ? publicForm(subject)
      : undefined;
  } catch {
    return undefined;
  }
}

function privateRecordRefused(envelope: InboundEnvelope, subject: string | undefined): boolean {
  const topic = subject ?? envelope.topic;
  return (
    envelope.source === "dispatch" &&
    topic?.startsWith(PRIVATE_PREFIX) === true &&
    (envelope.payload === undefined ||
      !privateRecordMatches(topic, envelope, parseDispatchFrame(envelope.payload)))
  );
}

export const INBOUND_CARD_MAX_BYTES = 1 << 20;

function encodeWithin(value: unknown, maxBytes: number): string | undefined {
  const lines: string[] = [];
  let bytes = -1;
  for (const line of encodeLines(value)) {
    bytes += Buffer.byteLength(line) + 1;
    if (bytes > maxBytes) return undefined;
    lines.push(line);
  }
  return lines.join("\n");
}

export type DispatchCardEvent = {
  readonly owner?: string;
  readonly type: string;
  readonly attempt?: number;
  readonly actor: DispatchEvent["actor"];
  readonly relation?: string;
  readonly payload?: unknown;
  readonly [compactRecordField: string]: unknown;
};

function headerActor(actor: DispatchEvent["actor"]): Readonly<Record<string, unknown>> {
  const { kind, id, act, service } = actor;
  return {
    kind,
    ...(id === undefined ? {} : { id }),
    ...(act === undefined ? {} : { act: ActorActSchema.safeParse(act).data ?? "not shown" }),
    ...(kind !== "session" || service === undefined
      ? {}
      : { service: typeof service === "string" ? service : "not shown" }),
  };
}

function dispatchCardAsText(
  record: InboundCardRecord,
  event: DispatchCardEvent,
  targetedPost: Readonly<Record<string, unknown>>,
  reason: string,
  bound: number
): string {
  let text: string | undefined;
  try {
    text = JSON.stringify(event);
  } catch {}
  const asText =
    text === undefined ? undefined : encodeWithin({ envoy: { ...record, dispatch: text } }, bound);
  if (asText !== undefined) return asText;
  const notShown = `not shown: ${reason}`;
  const owner = event.owner === undefined ? {} : { owner: event.owner };
  const header = {
    type: event.type,
    ...targetedPost,
    actor: headerActor(event.actor),
    payload: notShown,
  };
  return (
    encodeWithin({ envoy: { ...record, dispatch: { ...owner, ...header } } }, bound) ??
    encodeWithin({ envoy: { dispatch: { ...owner, ...header } } }, bound) ??
    encodeWithin({ envoy: { dispatch: header } }, bound) ??
    encode({ envoy: { dispatch: { payload: notShown } } })
  );
}

export function inboundTimestamp(milliseconds: number | undefined): string {
  if (milliseconds === undefined) return "unknown";
  const date = new Date(Math.floor(milliseconds / 1_000) * 1_000);
  return Number.isNaN(date.getTime()) ? "unknown" : date.toISOString().replace(".000Z", "Z");
}

export interface RenderInboundOptions {
  readonly skipNothing?: boolean;
  readonly late?: boolean;
  readonly namesRoleProject?: boolean;
  readonly follows?: readonly string[] | undefined;
  readonly currentFollows?: (() => readonly string[] | undefined) | undefined;
  readonly reofferChecks?: ((raw: string) => void) | undefined;
  readonly askedFollows?: readonly string[] | undefined;
  readonly followedAfter?: ((topic: string, at: number) => boolean) | undefined;
  readonly followsUnknown?: boolean | undefined;
  readonly pullRequests?: PullRequestMemory | undefined;
}

export type InboundEnvelopeReading =
  | {
      readonly kind: "envelope";
      readonly envelope: InboundEnvelope;
      readonly parseIssues: readonly string[];
    }
  | { readonly kind: "unrecognised"; readonly content: string };

function withoutPublisherAsSession(envelope: Partial<InboundEnvelope>): InboundEnvelope {
  return PUBLISHER_NAME.test(envelope.source_session ?? "")
    ? { ...envelope, source: envelope.source ?? "", source_session: undefined }
    : { ...envelope, source: envelope.source ?? "unknown" };
}

export function readInboundEnvelope(
  raw: string,
  subject?: string,
  { skipNothing = false }: RenderInboundOptions = {}
): InboundEnvelopeReading {
  let value: unknown;
  try {
    value = parseFrameJSON(raw);
  } catch {
    return {
      kind: "unrecognised",
      content: encode({
        envoy: {
          topic: subject ?? "unknown",
          unrecognised: "payload was not JSON",
          ...(skipNothing ? { text: raw } : {}),
        },
      }),
    };
  }
  const parsed = InboundEnvelopeSchema.safeParse(value);
  if (parsed.success) {
    return { kind: "envelope", envelope: withoutPublisherAsSession(parsed.data), parseIssues: [] };
  }
  const parseIssues = parsed.error.issues.map((issue) => issue.path.join(".") || "envelope");
  const tolerant = TolerantInboundEnvelopeSchema.safeParse(value);
  if (!tolerant.success) {
    const unrecognised = parseIssues.join(", ") || "envelope";
    return {
      kind: "unrecognised",
      content: encode({
        envoy: skipNothing
          ? { topic: subject ?? "unknown", unrecognised, text: raw }
          : { unrecognised },
      }),
    };
  }
  return {
    kind: "envelope",
    envelope: withoutPublisherAsSession(tolerant.data as Partial<InboundEnvelope>),
    parseIssues,
  };
}

export function topicNamesReader(topic: string | undefined, sessionID: string): boolean {
  return topic !== undefined && topicForms(topic).includes(legacyAgentSubject(sessionID));
}

export function dispatchFrameDropped(
  frame: DispatchEventFrame,
  sessionID: string,
  topic: string | undefined
): boolean {
  const quiet = frame.quiet === undefined ? frame.notify === false : frame.quiet === true;
  if (
    quiet &&
    topic?.startsWith(DISPATCH_TOPIC_PREFIX) === true &&
    perSessionForm(topic)?.session !== sessionID
  ) {
    return true;
  }
  return frame.event.actor.kind === "session" && frame.event.actor.id === sessionID;
}

export type DispatchNotice =
  | { readonly kind: "skip" }
  | { readonly kind: "notice"; readonly content: string; readonly startsTurn?: false };

function checkInChanged(type: string): boolean {
  return type === "check_in.changed";
}

function removalNamesOwner(
  event: DispatchEvent,
  topic: string | undefined,
  removed: readonly string[]
): boolean {
  const document = topicDocument(topic);
  const owner =
    event.issue_key !== null
      ? `${DISPATCH_ISSUE_TOPIC_PREFIX}${event.issue_key}`
      : document === undefined
        ? undefined
        : `${DISPATCH_DOCUMENT_TOPIC_PREFIX}${document.project}.${document.slug}`;
  return (
    owner !== undefined &&
    removed.some((name) =>
      topicForms(normalizeSubscriptionTopic(name)).some(
        (form) => form === owner || form.startsWith(`${owner}.`)
      )
    )
  );
}

function pullRequestRemovalText(topics: readonly string[], who: string): string | undefined {
  const pulls = [...new Set(topics.map(pullRequestLabel).filter((label) => label !== undefined))];
  const count = pulls.length;
  if (count === 0) return undefined;
  const listed = pulls.slice(0, 10).join(", ");
  const extra = count > 10 ? `, and ${count - 10} more` : "";
  return `${who} ended this session's follows of ${count} GitHub pull request${count === 1 ? "" : "s"}: ${listed}${extra}`;
}

export function dispatchNotice(
  event: DispatchEvent,
  sessionID: string,
  topic: string | undefined
): DispatchNotice | undefined {
  if (checkInChanged(event.type)) return { kind: "skip" };
  if (event.type === "subscription.removed") {
    const removed = SubscriptionRemovedPayloadSchema.safeParse(event.payload);
    if (!removed.success || removed.data.session_id !== sessionID) return { kind: "skip" };
    const who = removed.data.by?.id ?? "someone";
    const topics = removed.data.topics ?? [];
    const pullRequests = pullRequestRemovalText(topics, who);
    const owner = `Unsubscribed from ${dispatchOwner(event, topic)} by ${who}`;
    if (pullRequests === undefined) return { kind: "notice", content: owner };
    return removalNamesOwner(event, topic, topics)
      ? { kind: "notice", content: `${owner}\n${pullRequests}` }
      : { kind: "notice", content: pullRequests, startsTurn: false };
  }
  if (event.type === "ask.follower_added" || event.type === "ask.follower_removed") {
    const follower = AskFollowerPayloadSchema.safeParse(event.payload);
    if (!follower.success || follower.data.session_id !== sessionID) return { kind: "skip" };
    const who = follower.data.by?.id ?? "someone";
    const owner = dispatchOwner(event, topic);
    const ask = follower.data.ask_id ?? "?";
    return {
      kind: "notice",
      content:
        event.type === "ask.follower_added"
          ? `Now following ask ${ask} on ${owner} (added by ${who}): its answer and replies reach you directly; ${commandLine("dispatch_unfollow", { ask })} to stop following it.`
          : `No longer following ask ${ask} on ${owner} (removed by ${who}).`,
    };
  }
  if (event.type === "thread.follower_added" || event.type === "thread.follower_removed") {
    const follower = ThreadFollowerPayloadSchema.safeParse(event.payload);
    if (!follower.success || follower.data.session_id !== sessionID) return { kind: "skip" };
    const who = follower.data.by?.id ?? "someone";
    const owner = dispatchOwner(event, topic);
    const comment = follower.data.comment_id ?? "?";
    return {
      kind: "notice",
      content:
        event.type === "thread.follower_added"
          ? `Now following the thread of comment ${comment} on ${owner} (added by ${who}): its replies reach you directly; ${commandLine("dispatch_unfollow", { comment })} to stop following it.`
          : `No longer following the thread of comment ${comment} on ${owner} (removed by ${who}): its replies no longer reach you as its follower; a reply that mentions you still does, and so does every reply while you hold the issue's claim (dispatch claim --release ends that for later replies) or while the issue's route names you; ${commandLine("dispatch_follow", { comment })} to rejoin.`,
    };
  }
  if (event.type === "node.changed") {
    const changed = NodeChangedPayloadSchema.safeParse(event.payload);
    const nodes = changed.success ? (changed.data.nodes ?? []) : [];
    if (nodes.length > 0) {
      const issue = event.issue_key ?? dispatchOwner(event, topic);
      const actor = event.actor.id ?? "someone";
      return {
        kind: "notice",
        content: nodes
          .map((node) => nodeChangeLines(issue, actor, node, sessionID).join("\n"))
          .join("\n\n"),
      };
    }
  }
  return undefined;
}

export type DispatchEventReading = {
  readonly event: DispatchEvent;
  readonly sessionID: string;
  readonly topic: string | undefined;
  readonly comment: CommentPayload | undefined;
  readonly ownsAsk: boolean | undefined;
};

export function readDispatchEvent(
  event: DispatchEvent,
  sessionID: string,
  topic: string | undefined
): DispatchEventReading {
  const parsed =
    event.type === "comment.created" ? CommentPayloadSchema.safeParse(event.payload) : undefined;
  const comment = parsed?.success === true ? parsed.data : undefined;
  return { event, sessionID, topic, comment, ownsAsk: ownsRepliedAsk(comment, sessionID) };
}

export type TargetedDelivery = {
  readonly delivery: DispatchDelivery;
  readonly reply?: ReplyHint;
};

export function targetedDelivery(
  event: DispatchEvent,
  requested: DispatchEventFrame["delivery"]
): TargetedDelivery | undefined {
  if (requested === undefined) return undefined;
  if (event.type === "message.created") {
    const message = DispatchTargetedMessagePayloadSchema.safeParse(event.payload);
    if (!message.success || isCommentTargetedDelivery(requested)) return undefined;
    return {
      delivery: {
        resource: "message",
        id: message.data.id,
        attempt: requested.attempt,
        mode: requested.mode,
        replyFields: {},
        issueKey: event.issue_key,
        body: message.data.body,
        ...(message.data.body_truncated === true ? { bodyTruncated: true } : {}),
        ...(typeof message.data.broadcast_id === "string"
          ? { broadcastId: message.data.broadcast_id }
          : {}),
      },
      reply: {
        command: messageReplyCommand(message.data.id, event.issue_key),
      },
    };
  }
  if (event.type === "comment.created") {
    const comment = DispatchTargetedCommentPayloadSchema.safeParse(event.payload);
    if (!comment.success || !isCommentTargetedDelivery(requested)) return undefined;
    const { broadcast_id: broadcastId } = comment.data;
    const direct = isDirectPost(comment.data);
    return {
      delivery: {
        resource: "comment",
        id: requested.comment_id,
        attempt: requested.attempt,
        mode: requested.mode,
        replyFields: { target: requested.target },
        issueKey: event.issue_key,
        body: comment.data.body,
        ...(comment.data.body_truncated === true ? { bodyTruncated: true } : {}),
        ...(direct ? { direct: true as const } : {}),
        ...(typeof broadcastId === "string" ? { broadcastId } : {}),
      },
      ...(direct
        ? {
            reply: { command: directReplyCommand(requested.comment_id) },
          }
        : {}),
    };
  }
  return undefined;
}

export type DispatchReaderStanding = {
  readonly reply: ReplyHint | undefined;
  readonly relation: string | undefined;
  readonly namedAs: string | undefined;
};

export function dispatchReaderStanding(
  reading: DispatchEventReading,
  envelopeTopic: string | undefined,
  targeted: TargetedDelivery | undefined
): DispatchReaderStanding {
  const { event, sessionID, topic, comment, ownsAsk } = reading;
  let reply = targeted?.reply ?? dispatchCommentReplyWith(event, topic, comment);
  const mentioned = targeted !== undefined;
  const relation =
    ownsAsk === undefined || comment === undefined
      ? undefined
      : sessionAnswerRelationPhrase(repliedAskRelation(event, comment, ownsAsk, mentioned));
  if (ownsAsk === false && !mentioned) reply = undefined;
  const naming = answerNaming(event, sessionID, envelopeTopic, topic);
  if (naming !== undefined) reply = naming.reply;
  return { reply, relation, namedAs: naming?.party };
}

export function dispatchCardPayload(
  reading: DispatchEventReading,
  {
    correlated,
    issuedAt,
    toReader,
  }: {
    readonly correlated: boolean;
    readonly issuedAt: number | undefined;
    readonly toReader: boolean;
  }
): Readonly<Record<string, unknown>> {
  const { event, sessionID, topic, comment, ownsAsk } = reading;
  const compact = dispatchCompact(event, comment, ownsAsk);
  if (compact !== undefined) {
    return correlated || compact.askId === undefined
      ? compact.record
      : { ask: dispatchReplyRef(event, topic, compact.askId, comment), ...compact.record };
  }
  const payload = dispatchPayloadForReader(event, sessionID, issuedAt, toReader);
  return isObject(payload) && Object.keys(payload).length === 0 ? {} : { payload };
}

export function dispatchCardActor(actor: DispatchEvent["actor"]): DispatchEvent["actor"] {
  if (!("origin" in actor)) return actor;
  const { origin, ...rest } = actor;
  let title: unknown;
  if (isObject(origin)) ({ session_title: title } = origin);
  return typeof title === "string" && title !== ""
    ? { ...rest, origin: { session_title: title } }
    : rest;
}

export function dispatchPayloadSessions(reading: DispatchEventReading): readonly string[] {
  const { event, comment } = reading;
  if (event.type.startsWith("ask.")) {
    const asked = AskAuthorPayloadSchema.safeParse(event.payload);
    if (asked.success && asked.data.author.kind === "session") return [asked.data.author.id];
  }
  return comment?.ask_sessions ?? [];
}

export function dispatchCutBody(
  event: DispatchEvent,
  mark?: string
): {
  readonly bodyNote?: string;
  readonly cutItem?: CarriedItem;
} {
  const bodyNote = carriedBodyNote(event);
  if (bodyNote === undefined) return mark === undefined ? {} : { bodyNote: mark };
  const cutItem = carriedItem(event);
  return cutItem === undefined ? { bodyNote } : { bodyNote, cutItem };
}

export function humanEditTrailer(event: DispatchEvent): string {
  if (event.type !== "artifact.human_edited") return "";
  const edit = ArtifactHumanEditedPayloadSchema.safeParse(event.payload);
  return edit.success ? humanEditDiffBlock(edit.data.diff, edit.data.diff_truncated) : "";
}

export type DispatchCardContext = {
  readonly envelope: Pick<InboundEnvelope, "topic" | "in_reply_to" | "issued_at">;
  readonly sessionID: string;
  readonly topic: string | undefined;
  readonly toReader: boolean;
  readonly skipNothing: boolean;
  readonly late: boolean;
  readonly namesRoleProject: boolean;
};

export function dispatchCardContext(
  envelope: Pick<InboundEnvelope, "topic" | "in_reply_to" | "issued_at">,
  sessionID: string,
  subject: string | undefined,
  { skipNothing = false, late = false, namesRoleProject = false }: RenderInboundOptions = {}
): DispatchCardContext {
  const topic = subject ?? envelope.topic;
  return {
    envelope,
    sessionID,
    topic: topic === undefined ? undefined : publicForm(topic),
    toReader: topicNamesReader(envelope.topic, sessionID),
    skipNothing,
    late,
    namesRoleProject,
  };
}

export type DispatchEventCard = {
  readonly kind: "event";
  readonly card: DispatchCardEvent;
  readonly actor: DispatchEvent["actor"];
  readonly inReplyTo: string | undefined;
  readonly reply: ReplyHint | undefined;
  readonly delivery: DispatchDelivery | undefined;
  readonly targetedPost: Readonly<Record<string, unknown>>;
  readonly payloadSessions: readonly string[];
  readonly pictures: readonly string[];
  readonly bodyNote?: string;
  readonly cutItem?: CarriedItem;
  readonly trailer: string;
};

export function dispatchEventCard(
  frame: DispatchEventFrame,
  context: DispatchCardContext,
  bodyMark?: string
): DispatchEventCard {
  const { envelope, sessionID, topic } = context;
  const reading = readDispatchEvent(frame.event, sessionID, topic);
  const { event, comment } = reading;
  const targeted = targetedDelivery(event, frame.delivery);
  const standing = dispatchReaderStanding(reading, envelope.topic, targeted);
  const owner = dispatchOwner(event, topic);
  const why = frame.followsThread === true ? followedThreadReason(event.payload) : undefined;
  return {
    kind: "event",
    card: {
      ...(owner === "unknown" ? {} : { owner }),
      type: event.type,
      ...(targeted === undefined ? {} : { attempt: targeted.delivery.attempt }),
      actor: dispatchCardActor(event.actor),
      ...(why === undefined ? {} : { why }),
      ...(standing.relation === undefined ? {} : { relation: standing.relation }),
      ...(standing.namedAs === undefined
        ? {}
        : { named: `the answer names you (${standing.namedAs})` }),
      ...dispatchCardPayload(reading, {
        correlated: envelope.in_reply_to !== undefined,
        issuedAt: envelope.issued_at,
        toReader: context.toReader,
      }),
    },
    actor: event.actor,
    inReplyTo:
      envelope.in_reply_to === undefined
        ? undefined
        : dispatchReplyRef(event, topic, envelope.in_reply_to, comment),
    reply: standing.reply,
    delivery: targeted?.delivery,
    targetedPost:
      targeted === undefined
        ? {}
        : {
            attempt: targeted.delivery.attempt,
            [targeted.delivery.resource]: targeted.delivery.id,
            ...editTime(event.payload),
          },
    payloadSessions: dispatchPayloadSessions(reading),
    pictures: eventPictures(event),
    ...dispatchCutBody(event, bodyMark),
    trailer: humanEditTrailer(event),
  };
}

export type DispatchRendering =
  | { readonly kind: "skip" }
  | {
      readonly kind: "notice";
      readonly content: string;
      readonly actor: DispatchEvent["actor"];
      readonly startsTurn?: false;
    }
  | {
      readonly kind: "unrecognised";
      readonly rejectedDelivery?: DispatchDelivery;
      readonly malformedDelivery?: true;
    }
  | DispatchEventCard;

export function renderDispatchPayload(
  payload: string,
  context: DispatchCardContext,
  wholeBody?: WholeBody
): DispatchRendering {
  const frame = parseDispatchFrame(payload, wholeBody);
  if (!("event" in frame)) return { kind: "unrecognised", ...frame };
  const { sessionID, topic, skipNothing } = context;
  if (checkInChanged(frame.event.type)) return { kind: "skip" };
  if (!skipNothing && dispatchFrameDropped(frame, sessionID, topic)) return { kind: "skip" };
  const notice = dispatchNotice(frame.event, sessionID, topic);
  if (notice?.kind === "notice") return { ...notice, actor: frame.event.actor };
  if (notice?.kind === "skip" && !skipNothing) return notice;
  return dispatchEventCard(frame, context, wholeBody?.mark);
}

export function envelopeMessage(
  envelope: Pick<InboundEnvelope, "payload" | "payload_summary"> &
    Partial<Pick<InboundEnvelope, "source">>
): {
  readonly summary?: string;
  readonly message?: unknown;
} {
  let message: unknown;
  if (envelope.payload !== undefined && envelope.payload !== envelope.payload_summary) {
    try {
      message = parseFrameJSON(envelope.payload);
    } catch {
      message = envelope.payload;
    }
    if (envelope.source === "github") message = withoutAttributionInputs(message);
  }
  const summaryIsHead =
    typeof message === "string" &&
    envelope.payload_summary !== undefined &&
    message.startsWith(
      envelope.payload_summary.endsWith("…")
        ? envelope.payload_summary.slice(0, -1)
        : envelope.payload_summary
    );
  return {
    ...(summaryIsHead ? {} : { summary: envelope.payload_summary ?? "unknown" }),
    ...(message === undefined ? {} : { message }),
  };
}

export function foreignSessionNamed(
  envelope: Pick<InboundEnvelope, "payload" | "payload_summary" | "source_session"> &
    Partial<Pick<InboundEnvelope, "source">>,
  sessionID: string,
  payloadSessions: readonly string[],
  message?: unknown
): string | undefined {
  let scannedPayload = envelope.payload ?? "";
  if (envelope.source === "github" && envelope.payload !== undefined) {
    let parsed = message;
    if (parsed === undefined) {
      try {
        parsed = parseFrameJSON(envelope.payload);
      } catch {
        parsed = envelope.payload;
      }
    }
    scannedPayload = JSON.stringify(withoutAttributionInputs(parsed ?? envelope.payload));
  }
  for (const part of [envelope.payload_summary ?? "", scannedPayload]) {
    for (const match of part.matchAll(FOREIGN_SESSION_ID)) {
      if (
        match[0] !== envelope.source_session &&
        match[0] !== sessionID &&
        !payloadSessions.includes(match[0])
      ) {
        return match[0];
      }
    }
  }
  return undefined;
}

export type InboundCardRecord = {
  readonly to?: string;
  readonly from: string;
  readonly at: string;
  readonly id: string;
  readonly kept_at?: string;
  readonly by?: string;
  readonly urgency?: string;
  readonly expects_reply?: ExpectsReply;
  readonly re?: string;
  readonly supersedes?: string;
  readonly reply_with?: ReplyHint;
  readonly reply_role?: ReplyHint;
  readonly dispatch?: DispatchCardEvent;
  readonly topic?: string;
  readonly summary?: string;
  readonly message?: unknown;
  readonly text?: string;
  readonly body_note?: string;
  readonly note?: string;
  readonly unrecognised?: string;
  readonly ended?: string;
};

function roleAddress(claim: string, { namesRoleProject }: DispatchCardContext): string {
  if (!namesRoleProject) return `${ROLE_TOPIC_PREFIX}${claim}`;
  const { project, role } = parseRoleClaimKey(claim);
  return roleSubject(project, role);
}

export function inboundCardRecord(
  envelope: InboundEnvelope,
  context: DispatchCardContext,
  parseIssues: readonly string[],
  dispatch: Exclude<DispatchRendering, DispatchNotice> | undefined
): InboundCardRecord {
  const { sessionID } = context;
  const event = dispatch?.kind === "event" ? dispatch : undefined;
  const inReplyTo = event === undefined ? envelope.in_reply_to : event.inReplyTo;
  const message = dispatch === undefined ? envelopeMessage(envelope) : undefined;
  const foreignSession = foreignSessionNamed(
    envelope,
    sessionID,
    event?.payloadSessions ?? [],
    message?.message
  );
  const role = isLegionDaemonSession(envelope.source_session ?? "")
    ? undefined
    : envelope.sender?.roles?.[0];
  const isLateSideQuestion = context.late && event?.delivery?.mode === "btw";
  const wantsNoReply = isLateSideQuestion || envelope.expects_reply === false;
  const reply = wantsNoReply ? undefined : (event?.reply ?? replyWith(envelope));
  const sourceIssue =
    parseIssues.includes("source") || KNOWN_SOURCES.has(envelope.source)
      ? undefined
      : `source=${envelope.source}`;
  const unrecognised =
    [
      ...parseIssues,
      ...(sourceIssue === undefined ? [] : [sourceIssue]),
      ...(envelope.source === "dispatch" && event === undefined ? ["payload"] : []),
    ].join(", ") || undefined;
  return {
    ...(context.toReader ? { to: `you (${sessionID})` } : {}),
    from: senderLabel(envelope),
    at: inboundTimestamp(envelope.issued_at),
    id: envelope.event_id ?? "unknown",
    ...(envelope.kept_at === undefined ? {} : { kept_at: inboundTimestamp(envelope.kept_at) }),
    ...(envelope.expires_at === undefined ? {} : { by: inboundTimestamp(envelope.expires_at) }),
    ...(envelope.urgency === undefined ? {} : { urgency: envelope.urgency }),
    ...(envelope.expects_reply === undefined || isLateSideQuestion
      ? {}
      : { expects_reply: envelope.expects_reply }),
    ...(inReplyTo === undefined ? {} : { re: inReplyTo }),
    ...(envelope.supersedes === undefined ? {} : { supersedes: envelope.supersedes }),
    ...(reply === undefined ? {} : { reply_with: reply }),
    ...(role === undefined || wantsNoReply
      ? {}
      : {
          reply_role: {
            tool: "envoy_publish",
            args: { topic: roleAddress(role, context), message: "..." },
          },
        }),
    ...(dispatch === undefined
      ? message
      : event !== undefined
        ? { dispatch: event.card }
        : context.skipNothing
          ? {
              topic: context.topic ?? "unknown",
              summary: envelope.payload_summary ?? "unknown",
              ...(envelope.payload === undefined ? {} : { text: envelope.payload }),
            }
          : {}),
    ...(event?.bodyNote === undefined ? {} : { body_note: event.bodyNote }),
    ...(foreignSession === undefined
      ? {}
      : {
          note: `body names session ${foreignSession}; the sender is ${senderName(envelope)}`,
        }),
    ...(unrecognised === undefined ? {} : { unrecognised }),
  };
}

export function inboundCardBound(raw: string, wholeBody: string | undefined): number {
  return Math.max(
    INBOUND_CARD_MAX_BYTES,
    2 *
      (Buffer.byteLength(raw) +
        (wholeBody === undefined ? 0 : Buffer.byteLength(escapeString(wholeBody))))
  );
}

export type InboundCardText = { readonly card: string; readonly payloadShownAsText?: string };

export function encodeInboundCard(
  record: InboundCardRecord,
  payload: string | undefined,
  bound: number,
  targetedPost: DispatchEventCard["targetedPost"] = {}
): InboundCardText {
  const payloadValue = record.dispatch ?? record.message;
  let card: string | undefined;
  let payloadShownAsText: string | undefined;
  try {
    card =
      typeof payloadValue === "object" && payloadValue !== null
        ? encodeWithin({ envoy: record }, bound)
        : encode({ envoy: record });
  } catch (error) {
    if (payload === undefined || payloadValue === undefined) throw error;
    payloadShownAsText = messageFor(error);
  }
  if (card === undefined) {
    payloadShownAsText ??= `its layout is larger than the ${bound} bytes a card holds`;
    card =
      record.dispatch === undefined
        ? encode({ envoy: { ...record, message: payload } })
        : dispatchCardAsText(record, record.dispatch, targetedPost, payloadShownAsText, bound);
  }
  return payloadShownAsText === undefined ? { card } : { card, payloadShownAsText };
}

export function renderInbound(
  raw: string,
  sessionID: string,
  subject?: string,
  wholeBody?: WholeBody,
  options: RenderInboundOptions = {}
): RenderInboundResult {
  const reading = readInboundEnvelope(raw, subject, options);
  if (reading.kind === "unrecognised") return { skip: false, content: reading.content };
  const { envelope, parseIssues } = reading;
  if (privateRecordRefused(envelope, subject)) return { skip: true, content: "", envelope };
  const pullRequest = pullRequestView({
    envelope,
    subject,
    follows: options.follows,
    currentFollows: options.currentFollows,
    reofferChecks:
      options.reofferChecks === undefined ? undefined : () => options.reofferChecks?.(raw),
    askedFollows: options.askedFollows,
    followedAfter: options.followedAfter,
    followsUnknown: options.followsUnknown,
    memory: options.pullRequests ?? pullRequestMemoryOf(sessionID),
    skipNothing: options.skipNothing === true,
  });
  if (pullRequest?.kind === "skip") return { skip: true, content: "", envelope };
  const context = dispatchCardContext(envelope, sessionID, subject, options);
  const dispatch =
    envelope.source === "dispatch" && envelope.payload !== undefined
      ? renderDispatchPayload(envelope.payload, context, wholeBody)
      : undefined;
  if (dispatch?.kind === "skip") return { skip: true, content: "", envelope };
  if (dispatch?.kind === "notice") {
    const { content, startsTurn } = dispatch;
    return {
      skip: false,
      content,
      envelope,
      dispatchNoticeActor: dispatch.actor,
      ...(startsTurn === false ? { startsTurn } : {}),
    };
  }
  const event = dispatch?.kind === "event" ? dispatch : undefined;
  const unread = dispatch?.kind === "unrecognised" ? dispatch : undefined;
  const ended = pullRequest?.kind === "show" ? pullRequest.ended : undefined;
  const pullRequestLifecycle = pullRequest?.kind === "show" ? pullRequest.lifecycle : undefined;
  const closeWithoutFollowsWhenShown =
    pullRequest?.kind === "show" ? pullRequest.closeWhenShown : undefined;
  const checks = pullRequest?.kind === "checks" ? pullRequest : undefined;
  const settlement = checks?.settlement;
  const afterPullRequestCardShown = ended?.topicsWhenShown ?? settlement?.confirm;
  const encodeCard = (short: typeof checks, endedLine: string | undefined): InboundCardText =>
    encodeInboundCard(
      {
        ...inboundCardRecord(
          short === undefined ? envelope : { ...envelope, ...short.notice, payload: undefined },
          context,
          parseIssues,
          dispatch
        ),
        ...(short === undefined ? {} : { message: short.message }),
        ...(endedLine === undefined ? {} : { ended: endedLine }),
      },
      short === undefined ? envelope.payload : JSON.stringify(short.message),
      inboundCardBound(raw, wholeBody?.body),
      event?.targetedPost
    );
  const wasFull = settlement?.full() === true;
  const { card, payloadShownAsText } = encodeCard(wasFull ? undefined : checks, ended?.line);
  let current = card;
  const refreshChecks = (show: boolean): boolean => {
    if (!show) return false;
    const full = settlement?.full() === true;
    current = wasFull === full ? card : encodeCard(full ? undefined : checks, undefined).card;
    return true;
  };
  const shouldShow = () => {
    const show = settlement?.shouldShow() ?? true;
    return typeof show === "boolean" ? refreshChecks(show) : show.then(refreshChecks);
  };
  const refreshText = (prepared: string): string => {
    if (prepared === card || prepared === current) return current;
    return prepared.replace(card.slice("envoy:\n".length), () => current.slice("envoy:\n".length));
  };
  const pullRequestCardAtHandoff: PullRequestCardHandoff = (prepared) => {
    if (ended !== undefined) {
      const line = ended.lineWhenShown();
      current = line === ended.line ? card : encodeCard(undefined, line).card;
      return refreshText(prepared);
    }
    const show = shouldShow();
    if (typeof show === "boolean") return show ? refreshText(prepared) : undefined;
    return show.then((shown) => (shown ? refreshText(prepared) : undefined));
  };

  return {
    skip: false,
    get content() {
      return event === undefined || event.trailer === ""
        ? current
        : `${current}\n\n${event.trailer}`;
    },
    envelope,
    ...(event === undefined ? {} : { dispatchActor: event.actor }),
    ...(event?.delivery === undefined ? {} : { delivery: event.delivery }),
    ...(unread?.rejectedDelivery === undefined
      ? {}
      : { rejectedDelivery: unread.rejectedDelivery }),
    ...(unread?.malformedDelivery === true ? { malformedDelivery: true as const } : {}),
    ...(event === undefined || event.pictures.length === 0 ? {} : { pictures: event.pictures }),
    ...(event?.cutItem === undefined ? {} : { cutItem: event.cutItem }),
    ...(payloadShownAsText === undefined ? {} : { payloadShownAsText }),
    ...(ended === undefined ? {} : { endsFollows: ended.topics }),
    ...(ended === undefined && settlement === undefined ? {} : { pullRequestCardAtHandoff }),
    ...(afterPullRequestCardShown === undefined ? {} : { afterPullRequestCardShown }),
    ...(settlement === undefined
      ? {}
      : {
          shouldShowPullRequestCard: shouldShow,
          releasePullRequestCard: settlement.release,
          discardPullRequestCard: settlement.discard,
          pullRequestChecksEvidence: settlement.evidence,
        }),
    ...(closeWithoutFollowsWhenShown === undefined ? {} : { closeWithoutFollowsWhenShown }),
    ...(pullRequestLifecycle === undefined ? {} : { pullRequestLifecycle }),
  };
}
