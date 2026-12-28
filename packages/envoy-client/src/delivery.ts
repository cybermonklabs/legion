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
  legacyAgentSubject,
  MessageDeliveryEventPayloadSchema as MessageDeliveryPayloadSchema,
  MessageEventPayloadSchema as MessagePayloadSchema,
  type MessageRead,
  type MessageReplyInput,
  PRIVATE_PREFIX,
  perSessionForm,
  publicForm,
  ROLE_TOPIC_PREFIX,
  readDispatchPayload,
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
import { type AsOfRead, DISPATCH_IN_PROCESS_DEADLINE_MS, DispatchClient } from "./dispatch-http";
import { dispatchChildRef, dispatchDocumentRef, dispatchIssueRef } from "./dispatch-owner";
import { pictureAddresses } from "./dispatch-pictures";
import { messageFor } from "./errors";
import { parseFrameJSON } from "./frame-json";
import { humanEditDiffBlock, humanEditHead } from "./human-edit";
import { isDirectPost } from "./inbound-card";
import { sessionAnswerRelationPhrase } from "./session-answer-relations";

const KNOWN_SOURCES: ReadonlySet<string> = new Set(ENVELOPE_SOURCES);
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
  /** A comment that no issue or document owns (`isDirectPost`). It is answered at
   *  `POST /api/v1/comments/{id}/direct-replies`, with no `target`: such a post was sent to one
   *  target alone, so its attempt number names one delivery. */
  readonly direct?: true;
};

export type DeliveryReplyArgs = Readonly<Pick<MessageReplyInput, "command_outcome">> & {
  readonly body?: string;
  readonly error?: string;
  readonly followUp?: boolean;
};

export async function postDeliveryReply(
  config: Pick<ActiveDispatchConfig, "url" | "credential">,
  sessionId: string,
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  userAgent?: string
): Promise<void> {
  const { followUp, ...reply } = result;
  const client = new DispatchClient(config.url, config.credential, fetch, {
    deadlineMs: DISPATCH_IN_PROCESS_DEADLINE_MS,
    userAgent,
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
      ...(delivery.direct === true ? { direct: true } : {}),
    }
  );
}

export interface Arrival<Message> {
  readonly message: Message;
  readonly receivedAt: number;
}

export async function* readArrivals<Message>(
  subscription: AsyncIterable<Message>,
  now: () => number = Date.now
): AsyncGenerator<Arrival<Message>, void, undefined> {
  const source = subscription[Symbol.asyncIterator]();
  const arrived: Arrival<Message>[] = [];
  let stopped: { readonly error?: unknown; readonly failed: boolean } | undefined;
  let left = false;
  let wake: (() => void) | undefined;
  const signal = () => {
    wake?.();
    wake = undefined;
  };
  void (async () => {
    try {
      for (;;) {
        const read = await source.next();
        if (read.done === true || left) break;
        arrived.push({ message: read.value, receivedAt: now() });
        signal();
      }
      stopped = { failed: false };
    } catch (error) {
      stopped = { error, failed: true };
    }
    signal();
  })();
  try {
    for (;;) {
      const next = arrived.shift();
      if (next !== undefined) {
        yield next;
        continue;
      }
      if (stopped?.failed === true) throw stopped.error;
      if (stopped !== undefined) return;
      const { promise, resolve } = Promise.withResolvers<void>();
      wake = resolve;
      await promise;
    }
  } finally {
    if (stopped === undefined) {
      left = true;
      void Promise.resolve(source.return?.()).catch(() => undefined);
    }
  }
}

export const DedupeIdentitySchema = z.object({
  event_id: z.string().min(1).optional(),
  dedupe_key: z.string().min(1).optional(),
  source: z.string().optional(),
  source_event_id: z.string().optional(),
});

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
  readonly envelope?: InboundEnvelope;
  readonly dispatchActor?: DispatchEvent["actor"];
  readonly delivery?: DispatchDelivery;
  readonly rejectedDelivery?: DispatchDelivery;
  readonly malformedDelivery?: true;
  readonly pictures?: readonly string[];
  readonly cutItem?: CarriedItem;
  readonly payloadShownAsText?: string;
};

