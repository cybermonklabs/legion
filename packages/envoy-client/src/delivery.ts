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
  perSessionForm,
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

/** A Dispatch frame that carries an event the card can show. */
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
}

/** What an inbound frame's bytes read as: the envelope, with the path of each field the strict
 *  schema refused (`parseIssues`, which the card lists as unrecognised), or the card of bytes
 *  that are no envelope. */
export type InboundEnvelopeReading =
  | {
      readonly kind: "envelope";
      readonly envelope: InboundEnvelope;
      readonly parseIssues: readonly string[];
    }
  | { readonly kind: "unrecognised"; readonly content: string };

/** `raw` read as an inbound envelope: by the strict schema, else by the tolerant one, which keeps
 *  every field it can read and names each one it could not. Bytes that are no JSON get a card
 *  that names the subject they came on (`subject`); JSON that no schema reads as an envelope gets
 *  a card that names what it lacked. Neither card holds any of the bytes' text, except for a
 *  session told every message (`skipNothing`), whose card holds the text and names the subject. */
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
  if (parsed.success) return { kind: "envelope", envelope: parsed.data, parseIssues: [] };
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
  const data = tolerant.data as Partial<InboundEnvelope>;
  return { kind: "envelope", envelope: { ...data, source: data.source ?? "unknown" }, parseIssues };
}

/** Whether `topic` is the inbox of the session `sessionID`, which names it the recipient. The
 *  session's inbox in either form, the session alone or under a project, names it: every form of
 *  such a topic holds the old one (`topicForms`), no other session's. */
export function topicNamesReader(topic: string | undefined, sessionID: string): boolean {
  return topic !== undefined && topicForms(topic).includes(legacyAgentSubject(sessionID));
}

/** Whether the session drops a Dispatch event frame, neither shown nor recorded: a frame that
 *  carries nothing to read on an owner topic (`topic`, the one the card reads) that is no
 *  per-session form of the session's own, or an event the session wrote itself. */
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

/** A Dispatch event the session drops (`skip`), or the short plain notice it reads in place of a
 *  card. */
export type DispatchNotice =
  | { readonly kind: "skip" }
  | { readonly kind: "notice"; readonly content: string };

/** The notice of a Dispatch event that only the session its payload names hears, as a short
 *  plain sentence, and that every other session drops: an unsubscribe, and the follow or leave of
 *  an ask or of a comment thread. Undefined for every other event, which the card shows. `topic`
 *  is the one the card reads the event's owner from. */
export function dispatchNotice(
  event: DispatchEvent,
  sessionID: string,
  topic: string | undefined
): DispatchNotice | undefined {
  if (event.type === "subscription.removed") {
    const removed = SubscriptionRemovedPayloadSchema.safeParse(event.payload);
    if (!removed.success || removed.data.session_id !== sessionID) return { kind: "skip" };
    const who = removed.data.by?.id ?? "someone";
    return {
      kind: "notice",
      content: `Unsubscribed from ${dispatchOwner(event, topic)} by ${who}`,
    };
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
          : `No longer following the thread of comment ${comment} on ${owner} (removed by ${who}): its replies no longer reach you as its follower; a reply that mentions you still does, every reply does while you hold the issue's claim (until you release it with dispatch claim --release), and every reply does while the issue's route names you; ${commandLine("dispatch_follow", { comment })} to rejoin.`,
    };
  }
  return undefined;
}

/** What each step of a Dispatch event's card reads beside the event: the session that reads it,
 *  the topic the card reads the event's owner from, the comment a `comment.created` event carries
 *  as its schema reads it, and whether the session owns the ask a reply in an ask's thread is in
 *  (`ownsRepliedAsk`). */
export type DispatchEventReading = {
  readonly event: DispatchEvent;
  readonly sessionID: string;
  readonly topic: string | undefined;
  readonly comment: CommentPayload | undefined;
  readonly ownsAsk: boolean | undefined;
};

/** `event` as each step of its card reads it, for the session `sessionID` on `topic`. */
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

/** A delivery a targeted Dispatch frame asks of the session, and the command that answers a
 *  targeted message or a direct post (`isDirectPost`). */
export type TargetedDelivery = {
  readonly delivery: DispatchDelivery;
  readonly reply?: ReplyHint;
};

/** The delivery a targeted Dispatch frame asks of the session (`requested`, the frame's
 *  `delivery`): a `message.created` event whose message the targeted schema reads, under a
 *  message delivery, with the `dispatch message` command that answers it, or a `comment.created`
 *  event whose comment that schema reads, under a comment delivery, with the command that answers
 *  a direct post (`directReplyCommand`). Undefined for any other event, for a frame that requests
 *  no delivery, and for a delivery of the other resource. */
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
        command: commandLine("dispatch_message", {
          ...(event.issue_key === null ? {} : { issue: event.issue_key }),
          in_reply_to: message.data.id,
          body: "...",
        }),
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

