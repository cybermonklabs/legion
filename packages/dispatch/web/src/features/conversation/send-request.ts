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
import type {
  AnchorInput,
  AskOption,
  AskUrgency,
  CreateCommentInput,
  DeliveryCapability,
} from "../../api/types";
import { newSendKey } from "../../lib/send-key";
import { draftParties } from "../refs/party-references";
import { ownWords } from "../threads/quote-reply";
import {
  keyExpired,
  retriesUnderItsKey,
  SendExpiredError,
  SendStoppedError,
  stoppedWriteNote,
  unkeyedStoppedError,
} from "../writes/keyed-write";
import { SAME_ADDRESS_SEND_WORDS, SEND_KIND_WORDS } from "../writes/write-words";
import { type CarriedBlock, textareaValue } from "./block-spans";
import type { SeededMention } from "./composer-draft";
import type { ComposerAnchor, ComposerKind, ComposerOwner, ReplyTarget } from "./composer-model";
import type { ComposerWords } from "./composer-words";
import { ADDRESS_WORDS, DELIVERY_COMMANDS, MOVED_SEND_WORDS } from "./send-words";

/** A send's own copy of the draft, taken when it starts: what the request is built from, and
 *  what a refusal hands back. Who it addresses is in its text, written there as a reference
 *  (R4), so there is nothing beside the words to keep in step with them. */
export interface SentDraft {
  readonly body: string;
  readonly replacement: string;
}

/** Saves an edit of comment `id` as its host wraps a save: it marks the comment saving while the
 *  save is out, and reads its list again once it lands. `save` makes the one request the save is
 *  (`commentEditRequest`), with the precondition its press read and the body and block ids it
 *  wrote, which the host neither sees nor can move (`WriteSpec.write`); the host answers what
 *  `save` answers, or rejects as it does. */
export type SaveCommentEdit = (id: string, save: () => Promise<unknown>) => Promise<unknown>;

/** The save of an edit whose host gave the composer none, and the one a send restored after a
 *  reload saves through (`held-sends.ts`), the host that gave the page its own being gone: the
 *  request alone. */
export const saveCommentEdit: SaveCommentEdit = (_id, save) => save();

/**
 * A comment edit as a send holds it: the comment it saves (`id`), the body it was written over as
 * the editor showed it at the press (`base`), and the host's save it goes through (`save`); and
 * either what the save sends beside the body - the ETag of the body the editor read, sent as
 * `If-Match`, and the block ids it carried at that revision - or, for an edit a build that saved
 * edits over `PATCH /api/v1/comments/{id}` kept, that it is never saved again (`olderBuild`).
 */
export type SentEdit = {
  /** The comment's body the edit was written over, as the editor last saw it at the press: a
   *  refused edit is put back in its editor only while the comment still holds this body, or
   *  reads as the edit would save it (`useKeptDrafts`'s `changedUnder`). Undefined in a send kept
   *  by a build that kept none, which is offered beside the comment as one written over another
   *  body is. A save Dispatch refused because another save changed the comment since (409
   *  `PRECONDITION_FAILED`) is offered beside the comment whatever body the page holds, unless
   *  the comment reads as the edit would save it. */
  readonly base?: string;
  readonly id: string;
  readonly save: SaveCommentEdit;
} & (
  | {
      /** The block ids the editor carried through the edit, each with where its block starts in
       *  the body the save sends, at the revision `ifMatch` names (`editBlocks`); undefined where
       *  it followed none, and Dispatch then keeps each block's id by its text. */
      readonly blocks: readonly CarriedBlock[] | undefined;
      /** The ETag of the comment's body the editor read (`GET /api/v2/comments/{id}/body`), which
       *  the save sends as `If-Match` (`commentEditRequest`), so Dispatch writes it only while
       *  the comment holds the body the edit was made over. Worked out at the press and kept with
       *  the send across a reload, so every attempt of it, its Retry and a reload's send the same
       *  precondition, and none reads one afresh. */
      readonly ifMatch: string;
      readonly olderBuild?: undefined;
    }
  | {
      readonly blocks?: undefined;
      readonly ifMatch?: undefined;
      /** Set where a build that saved edits over `PATCH /api/v1/comments/{id}` kept the edit
       *  (`held-sends.ts`): that route holds no edit to the body it was made over, whatever the
       *  request carried beside the body, so the edit is never sent again, under its key, a new
       *  one or any route, and each attempt only reads the comment (`checkKeptEdit`). */
      readonly olderBuild: true;
    }
);

