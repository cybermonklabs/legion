import type {
  AnchorInput,
  AskOption,
  AskUrgency,
  CreateCommentInput,
  DeliveryCapability,
} from "@legion/contracts";
import type { CommentBodyV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type AgentMessageSource,
  type ArtifactOwner,
  agentMessageRequest,
  api,
  commentBodyRequest,
  isPreconditionFailed,
  issueMessageRequest,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { ownWords } from "../../lib/own-words";
import { newSendKey } from "../../lib/send-key";
import { loadDraftParties, loadedDraftPartyReader } from "../refs/draft-party-reader";
import { partyReferenceCandidates } from "../refs/party-references";
import {
  type Attempt,
  keyExpired,
  retriesUnderItsKey,
  SendExpiredError,
  SendStoppedError,
  stoppedErrorFor,
  stoppedNote,
  stoppedWriteNote,
  type Unseen,
  unseenUnderANewKey,
} from "../writes/keyed-write";
import { SAME_ADDRESS_SEND_WORDS, SEND_KIND_WORDS } from "../writes/write-words";
import { type CarriedBlock, textareaValue } from "./block-spans";
import type { SeededMention } from "./composer-draft";
import {
  type ComposerAnchor,
  type ComposerKind,
  type ComposerOwner,
  type ReplyTarget,
  sameAnchor,
} from "./composer-model";
import type { ComposerWords } from "./composer-words";
import { ADDRESS_WORDS, DELIVERY_COMMANDS, MOVED_SEND_WORDS } from "./send-words";

export interface SentDraft {
  readonly body: string;
  readonly replacement: string;
}

export type SaveCommentEdit = (id: string, save: () => Promise<unknown>) => Promise<unknown>;

export const saveCommentEdit: SaveCommentEdit = (_id, save) => save();

export type SentEdit = {
  readonly base?: string;
  readonly id: string;
  readonly save: SaveCommentEdit;
} & (
  | {
      readonly blocks: readonly CarriedBlock[] | undefined;
      readonly ifMatch: string;
      readonly olderBuild?: undefined;
    }
  | {
      readonly blocks?: undefined;
      readonly ifMatch?: undefined;
      readonly olderBuild: true;
    }
);

export type GuardedEdit = Extract<SentEdit, { readonly ifMatch: string }>;

export interface StatementAnchor {
  readonly artifact: string;
  readonly quote: string;
  readonly row: string;
}

export function sameStatement(
  a: StatementAnchor | undefined,
  b: StatementAnchor | undefined
): boolean {
  return a?.artifact === b?.artifact && a?.quote === b?.quote;
}

export interface SentRequest {
  readonly anchor: ComposerAnchor | undefined;
  readonly ask: {
    readonly multiple: boolean;
    readonly options: readonly AskOption[];
    readonly urgency: AskUrgency;
  };
  readonly authoredQuestion?: true;
  readonly draft: SentDraft;
  readonly edit: SentEdit | undefined;
  readonly kind: ComposerKind;
  readonly owner: ComposerOwner;
  readonly mentions?: readonly string[];
  readonly messageSource?: AgentMessageSource;
  readonly messageRoute?: true;
  readonly plainDelivery: DeliveryCapability;
  readonly pickedDelivery?: DeliveryCapability;
  readonly replyTo: ReplyTarget | null;
  readonly seeds?: readonly SeededMention[];
  readonly sendKey: string;
  readonly statement?: StatementAnchor;
  readonly trimsBody?: true;
}

export const EDIT_TRIMS_BODY = true;

export function heldSeeds(request: SentRequest | undefined): readonly SeededMention[] {
  return request?.seeds ?? [];
}

export function sendKind(
  request: Pick<SentRequest, "owner" | "replyTo"> & { readonly edit?: SentRequest["edit"] }
): keyof typeof SEND_KIND_WORDS {
  return request.edit === undefined &&
    (request.owner.kind === "session" || request.replyTo?.parentKind === "message")
    ? "message"
    : "comment";
}

export function sendMethod(request: SentRequest): WriteMethod {
  return request.edit === undefined ? "POST" : "PUT";
}

function parseDelivery(body: string): { body: string; delivery: DeliveryCapability } {
  for (const mode of ["btw", "aside"] as const) {
    const command = DELIVERY_COMMANDS[mode];
    if (body.trimEnd() === command) return { body: "", delivery: mode };
    if (body.startsWith(`${command} `))
      return { body: body.slice(command.length + 1), delivery: mode };
  }
  return { body, delivery: "steer" };
}

export interface DeliveryPlan {
  readonly body: string;
  readonly delivery: DeliveryCapability | undefined;
}

export function deliveryPlan(
  body: string,
  inherited: DeliveryCapability | undefined
): DeliveryPlan {
  const parsed = parseDelivery(body);
  const hasCommand = parsed.body !== body;
  return {
    body: inherited === undefined || !hasCommand ? body : parsed.body,
    delivery: inherited === undefined ? undefined : hasCommand ? parsed.delivery : inherited,
  };
}

export function commandWithoutTextRefusal(
  { body, delivery }: DeliveryPlan,
  { after, before }: ComposerWords["refusals"]["afterCommand"]
): string | undefined {
  return delivery !== undefined && delivery !== "steer" && ownWords(body).trim() === ""
    ? `${before}${DELIVERY_COMMANDS[delivery]}${after}`
    : undefined;
}

function sessionWords({
  draft,
  pickedDelivery,
  plainDelivery,
  replyTo,
}: Pick<SentRequest, "draft" | "pickedDelivery" | "plainDelivery" | "replyTo">): {
  readonly body: string;
  readonly delivery: DeliveryCapability;
} {
  if (pickedDelivery !== undefined) return { body: draft.body, delivery: pickedDelivery };
  const inheritedDelivery = replyTo?.thread?.delivery ?? plainDelivery;
  const plan = deliveryPlan(draft.body, inheritedDelivery);
  return { body: plan.body, delivery: plan.delivery ?? inheritedDelivery };
}

export interface DirectPost {
  readonly body: string;
  readonly delivery: DeliveryCapability;
  readonly reply_to?: string;
}

export function directPost(
  sent: Pick<SentRequest, "draft" | "pickedDelivery" | "plainDelivery" | "replyTo">
): DirectPost {
  return {
    ...sessionWords(sent),
    ...(sent.replyTo === null ? {} : { reply_to: sent.replyTo.id }),
  };
}
function sameMessage(refused: SentRequest, next: Omit<SentRequest, "sendKey">): boolean {
  if (
    refused.owner.kind !== "session" ||
    next.owner.kind !== "session" ||
    refused.owner.sessionId !== next.owner.sessionId
  ) {
    return false;
  }
  const before = directPost(refused);
  const after = directPost(next);
  return (
    before.body === after.body &&
    before.delivery === after.delivery &&
    before.reply_to === after.reply_to
  );
}

function sameOwner(a: ComposerOwner, b: ComposerOwner): boolean {
  switch (a.kind) {
    case "issue":
      return b.kind === "issue" && b.issueKey === a.issueKey;
    case "artifact":
      return b.kind === "artifact" && b.artifactId === a.artifactId;
    case "session":
      return b.kind === "session" && b.sessionId === a.sessionId;
  }
}

export type Address = Pick<SentRequest, "anchor" | "kind" | "owner" | "replyTo" | "statement"> & {
  readonly edit: { readonly id: string } | undefined;
};

export type CarriedAddress = Pick<SentRequest, "owner" | "replyTo" | "statement">;

export function sameAddress(sent: Address, next: Address): boolean {
  return (
    sameOwner(sent.owner, next.owner) &&
    sameAnchor(sent.anchor, next.anchor) &&
    (sent.anchor === undefined || sent.kind === next.kind) &&
    sameStatement(sent.statement, next.statement) &&
    sent.replyTo?.id === next.replyTo?.id &&
    sent.edit?.id === next.edit?.id
  );
}

export function artifactOwnerOf(owner: ComposerOwner): ArtifactOwner {
  switch (owner.kind) {
    case "issue":
      return { issue: owner.issueKey };
    case "artifact":
      return { project: owner.project };
    case "session":
      return { session: owner.sessionId };
  }
}

type AddressPreposition = (typeof ADDRESS_WORDS.prepositions)[number];

export function ownerWords(owner: ArtifactOwner, preposition: AddressPreposition): string {
  if ("issue" in owner) return `${preposition} ${owner.issue}`;
  if ("session" in owner) return ADDRESS_WORDS.direct;
  return `${preposition} ${ADDRESS_WORDS.document}`;
}

export function addressWords(
  { owner, replyTo }: CarriedAddress,
  preposition: AddressPreposition
): string {
  return replyTo === null ? ownerWords(artifactOwnerOf(owner), preposition) : ADDRESS_WORDS.reply;
}

export function movedSendNote(stopped: CarriedAddress): string {
  const kind = SEND_KIND_WORDS[sendKind(stopped)];
  const { anew, made, what } = MOVED_SEND_WORDS;
  return stoppedWriteNote(`${what(kind.noun)}${addressWords(stopped, "to")}`, made(kind.made), {
    anew,
    stopped: new SendStoppedError(),
  });
}

export function sameAddressSendNote(request: SentRequest, refusal: Error): string {
  const { anew, expired, recovery, twice, underKey } = SAME_ADDRESS_SEND_WORDS;
  const kind = sendKind(request);
  const { noun } = SEND_KIND_WORDS[kind];
  const place = request.owner.kind === "session" ? recovery.session : recovery.elsewhere;
  const spent = refusal instanceof SendExpiredError || keyExpired(request.sendKey, Date.now());
  const resend = spent || !retriesUnderItsKey(refusal) ? anew(noun) : underKey(noun);
  return `${spent ? `${expired} ` : ""}${resend} ${twice[kind]} ${recovery.before}${place}.`;
}

export function doubtedSendNote(refusal: Error, request: SentRequest): string | undefined {
  const { made, what } = SEND_KIND_WORDS[sendKind(request)];
  return stoppedNote({ error: refusal, method: sendMethod(request) }, what, made);
}

export class SendMovedError extends SendStoppedError {
  readonly stopped: CarriedAddress;

  constructor(stopped: CarriedAddress) {
    super(movedSendNote(stopped));
    this.name = "SendMovedError";
    this.stopped = stopped;
  }
}

export function unedited(refused: SentRequest, next: Omit<SentRequest, "sendKey">): boolean {
  return (
    refused.kind === next.kind &&
    sameAddress(refused, next) &&
    refused.draft.body === next.draft.body &&
    refused.draft.replacement === next.draft.replacement &&
    (refused.mentions ?? []).join("\n") === (next.mentions ?? []).join("\n") &&
    (next.kind !== "ask" || JSON.stringify(refused.ask) === JSON.stringify(next.ask))
  );
}

export interface RefusedRequest {
  readonly refusal: Error;
  readonly request: SentRequest;
  readonly unseen: Unseen | undefined;
}

export function requestFor(
  refused: SentRequest | undefined,
  refusal: Error | undefined,
  next: Omit<SentRequest, "sendKey">
): SentRequest {
  if (refused?.edit?.olderBuild === true) return { ...next, sendKey: newSendKey() };
  const underItsKey = refused !== undefined && retriesUnderItsKey(refusal);
  if (
    refused !== undefined &&
    (underItsKey || refused.owner.kind === "session") &&
    unedited(refused, next)
  ) {
    return underItsKey ? refused : { ...refused, sendKey: newSendKey() };
  }
  if (underItsKey && sameMessage(refused, next)) {
    return {
      ...next,
      ...(refused.messageRoute === true ? { messageRoute: true } : {}),
      messageSource: refused.messageSource,
      sendKey: refused.sendKey,
    };
  }
  return { ...next, sendKey: newSendKey() };
}

export function resentUnseen(
  { refusal, request: refused, unseen }: RefusedRequest,
  next: SentRequest
): Unseen | undefined {
  if (refusal instanceof SendMovedError) return undefined;
  if (next.sendKey === refused.sendKey) return unseen;
  return unedited(refused, next) ? unseenUnderANewKey(refusal) : undefined;
}

function anchorInputOf(
  anchor: SentRequest["anchor"],
  statement: SentRequest["statement"]
): AnchorInput | undefined {
  if (anchor === undefined)
    return statement === undefined
      ? undefined
      : { artifact: statement.artifact, quote: statement.quote };
  if (anchor.block_range !== undefined)
    return { artifact: anchor.artifact, block_range: anchor.block_range };
  if (anchor.source_snapshot !== undefined)
    return { artifact: anchor.artifact, source_snapshot: anchor.source_snapshot };
  if (anchor.mark_id !== undefined) return { artifact: anchor.artifact, mark_id: anchor.mark_id };
  return { artifact: anchor.artifact, occurrence: anchor.occurrence, quote: anchor.quote };
}

async function attempt(
  sent: SentRequest & { readonly owner: Exclude<ComposerOwner, { kind: "session" }> },
  bounds: WriteBounds
): Promise<unknown> {
  const {
    anchor,
    ask,
    draft,
    kind,
    mentions = [],
    owner,
    pickedDelivery,
    plainDelivery,
    replyTo,
    statement,
  } = sent;
  const { body, replacement } = draft;
  const selection = anchorInputOf(anchor, statement);
  if (kind === "ask") {
    const question = sentBody(sent);
    const input = {
      anchor: selection,
      ...(sent.authoredQuestion === true ? { authored_question: question } : {}),
      multiple: ask.multiple,
      options: [...ask.options],
      question,
      urgency: ask.urgency,
    };
    return owner.kind === "issue"
      ? api.createAsk(owner.issueKey, input, bounds)
      : api.createArtifactAsk(owner.artifactId, input, bounds);
  }
  const candidates = partyReferenceCandidates(body);
  const reader =
    candidates.length === 0 ? undefined : (loadedDraftPartyReader() ?? (await loadDraftParties()));
  const thread = replyTo?.thread;
  const targets = [...(thread === undefined ? [] : [thread.target]), ...mentions];
  const addressed = targets.length > 0 || reader?.draftParties(body, candidates).named === true;
  const plainMode = thread?.delivery ?? plainDelivery;
  const baseBody = kind === "suggestion" && body.trim() === "" ? "Suggested replacement." : body;
  const plan =
    !addressed || pickedDelivery === undefined
      ? deliveryPlan(baseBody, addressed ? plainMode : undefined)
      : { body: baseBody, delivery: pickedDelivery };
  const delivered = targets.length > 0 || reader?.draftParties(plan.body).named === true;
  const comment: CreateCommentInput = {
    body: plan.body,
    ...(replyTo === null
      ? {}
      : replyTo.parentKind === "ask"
        ? { ask_id: replyTo.id }
        : { reply_to: replyTo.id }),
    ...(kind === "suggestion" ? { suggestion: { replace_with: replacement } } : {}),
    ...(targets.length === 0 ? {} : { mentions: targets.map((target) => ({ target })) }),
    ...(delivered ? { delivery: plan.delivery ?? plainMode } : {}),
  };
  const input = replyTo === null ? { ...comment, anchor: selection } : comment;
  return owner.kind === "issue"
    ? api.createComment(owner.issueKey, input, bounds)
    : api.createArtifactComment(owner.artifactId, input, bounds);
}

export function readsAs(body: string, text: string): boolean {
  return textareaValue(body) === textareaValue(text);
}

export function sentBody(sent: Pick<SentRequest, "draft" | "trimsBody">): string {
  return sent.trimsBody === true ? sent.draft.body.trim() : sent.draft.body;
}

export function readsAsSent(body: string, sent: Pick<SentRequest, "draft" | "trimsBody">): boolean {
  return sent.trimsBody === true
    ? textareaValue(body).trim() === textareaValue(sent.draft.body).trim()
    : readsAs(body, sent.draft.body);
}

export function commentEditRequest(edit: GuardedEdit, body: string): WriteRequest<CommentBodyV2> {
  const { blocks, id, ifMatch } = edit;
  return commentBodyRequest(
    id,
    blocks === undefined ? { body } : { blocks: [...blocks], body },
    ifMatch
  );
}

export function editAttempt(
  edit: GuardedEdit,
  request: WriteRequest,
  sent: Pick<SentRequest, "draft" | "trimsBody">
): Attempt<unknown> {
  return (bounds) =>
    edit.save(edit.id, async () => {
      try {
        return await api.saveCommentBody(request, bounds);
      } catch (error) {
        if (!isPreconditionFailed(error)) throw error;
        const read = await api.getCommentBody(edit.id).catch(() => {
          throw stoppedErrorFor(request);
        });
        if (readsAsSent(read.answer.body, sent)) return read.answer;
        throw error;
      }
    });
}

export class KeptEditNotHeldError extends Error {
  constructor() {
    super(
      "This comment does not hold the edit an earlier version of this page kept. Nothing was sent."
    );
    this.name = "KeptEditNotHeldError";
  }
}

export class KeptEditUncheckedError extends Error {
  constructor(cause: unknown) {
    super("Couldn't read this comment to check whether the edit was saved. Nothing was sent.", {
      cause,
    });
    this.name = "KeptEditUncheckedError";
  }
}

export function waitsBesideComment(refusal: unknown): boolean {
  return isPreconditionFailed(refusal) || refusal instanceof KeptEditNotHeldError;
}

export function offeredBesideComment(request: SentRequest, refusal: unknown): boolean {
  return waitsBesideComment(refusal) || request.edit?.olderBuild === true;
}

export function checkKeptEdit(id: string, latest: string): () => Promise<CommentBodyV2> {
  return async () => {
    const read = await api.getCommentBody(id).catch((cause: unknown) => {
      throw new KeptEditUncheckedError(cause);
    });
    if (textareaValue(read.answer.body).trim() === textareaValue(latest).trim()) return read.answer;
    throw new KeptEditNotHeldError();
  };
}

export function isSessionSend(sent: SentRequest): sent is SentRequest & {
  readonly edit: undefined;
  readonly kind: Exclude<ComposerKind, "ask">;
  readonly owner: Extract<ComposerOwner, { kind: "session" }>;
} {
  return sent.owner.kind === "session" && sent.edit === undefined && sent.kind !== "ask";
}

export function keptMessageRequest(sent: SentRequest): WriteRequest | undefined {
  const { messageSource, owner, replyTo } = sent;
  if (isSessionSend(sent)) {
    return agentMessageRequest(
      sent.owner.sessionId,
      { ...sessionWords(sent), ...(replyTo === null ? {} : { in_reply_to: replyTo.id }) },
      messageSource
    );
  }
  if (replyTo?.parentKind !== "message" || owner.kind !== "issue") return undefined;
  const { thread } = replyTo;
  const plan = deliveryPlan(sent.draft.body, thread?.delivery);
  return issueMessageRequest(owner.issueKey, {
    body: plan.body,
    in_reply_to: replyTo.id,
    ...(thread === undefined ? {} : { delivery: plan.delivery, target: thread.target }),
  });
}

export function sendAttempt(sent: SentRequest, carried: WriteMethod | null): Attempt<unknown> {
  const { edit, messageSource, owner } = sent;
  if (edit !== undefined) {
    if (edit.olderBuild === true) {
      return () =>
        Promise.reject(
          new Error("An edit an earlier version of this page kept is never sent again.")
        );
    }
    return editAttempt(edit, commentEditRequest(edit, sentBody(sent)), sent);
  }
  const kept =
    sent.messageRoute === true && carried !== null ? keptMessageRequest(sent) : undefined;
  if (kept !== undefined) return (bounds) => api.send(kept, bounds);
  if (isSessionSend(sent)) {
    const { sessionId } = sent.owner;
    const post = directPost(sent);
    return (bounds) => api.createDirectPost(sessionId, post, bounds, messageSource);
  }
  if (owner.kind === "session") {
    return () => Promise.reject(new Error("The direct session channel does not support asks."));
  }
  return (bounds) => attempt({ ...sent, owner }, bounds);
}