function eventPictures(event: DispatchEvent): string[] {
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

export function senderLabel(envelope: DeliveryEnvelope): string {
  const sender = envelope.source_session ?? envelope.source ?? "unknown";
  return envelope.sender?.title === undefined ? sender : `${sender} (${envelope.sender.title})`;
}

export type ReplyHint =
  | { readonly tool: string; readonly args: Readonly<Record<string, string>> }
  | { readonly command: string };

export function replyWith(envelope: DeliveryEnvelope): ReplyHint | undefined {
  if (envelope.source !== "agent" || envelope.source_session === undefined) return undefined;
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
      record = {
        ...record,
        ...(options.length === 0 ? {} : { options }),
        ...(quote === undefined || quote === "" ? {} : { quote: textHead(quote) }),
        ...(document === undefined ? {} : { document }),
        ...(previous === undefined ? {} : { previous }),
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

type DispatchFrame =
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

function parseDispatchFrame(rawPayload: string, wholeBody?: WholeBody): DispatchFrame {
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

type DispatchCardEvent = {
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
  rendered: Readonly<Record<string, unknown>>,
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
    text === undefined
      ? undefined
      : encodeWithin({ envoy: { ...rendered, dispatch: text } }, bound);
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
    encodeWithin({ envoy: { ...rendered, dispatch: { ...owner, ...header } } }, bound) ??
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
}

export function renderInbound(
  raw: string,
  sessionID: string,
  subject?: string,
  wholeBody?: WholeBody,
  { skipNothing = false }: RenderInboundOptions = {}
): RenderInboundResult {
  let value: unknown;
  try {
    value = parseFrameJSON(raw);
  } catch {
    return {
      skip: false,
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
  const parseIssues = parsed.success
    ? []
    : parsed.error.issues.map((issue) => issue.path.join(".") || "envelope");
  let envelope: InboundEnvelope;
  if (parsed.success) {
    envelope = parsed.data;
  } else {
    const tolerant = TolerantInboundEnvelopeSchema.safeParse(value);
    if (!tolerant.success) {
      const unrecognised = parseIssues.join(", ") || "envelope";
      return {
        skip: false,
        content: encode({
          envoy: skipNothing
            ? { topic: subject ?? "unknown", unrecognised, text: raw }
            : { unrecognised },
        }),
      };
    }
    const data = tolerant.data as Partial<InboundEnvelope>;
    envelope = { ...data, source: data.source ?? "unknown" };
  }
  let dispatchEvent: DispatchCardEvent | undefined;
  let dispatchActor: DispatchEvent["actor"] | undefined;
  let dispatchIssue: string | undefined;
  let dispatchReply: ReplyHint | undefined;
  let delivery: DispatchDelivery | undefined;
  let targetedPost: Readonly<Record<string, unknown>> = {};
  let rejectedDelivery: DispatchDelivery | undefined;
  let malformedDelivery = false;
  let pictures: string[] = [];
  let bodyNote: string | undefined;
  let cutItem: CarriedItem | undefined;
  let inReplyTo = envelope.in_reply_to;
  let payloadSessions: readonly string[] = [];
  let trailer = "";
  const at = inboundTimestamp(envelope.issued_at);
  const toReader =
    envelope.topic !== undefined &&
    topicForms(envelope.topic).includes(legacyAgentSubject(sessionID));
  const dispatchRendered = envelope.source === "dispatch" && envelope.payload !== undefined;
  if (envelope.source === "dispatch") {
    const physicalTopic = subject ?? envelope.topic;
    const privateRecord = physicalTopic?.startsWith(PRIVATE_PREFIX) === true;
    const topic = physicalTopic === undefined ? undefined : publicForm(physicalTopic);
    if (envelope.payload === undefined) {
      if (privateRecord) return { skip: true, content: "", envelope };
      dispatchIssue = "payload";
    } else {
      const frame = parseDispatchFrame(envelope.payload, wholeBody);
      if (
        privateRecord &&
        physicalTopic !== undefined &&
        !privateRecordMatches(physicalTopic, envelope, frame)
      ) {
        return { skip: true, content: "", envelope };
      }
      if ("event" in frame) {
        const quiet = frame.quiet === undefined ? frame.notify === false : frame.quiet === true;
        if (
          !skipNothing &&
          quiet &&
          topic?.startsWith(DISPATCH_TOPIC_PREFIX) === true &&
          perSessionForm(topic)?.session !== sessionID
        ) {
          return { skip: true, content: "", envelope };
        }
        if (
          !skipNothing &&
          frame.event.actor.kind === "session" &&
          frame.event.actor.id === sessionID
        ) {
          return { skip: true, content: "", envelope };
        }
        if (frame.event.type === "subscription.removed") {
          const removed = SubscriptionRemovedPayloadSchema.safeParse(frame.event.payload);
          if (removed.success && removed.data.session_id === sessionID) {
            const who = removed.data.by?.id ?? "someone";
            return {
              skip: false,
              content: `Unsubscribed from ${dispatchOwner(frame.event, topic)} by ${who}`,
              envelope,
            };
          }
          if (!skipNothing) return { skip: true, content: "", envelope };
        }
        if (
          frame.event.type === "ask.follower_added" ||
          frame.event.type === "ask.follower_removed"
        ) {
          const follower = AskFollowerPayloadSchema.safeParse(frame.event.payload);
          if (follower.success && follower.data.session_id === sessionID) {
            const who = follower.data.by?.id ?? "someone";
            const owner = dispatchOwner(frame.event, topic);
            const ask = follower.data.ask_id ?? "?";
            return {
              skip: false,
              content:
                frame.event.type === "ask.follower_added"
                  ? `Now following ask ${ask} on ${owner} (added by ${who}): its answer and replies reach you directly; ${commandLine("dispatch_unfollow", { ask })} to stop following it.`
                  : `No longer following ask ${ask} on ${owner} (removed by ${who}).`,
              envelope,
            };
          }
          if (!skipNothing) return { skip: true, content: "", envelope };
        }
        if (
          frame.event.type === "thread.follower_added" ||
          frame.event.type === "thread.follower_removed"
        ) {
          const follower = ThreadFollowerPayloadSchema.safeParse(frame.event.payload);
          if (follower.success && follower.data.session_id === sessionID) {
            const who = follower.data.by?.id ?? "someone";
            const owner = dispatchOwner(frame.event, topic);
            const comment = follower.data.comment_id ?? "?";
            return {
              skip: false,
              content:
                frame.event.type === "thread.follower_added"
                  ? `Now following the thread of comment ${comment} on ${owner} (added by ${who}): its replies reach you directly; ${commandLine("dispatch_unfollow", { comment })} to stop following it.`
                  : `No longer following the thread of comment ${comment} on ${owner} (removed by ${who}): its replies no longer reach you as its follower; a reply that mentions you still does, every reply does while you hold the issue's claim (until you release it with dispatch claim --release), and every reply does while the issue's route names you; ${commandLine("dispatch_follow", { comment })} to rejoin.`,
              envelope,
            };
          }
          if (!skipNothing) return { skip: true, content: "", envelope };
        }
        const comment =
          frame.event.type === "comment.created"
            ? CommentPayloadSchema.safeParse(frame.event.payload)
            : undefined;
        const commentPayload = comment?.success === true ? comment.data : undefined;
        const ownsAsk = ownsRepliedAsk(commentPayload, sessionID);
        const compact = dispatchCompact(frame.event, commentPayload, ownsAsk);
        payloadSessions = commentPayload?.ask_sessions ?? [];
        if (frame.event.type.startsWith("ask.")) {
          const asked = AskAuthorPayloadSchema.safeParse(frame.event.payload);
          if (asked.success && asked.data.author.kind === "session") {
            payloadSessions = [asked.data.author.id];
          }
        }
        if (inReplyTo !== undefined) {
          inReplyTo = dispatchReplyRef(frame.event, topic, inReplyTo, commentPayload);
        }
        dispatchReply = dispatchCommentReplyWith(frame.event, topic, commentPayload);
        if (frame.event.type === "message.created") {
          const message = DispatchTargetedMessagePayloadSchema.safeParse(frame.event.payload);
          const requested = frame.delivery;
          if (message.success && requested !== undefined && !isCommentTargetedDelivery(requested)) {
            delivery = {
              resource: "message",
              id: message.data.id,
              attempt: requested.attempt,
              mode: requested.mode,
              replyFields: {},
              issueKey: frame.event.issue_key,
              body: message.data.body,
              ...(message.data.body_truncated === true ? { bodyTruncated: true } : {}),
              ...(typeof message.data.broadcast_id === "string"
                ? { broadcastId: message.data.broadcast_id }
                : {}),
            };
            dispatchReply = {
              command: messageReplyCommand(message.data.id, frame.event.issue_key),
            };
          }
        } else if (frame.event.type === "comment.created") {
          const comment = DispatchTargetedCommentPayloadSchema.safeParse(frame.event.payload);
          const requested = frame.delivery;
          if (comment.success && requested !== undefined && isCommentTargetedDelivery(requested)) {
            const { broadcast_id: broadcastId } = comment.data;
            const direct = isDirectPost(comment.data);
            delivery = {
              resource: "comment",
              id: requested.comment_id,
              attempt: requested.attempt,
              mode: requested.mode,
              replyFields: { target: requested.target },
              issueKey: frame.event.issue_key,
              body: comment.data.body,
              ...(comment.data.body_truncated === true ? { bodyTruncated: true } : {}),
              ...(direct ? { direct: true as const } : {}),
              ...(typeof broadcastId === "string" ? { broadcastId } : {}),
            };
            if (direct) {
              dispatchReply = { command: directReplyCommand(requested.comment_id) };
            }
          }
        }
        const mentioned = delivery !== undefined;
        const relation =
          ownsAsk === undefined || commentPayload === undefined
            ? undefined
            : sessionAnswerRelationPhrase(
                repliedAskRelation(frame.event, commentPayload, ownsAsk, mentioned)
              );
        if (ownsAsk === false && !mentioned) dispatchReply = undefined;
        const naming = answerNaming(frame.event, sessionID, envelope.topic, topic);
        if (naming !== undefined) dispatchReply = naming.reply;
        const compactRecord =
          compact === undefined
            ? undefined
            : inReplyTo !== undefined || compact.askId === undefined
              ? compact.record
              : {
                  ask: dispatchReplyRef(frame.event, topic, compact.askId, commentPayload),
                  ...compact.record,
                };
        const payload =
          compactRecord === undefined
            ? dispatchPayloadForReader(frame.event, sessionID, envelope.issued_at, toReader)
            : undefined;
        let actor: DispatchEvent["actor"] = frame.event.actor;
        if ("origin" in frame.event.actor) {
          const { origin, ...rest } = frame.event.actor;
          let title: unknown;
          if (isObject(origin)) ({ session_title: title } = origin);
          actor =
            typeof title === "string" && title !== ""
              ? { ...rest, origin: { session_title: title } }
              : rest;
        }
        const owner = dispatchOwner(frame.event, topic);
        const why =
          frame.followsThread === true ? followedThreadReason(frame.event.payload) : undefined;
        dispatchEvent = {
          ...(owner === "unknown" ? {} : { owner }),
          type: frame.event.type,
          ...(delivery === undefined ? {} : { attempt: delivery.attempt }),
          actor,
          ...(why === undefined ? {} : { why }),
          ...(relation === undefined ? {} : { relation }),
          ...(naming === undefined ? {} : { named: `the answer names you (${naming.party})` }),
          ...(compactRecord ??
            (isObject(payload) && Object.keys(payload).length === 0 ? {} : { payload })),
        };
        if (delivery !== undefined) {
          targetedPost = {
            attempt: delivery.attempt,
            [delivery.resource]: delivery.id,
            ...editTime(frame.event.payload),
          };
        }
        dispatchActor = frame.event.actor;
        bodyNote = carriedBodyNote(frame.event) ?? wholeBody?.mark;
        if (bodyWasCut(frame.event.payload)) cutItem = carriedItem(frame.event);
        pictures = eventPictures(frame.event);
        if (frame.event.type === "artifact.human_edited") {
          const edit = ArtifactHumanEditedPayloadSchema.safeParse(frame.event.payload);
          if (edit.success) trailer = humanEditDiffBlock(edit.data.diff, edit.data.diff_truncated);
        }
      } else {
        if (privateRecord) return { skip: true, content: "", envelope };
        dispatchIssue = "payload";
        rejectedDelivery = frame.rejectedDelivery;
        malformedDelivery = frame.malformedDelivery === true;
      }
    }
  }

  let parsedPayload: unknown;
  if (
    !dispatchRendered &&
    envelope.payload !== undefined &&
    (envelope.source === "github" || envelope.payload !== envelope.payload_summary)
  ) {
    try {
      parsedPayload = parseFrameJSON(envelope.payload);
    } catch {
      parsedPayload = envelope.payload;
    }
    if (envelope.source === "github") parsedPayload = withoutAttributionInputs(parsedPayload);
  }

  const payloadSummary = envelope.payload_summary ?? "unknown";
  const message =
    !dispatchRendered &&
    envelope.payload !== undefined &&
    envelope.payload !== envelope.payload_summary
      ? parsedPayload
      : undefined;
  const summaryIsHead =
    typeof message === "string" &&
    envelope.payload_summary !== undefined &&
    message.startsWith(
      envelope.payload_summary.endsWith("…")
        ? envelope.payload_summary.slice(0, -1)
        : envelope.payload_summary
    );
  let foreignSession: string | undefined;
  const scannedPayload =
    envelope.source === "github" && envelope.payload !== undefined
      ? JSON.stringify(withoutAttributionInputs(parsedPayload ?? envelope.payload))
      : (envelope.payload ?? "");
  for (const part of [envelope.payload_summary ?? "", scannedPayload]) {
    for (const match of part.matchAll(FOREIGN_SESSION_ID)) {
      if (
        match[0] !== envelope.source_session &&
        match[0] !== sessionID &&
        !payloadSessions.includes(match[0])
      ) {
        foreignSession = match[0];
        break;
      }
    }
    if (foreignSession !== undefined) break;
  }
  const role = envelope.sender?.roles?.[0];
  const wantsNoReply = envelope.expects_reply === false;
  const reply = wantsNoReply ? undefined : (dispatchReply ?? replyWith(envelope));
  const sourceIssue =
    parseIssues.includes("source") || KNOWN_SOURCES.has(envelope.source)
      ? undefined
      : `source=${envelope.source}`;
  const unrecognised =
    [
      ...parseIssues,
      ...(sourceIssue === undefined ? [] : [sourceIssue]),
      ...(dispatchIssue === undefined ? [] : [dispatchIssue]),
    ].join(", ") || undefined;
  const rendered = {
    ...(toReader ? { to: `you (${sessionID})` } : {}),
    from: senderLabel(envelope),
    at,
    id: envelope.event_id ?? "unknown",
    ...(envelope.kept_at === undefined ? {} : { kept_at: inboundTimestamp(envelope.kept_at) }),
    ...(envelope.expires_at === undefined ? {} : { by: inboundTimestamp(envelope.expires_at) }),
    ...(envelope.urgency === undefined ? {} : { urgency: envelope.urgency }),
    ...(envelope.expects_reply === undefined ? {} : { expects_reply: envelope.expects_reply }),
    ...(inReplyTo === undefined ? {} : { re: inReplyTo }),
    ...(envelope.supersedes === undefined ? {} : { supersedes: envelope.supersedes }),
    ...(reply === undefined ? {} : { reply_with: reply }),
    ...(role === undefined || wantsNoReply
      ? {}
      : {
          reply_role: {
            tool: "envoy_publish",
            args: { topic: `notifications.role.${role}`, message: "..." },
          },
        }),
    ...(dispatchRendered
      ? dispatchEvent !== undefined
        ? { dispatch: dispatchEvent }
        : skipNothing
          ? {
              topic: subject ?? envelope.topic ?? "unknown",
              summary: payloadSummary,
              text: envelope.payload,
            }
          : {}
      : {
          ...(summaryIsHead ? {} : { summary: payloadSummary }),
          ...(message === undefined ? {} : { message }),
        }),
    ...(bodyNote === undefined ? {} : { body_note: bodyNote }),
    ...(foreignSession === undefined
      ? {}
      : {
          note: `body names session ${foreignSession}; the sender is ${envelope.source_session ?? "unknown"}`,
        }),
    ...(unrecognised === undefined ? {} : { unrecognised }),
  };

  const payloadValue = dispatchRendered ? dispatchEvent : message;
  const cardBound = Math.max(
    INBOUND_CARD_MAX_BYTES,
    2 *
      (Buffer.byteLength(raw) +
        (wholeBody === undefined ? 0 : Buffer.byteLength(escapeString(wholeBody.body))))
  );
  let card: string | undefined;
  let payloadShownAsText: string | undefined;
  try {
    card =
      typeof payloadValue === "object" && payloadValue !== null
        ? encodeWithin({ envoy: rendered }, cardBound)
        : encode({ envoy: rendered });
  } catch (error) {
    if (envelope.payload === undefined || payloadValue === undefined) throw error;
    payloadShownAsText = messageFor(error);
  }
  if (card === undefined) {
    payloadShownAsText ??= `its layout is larger than the ${cardBound} bytes a card holds`;
    card =
      dispatchEvent === undefined
        ? encode({ envoy: { ...rendered, message: envelope.payload } })
        : dispatchCardAsText(rendered, dispatchEvent, targetedPost, payloadShownAsText, cardBound);
  }

  return {
    skip: false,
    content: trailer === "" ? card : `${card}\n\n${trailer}`,
    envelope,
    ...(dispatchActor === undefined ? {} : { dispatchActor }),
    ...(delivery === undefined ? {} : { delivery }),
    ...(rejectedDelivery === undefined ? {} : { rejectedDelivery }),
    ...(malformedDelivery ? { malformedDelivery: true as const } : {}),
    ...(pictures.length === 0 ? {} : { pictures }),
    ...(cutItem === undefined ? {} : { cutItem }),
    ...(payloadShownAsText === undefined ? {} : { payloadShownAsText }),
  };
}