/** An edit whose save goes out: one held to the body its editor read (`SentEdit.ifMatch`). */
export type GuardedEdit = Extract<SentEdit, { readonly ifMatch: string }>;

/**
 * A statement of the issue's spec (one of its `requirement` blocks) that a comment is on, as the
 * issue page's box writes it: the document (its id or slug) and the statement's whole words, with
 * no occurrence and no mark, and the statement's row on the page. The server finds those words in
 * the document and anchors the comment to the lowest block that holds them, which for a statement
 * of one paragraph is that paragraph, and refuses words the document holds twice. No composer
 * holds it as its own anchor (`ComposerAnchor`): the host names it, and the send carries it beside
 * the composer's anchor (`SentRequest.statement`).
 */
export interface StatementAnchor {
  readonly artifact: string;
  readonly quote: string;
  /** The statement's row in the issue page's outline, its node id `<slug>#b-<block id>`: the row
   *  the comment lands under once it is sent (`Landing.under`). A held send keeps it with the
   *  rest, so a box that mounts again over the send - after a reload, or after the reader left
   *  the issue - lands there too. It is the page's own: the anchor the server is sent names the
   *  document and the words alone (`attempt`). */
  readonly row: string;
}

/** Whether two sends or drafts are on the same statement - the same document and the same words,
 *  which are what the server places a comment by - or both on none. */
export function sameStatement(
  a: StatementAnchor | undefined,
  b: StatementAnchor | undefined
): boolean {
  return a?.artifact === b?.artifact && a?.quote === b?.quote;
}

/** Whether `a` and `b` name the same words of the same document: the same mark, or, where neither
 *  names one (a closed issue's document, which takes no mark), the same quote at the same reading
 *  of it. A composer with no anchor has none on either side. A kind switch writes the mark again
 *  under a new id, and the margin re-addresses that compose to it, so a draft the compose keeps
 *  is kept under the anchor it shows when it goes. */
export function sameAnchor(a: ComposerAnchor | undefined, b: ComposerAnchor | undefined): boolean {
  if (a === undefined || b === undefined) return a === b;
  return (
    a.artifact === b.artifact &&
    a.mark_id === b.mark_id &&
    (a.mark_id !== undefined || (a.quote === b.quote && a.occurrence === b.occurrence))
  );
}

/**
 * A send, whole, as it stood when Send started it: where it goes (the owner, the reply it answers,
 * its kind and anchor), what it carries (the draft and an ask's fields), and, for an edit, which
 * comment it saves and how. TanStack gives a pending mutation each new render's options and calls
 * `mutationFn` only once `onMutate` has resolved, so a request read from the latest render follows
 * whatever changed in Send's own task - a host's Reply or issue pick, a kind switch, a newer
 * anchor. Built from this value alone, the request is the one the reader sent, in every host,
 * whether or not the host holds its own controls while the send is out.
 */