/** What a Dispatch event is to the session that reads it, and the command its card gives: why a
 *  reply in an ask's thread reached the session (`relation`, in the words its answers list gives
 *  it), the party an answer's text named the session as (`namedAs`), and the reply command. */
export type DispatchReaderStanding = {
  readonly reply: ReplyHint | undefined;
  readonly relation: string | undefined;
  readonly namedAs: string | undefined;
};

/** The standing of the session that reads `reading`'s event. `envelopeTopic` is the topic the
 *  frame was published on, which names the role an answer's forward carries (`answerNaming`), and
 *  `targeted` the delivery the frame asks of the session (`targetedDelivery`). */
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

/** What a Dispatch card lays out of its event: the compact record of an ask's event, of a reply
 *  in an ask's thread or of a person's edit (`dispatchCompact`), or else the payload as the
 *  session is shown it (`dispatchPayloadForReader`), and nothing for a payload left with no
 *  field. `correlated` is whether the envelope names the thread it continues (`in_reply_to`, the
 *  card's `re:`), `issuedAt` when Envoy issued it, and `toReader` whether the card names the
 *  session the recipient (`topicNamesReader`). */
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

/** What the card steps read once of an envelope: the fields of it a Dispatch card reads, the
 *  session that reads it, the topic the card reads a Dispatch event's owner from, whether the
 *  envelope's own topic names the reader (`topicNamesReader`), and whether the session is told
 *  every message Envoy delivers to it (`skipNothing`, `RenderInboundOptions`).
 *  `dispatchCardContext` makes one. */
export type DispatchCardContext = {
  readonly envelope: Pick<InboundEnvelope, "topic" | "in_reply_to" | "issued_at">;
  readonly sessionID: string;
  /** The subject the host read the frame on, else the envelope's own topic. */
  readonly topic: string | undefined;
  readonly toReader: boolean;
  readonly skipNothing: boolean;
};

/** The context of the card the session `sessionID` reads of `envelope`, which its host read on
 *  `subject`: the subject names the event's owner before the envelope's own topic does. */
export function dispatchCardContext(
  envelope: Pick<InboundEnvelope, "topic" | "in_reply_to" | "issued_at">,
  sessionID: string,
  subject: string | undefined,
  { skipNothing = false }: RenderInboundOptions = {}
): DispatchCardContext {
  return {
    envelope,
    sessionID,
    topic: subject ?? envelope.topic,
    toReader: topicNamesReader(envelope.topic, sessionID),
    skipNothing,
  };
}

/** A Dispatch event's card, and what the card and the host take from the event beside it. */
export type DispatchEventCard = {
  readonly kind: "event";
  /** The card's `dispatch` block. */
  readonly card: DispatchCardEvent;
  /** The event's actor whole, for the host (`dispatchActor`). */
  readonly actor: DispatchEvent["actor"];
  /** The card's `re:`: the envelope's `in_reply_to` as the ref of the thread it continues. */
  readonly inReplyTo: string | undefined;
  readonly reply: ReplyHint | undefined;
  readonly delivery: DispatchDelivery | undefined;
  /** What names the delivery on a card too small for the payload: its attempt, the id of its
   *  message or comment, and that one's edit time. */
  readonly targetedPost: Readonly<Record<string, unknown>>;
  readonly payloadSessions: readonly string[];
  readonly pictures: readonly string[];
  readonly bodyNote?: string;
  readonly cutItem?: CarriedItem;
  readonly trailer: string;
};

/** The card of the event `frame` carries, for the session `context` names, from the steps above:
 *  the delivery it requests, the reader's standing, the payload laid out, the actor, the cut body
 *  (with `bodyMark`, the mark of an edit or a delete since of a body read whole), the pictures and
 *  the trailer. */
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

/** A Dispatch envelope's payload as the card reads it: a frame the session drops (`skip`), a
 *  notice in place of a card, a payload readDispatchPayload reads no event of, or the event's
 *  card. */
export type DispatchRendering =
  | DispatchNotice
  | {
      readonly kind: "unrecognised";
      readonly rejectedDelivery?: DispatchDelivery;
      readonly malformedDelivery?: true;
    }
  | DispatchEventCard;