export interface SentRequest {
  readonly anchor: ComposerAnchor | undefined;
  readonly ask: {
    readonly multiple: boolean;
    readonly options: readonly AskOption[];
    readonly urgency: AskUrgency;
  };
  readonly draft: SentDraft;
  readonly edit: SentEdit | undefined;
  readonly kind: ComposerKind;
  readonly owner: ComposerOwner;
  /** Targets the post mentions beside its body's own, in the request's `mentions`, so a leading
   *  `/btw` stays the body's first word: the recipients the Inbox's compose dialog names on an
   *  issue comment. Absent from every other send. */
  readonly mentions?: readonly string[];
  /** The original press's source, used when a Retry or a reload builds a request from this detail. */
  readonly messageSource?: AgentMessageSource;
  /** Set on a send to a session, or a reply in an issue's message thread, that an open tab of the
   *  build before this one kept: that build made it on a message route, so where its key has
   *  carried a request it goes on that route again, rebuilt from this record
   *  (`keptMessageRequest`), and its key answers with the first post; where its key has carried
   *  nothing it goes on the comment routes, as every send of this build does (`sendAttempt`). */
  readonly messageRoute?: true;
  /** The mode a message with no delivery command goes in when it answers no thread: `steer` for
   *  every send of this build, and, for a send the build before kept, the mode that build read
   *  from the addressed sessions' capabilities. */
  readonly plainDelivery: DeliveryCapability;
  /** A mode the reader picked outright. A direct message or a comment goes as written in that
   *  mode, with no `/btw` or `/aside` at its start read as a command. */
  readonly pickedDelivery?: DeliveryCapability;
  readonly replyTo: ReplyTarget | null;
  /** The mentions the issue page's box wrote in front of the draft for the reply it answers and
   *  that still open it as the reader left it (`openingSeeds`), each the party and the link
   *  written for it (`partyMention`); absent where none do, and from every other send. What the
   *  reader writes over a refusal keeps them as the box then holds them (`HeldSends.keep`), and
   *  the reader's own move off the reply carries the send with none (`HeldSends.carry`). A box
   *  that mounts again over the held send - after a reload, or after the reader left the issue -
   *  takes these back out when the reply ends or moves, as the box that wrote them would, and
   *  never a link the reader wrote. They are the page's own: no request carries them
   *  (`attempt`). */
  readonly seeds?: readonly SeededMention[];
  /** The key that names this send to Dispatch (`Idempotency-Key`), so that every attempt of it,
   *  and a reload's, is that one write there. Minted when Send builds the request, and kept by a
   *  Retry of a send that ended without Dispatch's verdict (`requestFor`). */
  readonly sendKey: string;
  /** The statement a comment with no reply is on, where the issue page's box aims at one
   *  (`StatementAnchor`); absent from every other send. A send that carries one carries no
   *  `anchor` of its own. */
  readonly statement?: StatementAnchor;
  /** Set on an edit, which this build sends trimmed, as the build before it does
   *  (`composeRequest`), and on any send the build before kept, which sent an ask's question
   *  trimmed too: every attempt of it sends and compares them trimmed, so the block offsets it
   *  keeps point into the body it saves (`sentBody`, `readsAsSent`). Any other send has none,
   *  and its kept record says so (`HeldSends`, `asWritten`); so has an edit a later build kept
   *  marked as written, which goes as written. */
  readonly trimsBody?: true;
}

/** The trim rule of every edit this build makes (`SentRequest.trimsBody`): an edit goes trimmed,
 *  its blocks measured in the trimmed text, as the build before this one sends it, since that
 *  build makes a save this page kept again from its record after a reload in the same tab - a
 *  rollback, or a page of it served during the roll - trimmed, with the ids the record keeps. An
 *  ask goes as written: that build sends an ask that went out again as the request it went out
 *  as. A release may send edits as written again once its rollback target resumes a held edit
 *  marked as written without trimming it, as this build does (`HeldSends`, `asWritten`): so a
 *  release whose rollback target is this build may. Read by the composer's request
 *  (`composeRequest`) and by the kept drafts that weigh an edit's text against the comment
 *  (`useKeptDrafts`); the block offsets `carriedBlocks` measures assume the trimmed text, so a
 *  release that sends edits as written measures them in that text too. */
export const EDIT_TRIMS_BODY = true;

/** The mentions the issue page's box wrote for the reply `request` answers (`SentRequest.seeds`),
 *  which a box over that held send takes out when the reply ends or moves; none where it holds no
 *  send. One the box let go of answers no reply and holds none, its mentions taken out of the
 *  draft as it went (`HeldSends.carry`). */
export function heldSeeds(request: SentRequest | undefined): readonly SeededMention[] {
  return request?.seeds ?? [];
}

/** What `request` is in the reader's words (`SEND_KIND_WORDS`): a message where it goes to a
 *  session or answers a message, and a comment otherwise - a suggestion, a question and an edit
 *  of a comment among them. Its composer says in that kind's words what became of a send that
 *  ended without Dispatch's verdict, and its write names by it what it does once it lands
 *  (`HeldSends.send`, `WriteSpec.made`). An address with no edit - a stopped send's that the
 *  reader moved its draft away from (`SendMovedError.stopped`) - is one by where it goes alone. */
export function sendKind(
  request: Pick<SentRequest, "owner" | "replyTo"> & { readonly edit?: SentRequest["edit"] }
): keyof typeof SEND_KIND_WORDS {
  return request.edit === undefined &&
    (request.owner.kind === "session" || request.replyTo?.parentKind === "message")
    ? "message"
    : "comment";
}

/** The method of the request `request` makes (`sendAttempt`): a comment's edit is its `PUT` of
 *  the comment's body (`commentEditRequest`), which goes under no key, and every other send a
 *  `POST`. Its write is made under that method (`HeldSends.send`), and its composer says by it
 *  what a Retry of it does (`stoppedWriteNote`). */
export function sendMethod(request: SentRequest): WriteMethod {
  return request.edit === undefined ? "POST" : "PUT";
}

/** The mode a leading command picks and the words after it. A bare command, with nothing after
 *  it, is a command with no text, which the composer refuses (`commandWithoutTextRefusal`). */
function parseDelivery(body: string): { body: string; delivery: DeliveryCapability } {
  for (const mode of ["btw", "aside"] as const) {
    const command = DELIVERY_COMMANDS[mode];
    if (body.trimEnd() === command) return { body: "", delivery: mode };
    if (body.startsWith(`${command} `))
      return { body: body.slice(command.length + 1), delivery: mode };
  }
  return { body, delivery: "steer" };
}

/** `body` with the command of `delivery` in front: the draft that sends it in that mode again
 *  (`deliveryPlan`), as Restore draft gives a send's words back. */
export function commandedBody(body: string, delivery: DeliveryCapability): string {
  return delivery === "steer" ? body : `${DELIVERY_COMMANDS[delivery]} ${body}`;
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

/** Why a parsed delivery command without a message cannot be sent. A quote (`> ` lines, Quote
 *  reply's) is the words the message answers, not a message (`ownWords`). */
export function commandWithoutTextRefusal(
  { body, delivery }: DeliveryPlan,
  { after, before }: ComposerWords["refusals"]["afterCommand"]
): string | undefined {
  return delivery !== undefined && delivery !== "steer" && ownWords(body).trim() === ""
    ? `${before}${DELIVERY_COMMANDS[delivery]}${after}`
    : undefined;
}

/** The words and mode a send to a session goes in: its body with any delivery command stripped,
 *  the mode that command names, else the mode the reply's thread or the send's plain mode gives
 *  (`steer` for every send of this build) - or, in a mode the reader picked outright, the body as
 *  written in that mode. */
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

/** A post to one session's direct conversation as a send to it puts it on the wire
 *  (`sessionWords`), with the post of that conversation it answers. */
export interface DirectPost {
  readonly body: string;
  readonly delivery: DeliveryCapability;
  readonly reply_to?: string;
}

/** The post a send to a session makes (`createDirectPost`). */
export function directPost(
  sent: Pick<SentRequest, "draft" | "pickedDelivery" | "plainDelivery" | "replyTo">
): DirectPost {
  return {
    ...sessionWords(sent),
    ...(sent.replyTo === null ? {} : { reply_to: sent.replyTo.id }),
  };
}

/** Whether `next`, an edited draft, is still the refused send's post on the wire: to the same
 *  session, with the same body, mode and reply. Dispatch compares the wire, so such a post is the
 *  same write under the same key. */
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

/** Whether `a` and `b` are one owner: one issue, one document, or one session. */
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

/** Where a send goes: its owner, the words it is anchored to and the kind it is written as there,
 *  the statement it is on, the reply it answers, and, for an edit, the comment it saves - a
 *  send's, or a composer's as its props name it. */
export type Address = Pick<SentRequest, "anchor" | "kind" | "owner" | "replyTo" | "statement"> & {
  readonly edit: { readonly id: string } | undefined;
};

/** The part of a send's address a move of the reader's own changes: its owner, the reply it
 *  answers and the statement it is on (Cancel reply, an Agents row's issue pick, the issue page's
 *  box's own end of its target; `HeldSends.carry`). */
export type CarriedAddress = Pick<SentRequest, "owner" | "replyTo" | "statement">;

/** Whether `next` goes where `sent` went: to the same owner, at the same words of the same
 *  document (`sameAnchor`: the same mark, or the same quote at the same occurrence) in the same
 *  kind, on the same statement, as a reply to the same post, and as an edit of the same comment.
 *  The kind counts only at words of a document, where the mark the margin or the server writes
 *  over them is of that kind; a composer with no anchor (the issue page's box, with its Comment
 *  and Question) switches kind at one address. A refused send's draft lives at that address: a
 *  press from a composer its host has moved to another is not its Retry (`HeldSends.send`), and
 *  only a move the reader makes with the composer's own controls takes the send there with it
 *  (`HeldSends.carry`). A stopped send keeps its key only at the address it went to
 *  (`HeldSends.carryInto`). */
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

/** The owner Dispatch stores the files of a message for `owner` under: its issue, its document's
 *  project, or, for a direct message, the agent's conversation. */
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

/** A preposition of `ADDRESS_WORDS`. */
type AddressPreposition = (typeof ADDRESS_WORDS.prepositions)[number];

/** What a message is for, named by the owner its files go to (`artifactOwnerOf`), in the
 *  composer's words: as a direct message, or `preposition` its issue or another document - `for
 *  CORE-1` where a draft was written or a file pasted, `to CORE-1` where a send went. The
 *  composer's words of a pasted file and of a draft's address are these alike. */
export function ownerWords(owner: ArtifactOwner, preposition: AddressPreposition): string {
  if ("issue" in owner) return `${preposition} ${owner.issue}`;
  if ("session" in owner) return ADDRESS_WORDS.direct;
  return `${preposition} ${ADDRESS_WORDS.document}`;
}

/** Where `address` sends a message, in the composer's words: as a reply, or where its owner is
 *  (`ownerWords`). */
export function addressWords(
  { owner, replyTo }: CarriedAddress,
  preposition: AddressPreposition
): string {
  return replyTo === null ? ownerWords(artifactOwnerOf(owner), preposition) : ADDRESS_WORDS.reply;
}

/**
 * What a send the reader stopped says once they have moved its draft to another address with the
 * composer's own controls (`HeldSends.carry`): the stopped write - a comment or a message, as
 * `sendKind` says of `stopped`, its own address - may have been posted or delivered there, and its
 * key is used only there, so the draft sent from here is a new write under a key of its own, which
 * can make two. That write is of the kind its new address makes it - a direct message taken to an
 * issue is a comment there - so that warning names no kind (`MOVED_SEND_WORDS`). It says so in the
 * words of every surface's stopped write (`stoppedWriteNote`). A margin compose says the same
 * beside a stopped send it offers for its words (`stoppedOfferOf` in `useKeptDrafts`).
 */
export function movedSendNote(stopped: CarriedAddress): string {
  const kind = SEND_KIND_WORDS[sendKind(stopped)];
  const { anew, made, what } = MOVED_SEND_WORDS;
  return stoppedWriteNote(`${what(kind.noun)}${addressWords(stopped, "to")}`, made(kind.made), {
    anew,
  });
}

/** What an earlier unconfirmed Compose send says when the editor is still at its address, in the
 *  words of `SAME_ADDRESS_SEND_WORDS` and of what the send is (`sendKind`): a comment that may
 *  have been posted, or a message that may have been delivered. It says what sending its text
 *  again does, by whether Dispatch still keeps its key, and where the send is found once the
 *  dialog closes. */
export function sameAddressSendNote(request: SentRequest, refusal: Error): string {
  const { expired, recovery, twice, underKey } = SAME_ADDRESS_SEND_WORDS;
  const kind = sendKind(request);
  const { noun } = SEND_KIND_WORDS[kind];
  const place = request.owner.kind === "session" ? recovery.session : recovery.elsewhere;
  const resend =
    refusal instanceof SendExpiredError || keyExpired(request.sendKey, Date.now())
      ? expired(noun)
      : underKey(noun);
  return `${resend} ${twice[kind]} ${recovery.before}${place}.`;
}

/** A send the reader stopped whose draft they have since moved to another address, which says so
 *  (`movedSendNote`). It ends as a stopped write does, with Retry and Discard. It keeps the
 *  address the stopped write went to (`stopped`), which a host that says the note in words of its
 *  own names. */
export class SendMovedError extends SendStoppedError {
  readonly stopped: CarriedAddress;

  constructor(stopped: CarriedAddress) {
    super(movedSendNote(stopped));
    this.name = "SendMovedError";
    this.stopped = stopped;
  }
}

/** Whether `next` is the refused send unedited: the same draft - its text and a suggestion's
 *  replacement, and an ask's fields - to the same place, in the same kind. */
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

/**
 * What Send or Retry sends, given `refused`, the request of the refusal it replaces, if any, and
 * `refusal`, what ended it. A send that ended without Dispatch's verdict - stopped, or interrupted
 * by a reload - may have landed, so its unedited Retry is the refused request itself, its key
 * included, whichever surface made it and whichever presses Retry, and Dispatch answers it with
 * what the first did; an edited one keeps the key only while it is still that message on the wire
 * (`sameMessage`). A refusal Dispatch gave is its verdict on that key, so any Retry after it goes
 * under a new key: for a message to one session, unedited, the refused request as it was sent - its
 * mode, picked or plain - so a message the live view sent in a mode it picked never goes out again
 * in the Agents row's mode; for anything else, and an edited draft, the request as the composer
 * shows it now, a comment in the modes its mentioned sessions advertise now. Either way it is a
 * Retry only from a composer at the address the refused send's draft lives at (`sameAddress`):
 * the one it was sent to, or the one the reader has carried it to since with the composer's own
 * controls (`HeldSends.carry`), where a stopped send's request names a key nothing has gone out
 * under. The store refuses one from a composer its host has moved (`HeldSends.send`). An edit's
 * unedited Retry after it ended without Dispatch's verdict is the refused request itself, the
 * `If-Match` its press read with it, never one read since. An edit an older build kept
 * (`edit.olderBuild`) is never sent again: a press over it - once its read found the comment does
 * not hold it (`waitsBesideComment`) and the reader's Use my edit put it back with the comment in
 * front of them - is the edit as the composer shows it, a new save held to the body the editor
 * read, under a key of its own; its Check again reads the comment for the write the store holds
 * (`HeldSends.retry`), and no press makes it a write of its own.
 */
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

/** One attempt of `sent`, an edit or a send to an issue or a document, under `bounds`: built from
 *  that value alone, so no later render's props or state can reach the request it makes. */
function attempt(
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
  // A provisional mark is named by its id; a quote anchor (a closed issue's document) by its text
  // and occurrence, where the server writes the mark; a statement by its words alone, which the
  // server finds in the document, and never by its row, the page's own (`StatementAnchor`).
  const selection: AnchorInput | undefined =
    anchor === undefined
      ? statement === undefined
        ? undefined
        : { artifact: statement.artifact, quote: statement.quote }
      : anchor.mark_id === undefined
        ? { artifact: anchor.artifact, occurrence: anchor.occurrence, quote: anchor.quote }
        : { artifact: anchor.artifact, mark_id: anchor.mark_id };
  if (kind === "ask") {
    const input = {
      anchor: selection,
      multiple: ask.multiple,
      options: [...ask.options],
      question: sentBody(sent),
      urgency: ask.urgency,
    };
    return owner.kind === "issue"
      ? api.createAsk(owner.issueKey, input, bounds)
      : api.createArtifactAsk(owner.artifactId, input, bounds);
  }
  // Who this comment addresses is in its own words (`draftParties`), in the recipients the
  // request names beside them (`SentRequest.mentions`) and, in a reply into an agent thread, in
  // the one mention of the thread's root (`ReplyTarget.thread`). The request names the last two in
  // `mentions` rather than in the body, so a leading `/btw` stays the body's first word and picks
  // the mode. A draft that addresses nobody leaves a typed `/btw` the reader's own.
  const parties = draftParties(body);
  const thread = replyTo?.thread;
  const targets = [...(thread === undefined ? [] : [thread.target]), ...mentions];
  const addressed = parties.named || targets.length > 0;
  const plainMode = thread?.delivery ?? plainDelivery;
  const baseBody = kind === "suggestion" && body.trim() === "" ? "Suggested replacement." : body;
  const plan =
    !addressed || pickedDelivery === undefined
      ? deliveryPlan(baseBody, addressed ? plainMode : undefined)
      : { body: baseBody, delivery: pickedDelivery };
  // A reply under an ask names the ask (`ask_id`), and a reply to a comment names the comment
  // (`reply_to`), which a reply in a message thread an older page kept names too: every message
  // is a comment with the same id.
  const comment: CreateCommentInput = {
    body: plan.body,
    ...(replyTo === null
      ? {}
      : replyTo.parentKind === "ask"
        ? { ask_id: replyTo.id }
        : { reply_to: replyTo.id }),
    ...(kind === "suggestion" ? { suggestion: { replace_with: replacement } } : {}),
    ...(targets.length === 0 ? {} : { mentions: targets.map((target) => ({ target })) }),
    ...(addressed ? { delivery: plan.delivery ?? plainMode } : {}),
  };
  const input = replyTo === null ? { ...comment, anchor: selection } : comment;
  return owner.kind === "issue"
    ? api.createComment(owner.issueKey, input, bounds)
    : api.createArtifactComment(owner.artifactId, input, bounds);
}

/** Whether `body`, a comment's body as Dispatch holds it, reads as `text`, an edit's text, as a
 *  save that sends it as written saves it: the field reads each CR LF as LF, so a comment that
 *  reads as the edit would save it holds that edit, and leaves nothing to offer beside it. */
export function readsAs(body: string, text: string): boolean {
  return textareaValue(body) === textareaValue(text);
}

/** The body an attempt of `sent` carries: its draft trimmed where it trims its body
 *  (`trimsBody`), and as written otherwise. */
export function sentBody(sent: Pick<SentRequest, "draft" | "trimsBody">): string {
  return sent.trimsBody === true ? sent.draft.body.trim() : sent.draft.body;
}

/** Whether `body`, a comment's body as Dispatch holds it, reads as what a save of `sent` saves
 *  (`readsAs`): trimmed, for a save that trims its body. */
export function readsAsSent(body: string, sent: Pick<SentRequest, "draft" | "trimsBody">): boolean {
  return sent.trimsBody === true
    ? textareaValue(body).trim() === textareaValue(sent.draft.body).trim()
    : readsAs(body, sent.draft.body);
}

/** The one request a save of `edit` makes, with `body`, the text it sends (`sentBody`):
 *  `PUT /api/v2/comments/{id}/body` held to the ETag its editor read (`SentEdit.ifMatch`), with
 *  the block ids it carried at that revision (`commentBodyRequest`). The store keeps it from the
 *  press (`HeldSends.send`), and every attempt, Retry and reload of the save makes it again. */
export function commentEditRequest(edit: GuardedEdit, body: string): WriteRequest<CommentBodyV2> {
  const { blocks, id, ifMatch } = edit;
  return commentBodyRequest(
    id,
    blocks === undefined ? { body } : { blocks: [...blocks], body },
    ifMatch
  );
}

/**
 * One attempt of a save of `edit` that makes `request` (`commentEditRequest`) through the host's
 * save (`SaveCommentEdit`), `sent` being the send whose text it saves. A `PUT` goes under no key,
 * so after an attempt whose answer was lost the same `If-Match` meets the revision that attempt
 * wrote, and Dispatch refuses it `409 PRECONDITION_FAILED`: the refusal alone cannot tell that
 * landing from another save's. The attempt then reads the comment: one that reads as the save
 * (`readsAsSent`) holds this save, which ends as made with that read for its answer; another body
 * is the refusal, and the editor offers the edit beside it; a read that fails leaves the save not
 * confirmed (`unkeyedStoppedError`), never refused, and its Retry makes the same request and asks
 * again.
 */
export function editAttempt(
  edit: GuardedEdit,
  request: WriteRequest,
  sent: Pick<SentRequest, "draft" | "trimsBody">
): (bounds: WriteBounds) => Promise<unknown> {
  return (bounds) =>
    edit.save(edit.id, async () => {
      try {
        return await api.saveCommentBody(request, bounds);
      } catch (error) {
        if (!isPreconditionFailed(error)) throw error;
        const read = await api.getCommentBody(edit.id).catch(() => {
          throw unkeyedStoppedError();
        });
        if (readsAsSent(read.answer.body, sent)) return read.answer;
        throw error;
      }
    });
}

/** The page's own word, not Dispatch's, that the comment, read for an edit an older build kept
 *  (`checkKeptEdit`), does not hold that edit: this page sent nothing, and the edit waits beside
 *  the comment until the reader takes it or drops it (`waitsBesideComment`). */
export class KeptEditNotHeldError extends Error {
  constructor() {
    super(
      "This comment does not hold the edit an earlier version of this page kept. Nothing was sent."
    );
    this.name = "KeptEditNotHeldError";
  }
}

/** The page's own word that its read of the comment, for an edit an older build kept
 *  (`checkKeptEdit`), failed, so it cannot tell whether that build's save landed: nothing was
 *  sent, and Check again reads the comment again (`offeredBesideComment`). */
export class KeptEditUncheckedError extends Error {
  constructor(cause: unknown) {
    super("Couldn't read this comment to check whether the edit was saved. Nothing was sent.", {
      cause,
    });
    this.name = "KeptEditUncheckedError";
  }
}

/** Whether `refusal` leaves an edit waiting beside the comment as it reads now, for the reader to
 *  take back into the field or drop: Dispatch refused its save because another save changed the
 *  comment after the editor read it (409 `PRECONDITION_FAILED`), or the comment does not hold an
 *  edit an older build kept (`KeptEditNotHeldError`). */
export function waitsBesideComment(refusal: unknown): boolean {
  return isPreconditionFailed(refusal) || refusal instanceof KeptEditNotHeldError;
}

/** Whether `refusal`, which ended `request`, an edit, leaves its text beside the comment whatever
 *  body the page holds yet, unless the comment reads as the edit would save it (`readsAsSent`): the
 *  edit waits beside the comment as it reads now (`waitsBesideComment`), or it is one an older
 *  build kept, which any other refusal - its read of the comment failed, or the reader stopped
 *  it - ends before the page can tell whether that build's save landed, so nothing of it may be
 *  saved until a read of the comment says whether it was. */
export function offeredBesideComment(request: SentRequest, refusal: unknown): boolean {
  return waitsBesideComment(refusal) || request.edit?.olderBuild === true;
}

/**
 * What an attempt of an edit an older build kept makes in place of its save (`edit.olderBuild`):
 * that build saved over `PATCH /api/v1/comments/{id}`, which holds no save to the body it was
 * made over, whatever its request carried beside the body, so the edit is never sent again, under
 * its key, a new one or any route. It only reads the comment, through the editor's own read
 * (`getCommentBody`). One that reads as `latest` - the text the reader last held, which a record
 * keeps beside the text its save sent where the reader wrote over its refusal - is that text
 * saved: the attempt ends as made, with the comment as read for its answer. Any other body ends it
 * with `KeptEditNotHeldError`, even where it reads as the text that save sent, since the reader's
 * later text is not held and is offered beside the comment, never let go with the write: its
 * editor shows the comment with that text beside it, and the reader's Use my edit is a new save,
 * under a key of its own, held to the body the editor read. A failed read ends it with
 * `KeptEditUncheckedError`, and Check again reads the comment again.
 */
export function checkKeptEdit(id: string, latest: string): () => Promise<CommentBodyV2> {
  return async () => {
    const read = await api.getCommentBody(id).catch((cause: unknown) => {
      throw new KeptEditUncheckedError(cause);
    });
    // The older build that kept this edit saved it trimmed, so it is held where the comment reads
    // as the edit trimmed.
    if (textareaValue(read.answer.body).trim() === textareaValue(latest).trim()) return read.answer;
    throw new KeptEditNotHeldError();
  };
}

/** A request that posts to one session's direct conversation, rather than an edit or an ask. */
export function isSessionSend(sent: SentRequest): sent is SentRequest & {
  readonly edit: undefined;
  readonly kind: Exclude<ComposerKind, "ask">;
  readonly owner: Extract<ComposerOwner, { kind: "session" }>;
} {
  return sent.owner.kind === "session" && sent.edit === undefined && sent.kind !== "ask";
}

/** The message-route request a send an older page kept (`SentRequest.messageRoute`) went out as,
 *  rebuilt from its record as that page builds it: a message to the session, or a reply in the
 *  issue's message thread to the thread's target in the mode the thread had. Undefined for a send
 *  that page made on no message route. */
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

/**
 * One attempt of a `SentRequest`, built from that value alone, so no later render's props or state
 * can reach the request it makes, whichever surface made it and whenever the store makes it again
 * (`held-sends.ts`): an edit saves its comment held to the body its editor read
 * (`commentEditRequest`, `editAttempt`), a send to one session posts to its direct conversation as
 * `directPost` puts it, and anything else is an ask or a comment on its issue or document.
 * `carried` is the method of the request the send's key has already carried (`Writes.carried`): a
 * send an older page kept on a message route goes on that route again where its key carried a
 * request (`keptMessageRequest`), since Dispatch answers the key with the first post only on the
 * route it went out on, and on the comment routes where it carried none. A request no route takes
 * - an ask to a session, an edit an older build kept, which is never sent again and whose every
 * attempt the store makes as a read of the comment (`composerSend.resume`, `checkKeptEdit`) - is
 * refused at once, an error of the page's own.
 */
export function sendAttempt(
  sent: SentRequest,
  carried: WriteMethod | null
): (bounds: WriteBounds) => Promise<unknown> {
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