/** `payload`, a Dispatch envelope's payload, read for the card of the session `context` names.
 *  `wholeBody`, when given, is the body the card shows: it replaces the body of any event whose
 *  payload is an object and clears its cut markers (`withWholeBody`, `parseDispatchFrame`), and
 *  its mark of an edit or a delete since is the card's note (`dispatchCutBody`). A host passes
 *  the body of the item the event named as cut, read from the server since. A session told every
 *  message (`context.skipNothing`) drops no frame (`dispatchFrameDropped`), and reads an event
 *  whose notice is another session's (`dispatchNotice`) as the event's card. */
export function renderDispatchPayload(
  payload: string,
  context: DispatchCardContext,
  wholeBody?: WholeBody
): DispatchRendering {
  const frame = parseDispatchFrame(payload, wholeBody);
  if (!("event" in frame)) return { kind: "unrecognised", ...frame };
  const { sessionID, topic, skipNothing } = context;
  if (!skipNothing && dispatchFrameDropped(frame, sessionID, topic)) return { kind: "skip" };
  const notice = dispatchNotice(frame.event, sessionID, topic);
  if (notice?.kind === "notice" || (notice?.kind === "skip" && !skipNothing)) return notice;
  return dispatchEventCard(frame, context, wholeBody?.mark);
}

/** What the card of an envelope that brings no Dispatch event shows of its message: the payload,
 *  as the JSON it holds or else as its text, unless it is the summary itself; and the summary
 *  (`unknown` for an envelope that gives none), unless the payload's text begins with it, as a
 *  summary that is the text's head cut with `…` does. A GitHub message omits the payload's
 *  top-level `body_inputs`; an envelope that gives no source keeps every payload field. */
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

/** The first session the envelope's summary or payload names that is not its sender
 *  (`source_session`), not the session that reads it, and not one the event's own payload names
 *  (`payloadSessions`, from `dispatchPayloadSessions`); undefined when it names no such session.
 *  The card notes it beside the sender. A GitHub payload is scanned without its top-level
 *  `body_inputs`; an envelope that gives no source is scanned whole. `message`, when given,
 *  is the parsed message from `envelopeMessage`, reused instead of parsing the payload again. */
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

/** The record under a card's `envoy` key, in the order the card writes its fields. */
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
};

/** The card's record of `envelope` for the session `context` names: who sent it, when, and what
 *  it answers; the reply hints, which a sender that wants no reply gets none of; the Dispatch event
 *  the card shows (from `dispatch`, what `renderDispatchPayload` made of a Dispatch envelope's
 *  payload, undefined for an envelope that carries none), or the message of any other envelope
 *  (`envelopeMessage`); for a session told every message (`context.skipNothing`), the topic,
 *  summary and text of a Dispatch envelope whose payload shows no event; the note of a foreign
 *  session the text names (`foreignSessionNamed`); and what the card could not read: each field
 *  `parseIssues` names, a source it does not know, and the payload of a Dispatch envelope that
 *  shows no event. */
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
  const role = envelope.sender?.roles?.[0];
  const wantsNoReply = envelope.expects_reply === false;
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
          note: `body names session ${foreignSession}; the sender is ${envelope.source_session ?? "unknown"}`,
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

/** A card's text, and why it shows the payload as the text its sender sent when it does. */
export type InboundCardText = { readonly card: string; readonly payloadShownAsText?: string };

/** `record` as the card's TOON text, with the payload it lays out (its `dispatch` block or its
 *  `message`) held to `bound` (`inboundCardBound`); `payload` is the envelope's payload as its
 *  sender sent it, which the card shows in place of a layout it cannot hold, and `targetedPost`
 *  names the delivery on a card that holds not even that. */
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
  { skipNothing = false }: RenderInboundOptions = {}
): RenderInboundResult {
  const reading = readInboundEnvelope(raw, subject, { skipNothing });
  if (reading.kind === "unrecognised") return { skip: false, content: reading.content };
  const { envelope, parseIssues } = reading;
  const context = dispatchCardContext(envelope, sessionID, subject, { skipNothing });
  const dispatch =
    envelope.source === "dispatch" && envelope.payload !== undefined
      ? renderDispatchPayload(envelope.payload, context, wholeBody)
      : undefined;
  if (dispatch?.kind === "skip") return { skip: true, content: "", envelope };
  if (dispatch?.kind === "notice") return { skip: false, content: dispatch.content, envelope };
  const event = dispatch?.kind === "event" ? dispatch : undefined;
  const unread = dispatch?.kind === "unrecognised" ? dispatch : undefined;
  const { card, payloadShownAsText } = encodeInboundCard(
    inboundCardRecord(envelope, context, parseIssues, dispatch),
    envelope.payload,
    inboundCardBound(raw, wholeBody?.body),
    event?.targetedPost
  );

  return {
    skip: false,
    content: event === undefined || event.trailer === "" ? card : `${card}\n\n${event.trailer}`,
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
  };
}
