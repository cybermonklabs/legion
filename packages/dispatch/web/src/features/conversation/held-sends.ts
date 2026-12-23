import type { CommentWithTrees } from "@legion/contracts";
import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";
import { ASK_URGENCIES } from "@legion/contracts/dispatch-tools-constants";
import {
  hashKey,
  type MutationKey,
  partialMatchKey,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type Dispatch,
  type SetStateAction,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api, isRefusal, type WriteRequest } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { agentCommentsQuery, inboxQuery } from "../../api/queries";
import { holdReadThrough } from "../../api/read-bound";
import type { Actor } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { pastDeadlineKey } from "../../hooks/useSending";
import { newSendKey } from "../../lib/send-key";
import { readInboxAfterSend } from "../inbox/inbox-read-back";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { partyMention } from "../refs/party-mention";
import {
  endedWithoutVerdict,
  keyExpired,
  refusedByDispatch,
  retriesUnderItsKey,
  SEND_DEADLINE_MS,
  SendStoppedError,
} from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import {
  defineWriteKind,
  ofKind,
  useWriteSelection,
  type Write,
  type Writes,
  writesOf,
} from "../writes/write-store";
import { SEND_KIND_WORDS } from "../writes/write-words";
import type { CarriedBlock } from "./block-spans";
import { commentListKey, type ReplyTarget } from "./composer-model";
import {
  type Address,
  type CarriedAddress,
  checkKeptEdit,
  commentEditRequest,
  editAttempt,
  heldSeeds,
  isSessionSend,
  requestFor,
  SendMovedError,
  type SentDraft,
  type SentEdit,
  type SentRequest,
  sameAddress,
  saveCommentEdit,
  sendAttempt,
  sendKind,
  sendMethod,
  sentBody,
  unedited,
} from "./send-request";

/** A held send's draft as its composer restores it: the text, a suggestion's replacement, and
 *  an ask's fields. */
export interface HeldDraft {
  readonly ask: SentRequest["ask"];
  readonly draft: SentDraft;
  /** For a keep by the issue page's box (`HeldSends.keep`), the mentions it wrote in front of the
   *  reply's draft that still open it as the reader left it (`openingSeeds`), which the keep
   *  writes into the send's request (`SentRequest.seeds`) rather than into its draft; absent from
   *  every other composer's keep, and from the draft a send holds. */
  readonly seeds?: SentRequest["seeds"];
}

/** A composer's send as the write store holds it (`composerSend`): its name, which names its
 *  target - an issue's Conversation, a thread, an agent session, a margin compose's document - the
 *  request it went out as, and the draft its composer last held: the one sent, and, once refused,
 *  whatever the reader wrote over it before the composer unmounted. */
export interface ComposerSend {
  readonly mutationKey: readonly string[];
  readonly request: SentRequest;
  readonly draft: HeldDraft;
  /** The focus hand-off of this press, in memory only. */
  readonly focus?: WritePress;
  /** The first request's key identifies the live row even when Retry changes the HTTP key. */
  readonly rowKey: string;
  /** The tab resumed this Send, rather than pressing it in this page. */
  readonly restored?: true;
  /** The request a send the reader stopped went out as, while they have carried its draft to
   *  another address (`HeldSends.carry`): `request` is then the draft's at that address, under a
   *  key nothing has gone out under, and this one waits for the draft to come back, where the
   *  send is this one again, its key with it. */
  readonly stoppedSend?: SentRequest;
}

/** A comment edit as a send keeps it across a reload: which comment it saves and the body it was
 *  written over (`base`). What a save held to the body its editor read sends beside the body is
 *  kept beside the edit, in the request (`KeptSentRequest.editSave`), not in it. A record that
 *  keeps no such save - the comment's id alone, or an edit that holds only `base`, `carried`
 *  (`{base_revision, blocks}`) or `revision` - is a build's that saved over
 *  `PATCH /api/v1/comments/{id}`, which holds no save to a body whatever its request carried, so
 *  it is never sent again, and the comment is read instead (`SentEdit.olderBuild`); those fields
 *  are read past, and its record is never written again (`Entry.takenUpFrom`). */
type KeptEdit = string | { readonly base?: string; readonly id: string };

/** What the save of an edit held to the body its editor read sends beside the body, kept since
 *  the host that gave the page its save is gone with the page: the ETag that editor read, which
 *  it sends as `If-Match` (`ifMatch`), and the block ids it carried at that revision (`blocks`).
 *  It is kept beside the edit, not in it, because the build before this one builds a kept edit
 *  again as `{base, carried, id}` each time it keeps the write (its `keptRequestOf`), which drops
 *  every other field of the edit, while it spreads the rest of the request as it stands, through
 *  its restore and its keep alike. So the save keeps the ETag its edit was made against through a
 *  rollback that rewrites its record, and a page of this build that takes it up again sends that
 *  ETag (`restoredEdit`). */
interface KeptEditSave {
  readonly blocks?: CarriedBlock[];
  readonly ifMatch: string;
}

/** A send's request as it is kept across a reload: an edit by what it saves, not how, with what a
 *  save held to the body its editor read sends beside the body (`editSave`), its draft as the
 *  shape an older record may still hold (`KeptDraft`), the mark of a send that goes as written
 *  (`asWritten`), which a record of a send that trims its body lacks: an edit, and every send of
 *  the build before this one, and the mark of a send this build made on the comment routes
 *  (`commentRoutes`), which a record the build before kept lacks (`SentRequest.messageRoute`). */
type KeptSentRequest = Omit<SentRequest, "draft" | "edit" | "messageRoute" | "trimsBody"> & {
  readonly asWritten?: true;
  readonly commentRoutes?: true;
  readonly draft: KeptDraft;
  readonly edit: KeptEdit | null;
  readonly editSave?: KeptEditSave;
};

/** A composer's send as it is kept across a reload: each draft as the shape an older record may
 *  still hold (`KeptDraft`). */
interface KeptComposerSend {
  readonly draft: { readonly ask: SentRequest["ask"]; readonly draft: KeptDraft };
  readonly mutationKey: readonly string[];
  readonly request: KeptSentRequest;
  readonly rowKey?: string;
  readonly stoppedSend?: KeptSentRequest;
}

/**
 * A composer's send that has not landed, as its composers read it: waiting its turn behind an
 * earlier send to its session, never sent (`waiting`, which the reader may discard), out
 * (`sending`, which counts one sent before that waits to go again), out past its deadline
 * (`late`), or refused and not yet sent again or discarded. It belongs to the composer's target,
 * named by the composer's send name, not to the composer: whatever unmounts the composer, it
 * stays, and a composer that mounts under the same name shows it.
 */
export type HeldSend = {
  readonly id: number;
  readonly mutationKey: readonly string[];
  readonly request: SentRequest;
  readonly draft: HeldDraft;
  readonly focus?: WritePress;
  /** When Send or Retry was pressed for it, which a reload keeps: a send kept for longer than
   *  `KEPT_SEND_RESUME_MS` is not made again on its own. */
  readonly pressedAt: number;
  readonly rowKey: string;
  readonly restored?: true;
  /** Whether the person's sign-out in another tab holds it: nothing of it goes out until that tab
   *  says how the sign-out ended (`Write.signingOutElsewhere`). */
  readonly signingOutElsewhere: boolean;
} & (
  | { readonly status: "waiting" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: Error }
);

type RefusedSend = Extract<HeldSend, { status: "refused" }>;
type RefusedComposeWrite = Extract<Write<ComposerSend>, { status: "refused" }>;

/** The text `held`'s composer shows, with the trim rule its record was sent by (`readsAsSent`):
 *  the reader's own draft, which they may have written over the send's refusal, and whether it
 *  saves trimmed (`SentRequest.trimsBody`). */
export function heldText(held: HeldSend): Pick<SentRequest, "draft" | "trimsBody"> {
  return { draft: held.draft.draft, trimsBody: held.request.trimsBody };
}

/** Whether `held` is a late send the reader may stop: it is being tried again under its key until
 *  Dispatch decides it, which a lasting outage can hold off for good. */
export function stoppable(held: HeldSend | undefined): boolean {
  return held?.status === "late" && !held.stopping;
}

/** What became of a held send: it landed, with Dispatch's answer (`null` for a landing it had no
 *  answer to give for) and its Inbox read, the server refused it, or the reader dropped its refusal. */
export type HeldSendOutcome =
  | {
      readonly kind: "landed";
      readonly send: HeldSend;
      readonly answer: unknown;
      readonly readBack?: Promise<void>;
    }
  | { readonly kind: "discarded" | "refused"; readonly send: HeldSend };

/** What a send that landed wrote, refreshed whether or not its composer is still on screen: the
 * caches it is named by its own request. An Inbox reply shares the completion with its host. */
function refreshAfter(
  client: QueryClient,
  { detail: { focus, mutationKey, request } }: Write<ComposerSend>
): Promise<void> | void {
  const { anchor, owner } = request;
  const inInbox = inboxThreadSentBy(mutationKey) !== undefined;
  const keys: QueryKey[] = [];
  if (owner.kind === "session") {
    keys.push(agentCommentsQuery(owner.sessionId).queryKey);
  } else {
    const comments = commentListKey(owner);
    // Dispatch has answered an edit by now, so this read reads it, and the edit's own event,
    // arriving while the read is out, writes its mark without giving the read up
    // (`readAfterOwnEdit`).
    if (request.edit === undefined) {
      keys.push(comments);
      if (inInbox && request.replyTo?.parentKind === "comment") {
        keys.push(["comment", request.replyTo.id]);
      }
    } else {
      void readAfterOwnEdit(client, comments, request.edit.id);
    }
    if (!inInbox) keys.push(inboxQuery().queryKey);
    if (anchor !== undefined) keys.push(["artifact", anchor.artifact, "blocks"]);
    if (owner.kind === "issue") {
      keys.push(["events", owner.issueKey], ["issue", owner.issueKey]);
    } else {
      keys.push(["artifact", owner.artifactId], ["project", owner.project, "artifacts"]);
    }
  }
  for (const queryKey of keys) void client.invalidateQueries({ queryKey });
  if (inInbox) {
    const read = readInboxAfterSend(client, owner.kind !== "session");
    return holdReadThrough(client, mutationKey, read, focus ?? null);
  }
}

/** An ask's fields (`SentRequest.ask`). This shape and the draft's, the anchor's, the kind's, the
 *  owner's, the reply's, the box's mentions' and the statement's below are what a composer's
 *  draft and its address are kept by: here, and in the drafts a composer keeps for a reload
 *  (`unsent-drafts.ts`). */
export const keptAsk = shape.record({
  multiple: shape.boolean,
  options: shape.array(
    shape.record({ description: shape.optional(shape.string), label: shape.string })
  ),
  urgency: shape.oneOf(...ASK_URGENCIES),
});

/** A mention as the build before this one kept it beside the draft: where its cosmetic words
 *  stand in the body, the delivery address they stood for, and those words. */
interface KeptMention {
  readonly end: number;
  readonly start: number;
  readonly target: string;
  readonly text: string;
}

/** A kept draft: its text, a suggestion's replacement, and the mentions a record the build
 *  before this one kept holds beside them. */
export interface KeptDraft extends SentDraft {
  readonly mentions?: readonly KeptMention[];
}

/** The text of a draft and a suggestion's replacement (`SentDraft`), as it is read back. Who it
 *  addresses is in its text (R4), so this build keeps nothing of the kind beside it; an older
 *  record's `mentions` are read all the same, because its body holds only the cosmetic
 *  `@Planner` its composer drew and the targets stood in that array, so dropping them would
 *  resend the draft to nobody with nothing said about it (`restoredDraft`). */
export const keptDraft = shape.record({
  body: shape.string,
  mentions: shape.optional(
    shape.array(
      shape.record({
        end: shape.number,
        start: shape.number,
        target: shape.string,
        text: shape.string,
      })
    )
  ),
  replacement: shape.string,
}) satisfies Shape<KeptDraft>;

const keptDelivery = shape.oneOf(...DELIVERY_CAPABILITIES);

/** The parent's author a reply quotes (`ReplyTarget.actor`), as Dispatch recorded it. */
const keptActor = shape.either(
  shape.record({ id: shape.string, kind: shape.oneOf("user") }),
  shape.record({
    id: shape.string,
    kind: shape.oneOf("session"),
    origin: shape.optional(
      shape.record({
        cwd: shape.optional(shape.string),
        host: shape.optional(shape.string),
        machine: shape.optional(shape.string),
        pane: shape.optional(shape.string),
        session_title: shape.optional(shape.string),
        tmux: shape.optional(shape.string),
      })
    ),
    owner: shape.optional(shape.string),
    service: shape.optional(shape.string),
  }),
  shape.record({ id: shape.string, kind: shape.oneOf("system") })
) satisfies Shape<Actor>;

/** A kept edit: the comment it saves with the body it was written over, or, from a build before
 *  that body was kept, that comment's id alone. A field a record of an older build holds beside
 *  these (`carried`, `revision`) is read past. */
const keptEdit = shape.either(
  shape.string,
  shape.record({ base: shape.optional(shape.string), id: shape.string })
) satisfies Shape<KeptEdit>;

/** What a save held to the body its editor read sends beside the body (`KeptEditSave`). */
const keptEditSave = shape.record({
  blocks: shape.optional(shape.array(shape.record({ from: shape.number, id: shape.string }))),
  ifMatch: shape.string,
}) satisfies Shape<KeptEditSave>;

/** The words of a document a margin compose is about (`ComposerAnchor`): the mark the selection
 *  bar wrote over them, or, on a closed issue's document, which takes no mark, the quote and which
 *  reading of it the reader selected (`quoteAnchor`), where the server writes the mark. */
export const keptAnchor = shape.either(
  shape.record({
    artifact: shape.string,
    mark_id: shape.string,
    // The words the reader had around their selection and how many readings of them their
    // block held, which the recovery from `ANCHOR_MISSING` needs after a reload as much as
    // the quote beside it (`ComposerAnchor.placement`).
    placement: shape.optional(
      shape.record({
        blockId: shape.nullable(shape.string),
        prefix: shape.string,
        readings: shape.number,
        suffix: shape.string,
      })
    ),
    quote: shape.string,
  }),
  shape.record({ artifact: shape.string, occurrence: shape.number, quote: shape.string })
);

/** The kind a draft is written as (`ComposerKind`). */
export const keptKind = shape.oneOf("ask", "comment", "suggestion");

/** Whom a draft is written for (`ComposerOwner`). */
export const keptOwner = shape.either(
  shape.record({ issueKey: shape.string, kind: shape.oneOf("issue") }),
  shape.record({
    artifactId: shape.string,
    kind: shape.oneOf("artifact"),
    project: shape.string,
  }),
  shape.record({ kind: shape.oneOf("session"), sessionId: shape.string })
);

/** The reply a draft answers (`ReplyTarget`). */
export const keptReplyTo = shape.record({
  actor: keptActor,
  excerpt: shape.string,
  id: shape.string,
  mentions: shape.optional(
    shape.array(shape.record({ target: shape.string, title: shape.string }))
  ),
  parentKind: shape.oneOf("ask", "comment", "message"),
  thread: shape.optional(shape.record({ delivery: keptDelivery, target: shape.string })),
  to: shape.optional(shape.string),
});

/** The mentions the issue page's box wrote in front of a reply's draft (`SentRequest.seeds`),
 *  each the party and the link written for it. */
export const keptSeeds = shape.array(shape.record({ target: shape.string, text: shape.string }));

/** The statement the issue page's box aims a comment at (`StatementAnchor`), with the row the
 *  comment lands under once it is sent. */
export const keptStatement = shape.record({
  artifact: shape.string,
  quote: shape.string,
  row: shape.string,
});

const keptRequest = shape.record({
  anchor: shape.optional(keptAnchor),
  // Written on every send kept that goes as written: a send of this build other than an edit,
  // and an edit of a later build that sends edits as written. A record without it is an edit,
  // or a send the build before this one kept, and goes trimmed (`SentRequest.trimsBody`).
  asWritten: shape.optional(shape.oneOf(true)),
  ask: keptAsk,
  // Written on every send this build keeps but one an older page kept on a message route: a
  // record without it is that page's, whose send to a session or reply in a message thread goes
  // where its key decides (`SentRequest.messageRoute`).
  commentRoutes: shape.optional(shape.oneOf(true)),
  draft: keptDraft,
  edit: shape.nullable(keptEdit),
  // What a save held to the body its editor read sends beside the body (`KeptEditSave`): a
  // record of a build that saved over the old route holds none, and one whose save is not one is
  // dropped.
  editSave: shape.optional(keptEditSave),
  kind: keptKind,
  // The recipients the compose dialog names beside the body (`SentRequest.mentions`); a record
  // that names none holds none.
  mentions: shape.optional(shape.array(shape.string)),
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  owner: keptOwner,
  pickedDelivery: shape.optional(keptDelivery),
  plainDelivery: keptDelivery,
  replyTo: shape.nullable(keptReplyTo),
  // The mentions the issue page's box wrote for the reply (`SentRequest.seeds`), so a box that
  // mounts again over the send after a reload takes out what the box that wrote them would, and
  // no link the reader wrote. A record kept before they were holds none and reads as none; one
  // whose mentions are not mentions is dropped.
  seeds: shape.optional(keptSeeds),
  sendKey: shape.string,
  // The statement the issue page's box aimed a comment at, with the row the comment lands
  // under once it is sent (`StatementAnchor.row`), so a box that mounts again over the send
  // after a reload lands on that row; a record whose statement is not one is dropped.
  statement: shape.optional(keptStatement),
}) satisfies Shape<KeptSentRequest>;

const keptComposerSend = shape.record({
  draft: shape.record({ ask: keptAsk, draft: keptDraft }),
  mutationKey: shape.array(shape.string),
  request: keptRequest,
  rowKey: shape.optional(shape.string),
  stoppedSend: shape.optional(keptRequest),
}) satisfies Shape<KeptComposerSend>;

/** A `MutationKey` of a composer's: a send name is built of strings alone, so it is kept as it is
 *  and read back the same. */
function sendName(mutationKey: MutationKey): readonly string[] {
  return mutationKey.map((part) => (typeof part === "string" ? part : JSON.stringify(part)));
}

/** Holds `mutationKey` in TanStack's mutation cache while `answer` is out, so a host's hold on the
 *  name (`useSending`) counts a send from the task that starts it on, whether or not its composer
 *  is still mounted. Run whether or not the browser says it is online (`networkMode: "always"`):
 *  a mutation TanStack paused offline would hold nothing. */
function hold(client: QueryClient, mutationKey: MutationKey, answer: () => Promise<unknown>): void {
  client
    .getMutationCache()
    .build(client, { mutationFn: answer, mutationKey, networkMode: "always" })
    .execute(undefined)
    .catch(() => {});
}

/** A kept edit as the send it belongs to saves it again: through the default save - the host
 *  that gave the page its save is gone with it - held to the `If-Match` its press read, with the
 *  block ids its press carried, both as the request kept them beside the edit (`KeptEditSave`),
 *  so every attempt, however many reloads and rollbacks it outlives, sends the precondition that
 *  press read and no other, never one read since. A record that keeps no such save is a build's
 *  that saved over the old route (`KeptEdit`): it is never saved again, and each attempt of it
 *  reads the comment (`olderBuild`, `checkKeptEdit`). */
function restoredEdit(edit: KeptEdit, kept: KeptEditSave | undefined): SentEdit {
  const { base, id } = typeof edit === "string" ? { base: undefined, id: edit } : edit;
  return kept === undefined
    ? { base, id, olderBuild: true, save: saveCommentEdit }
    : { base, blocks: kept.blocks, id, ifMatch: kept.ifMatch, save: saveCommentEdit };
}

/** `request` as it is kept across a reload: its edit by what it saves, and, for a save held to
 *  the body its editor read, its `If-Match` and its block ids beside the edit (`KeptEditSave`).
 *  An edit an older build kept is kept with neither, though its own record is never written again
 *  (`Entry.takenUpFrom`). A send that trims its body - an edit, or a send of the build before this
 *  one - is kept without the mark of one that goes as written (`asWritten`), so the build before
 *  takes it up as the save it made, and it stays trimmed after another reload. A send that is no
 *  edit carries the mark of the comment routes, unless an older page kept it on a message route,
 *  so a later reload reads it as that page's too; an edit's record, which no message route reads,
 *  stays as the build before writes it. */
function keptRequestOf({ edit, messageRoute, trimsBody, ...sent }: SentRequest): KeptSentRequest {
  const routed =
    messageRoute === true || edit !== undefined ? sent : { ...sent, commentRoutes: true as const };
  const request = trimsBody === true ? routed : { ...routed, asWritten: true as const };
  if (edit === undefined) return { ...request, edit: null };
  const { base, blocks, id, ifMatch } = edit;
  const kept = { ...request, edit: { base, id } };
  if (ifMatch === undefined) return kept;
  return {
    ...kept,
    editSave: blocks === undefined ? { ifMatch } : { blocks: [...blocks], ifMatch },
  };
}

/** The first part of the name a save held to the body its editor read is kept under in the tab,
 *  before its composer's own (`composerSend.keep`): a build that saved edits over the old route
 *  looks for an edit under its composer's name alone, or names that begin with it, so it never
 *  takes this one up in its editor, whose Save and Retry would make it a save over the old route.
 *  The save is kept as a write Pending changes shows (`composerSend.keptInIndicator`), so that
 *  build's Pending changes lists it as not saved after a reload of the same tab, with Retry and
 *  Discard. That build's API client sends no `If-Match` with any write, so that build's Retry
 *  sends the kept `PUT` with no `If-Match`, whatever the record keeps. A server of this build
 *  refuses that `PUT` (`400 PRECONDITION_REQUIRED`) and that build's own server answers `404` no
 *  route: nothing is stored, and the save stays listed with Discard. This build reads the name
 *  back as its composer's (`composerSend.restore`), and finds a record of that build's under the
 *  composer's name itself, as it was kept. */
const HELD_EDIT_NAME = "comment-body-save";

/** A kept request as the send it belongs to makes it again (`restoredEdit`, `restoredDraft`): one
 *  without the mark of a send that goes as written is an edit, or the build before's, and goes
 *  trimmed as that build sends it (`SentRequest.trimsBody`); one with it goes as written, an edit
 *  a later build kept so among them. One without the mark of the comment routes that goes to a
 *  session or answers a message is a send an older page kept on a message route
 *  (`SentRequest.messageRoute`). */
function restoredRequest({
  asWritten,
  commentRoutes,
  draft,
  edit,
  editSave,
  ...request
}: KeptSentRequest): SentRequest {
  const messageRoute =
    commentRoutes !== true &&
    edit === null &&
    (request.owner.kind === "session" || request.replyTo?.parentKind === "message");
  return {
    ...request,
    ...(asWritten === true ? {} : { trimsBody: true as const }),
    ...(messageRoute ? { messageRoute: true as const } : {}),
    draft: restoredDraft(draft),
    edit: edit === null ? undefined : restoredEdit(edit, editSave),
  };
}

/** A kept draft as its composer takes it up again. A record the build before this one kept
 *  holds a `mentions` array and a body carrying only the cosmetic `@Name` that build drew, so
 *  each of those is written back as the party's mention (`[@Name](address)`, R4), its name
 *  written as literal words as a pick writes one (`partyLink`), which reads as the party's
 *  current name: the draft then reads as who it addresses and resends to them, where
 *  dropping the array would have delivered it to nobody with nothing said about it. A span is
 *  rewritten only while it still reads as the `@Name` that build accepted - the rule that build
 *  read its own mentions by (`survivingMentions`) - and the spans are written from the last to
 *  the first, so each is still the one its offsets named.
 *
 *  What is read back is a record, not a draft this build wrote: a target is written into the
 *  body only as the link `partyMention` makes of a delivery address (`party-mention.ts`),
 *  so a target of no route's form keeps the words it stood as rather than becoming Markdown of
 *  its own, and offsets are rewritten only where they are a span of this text - `slice` counts
 *  a negative one from the end, and a resumed send whose `wire` is null sends the body this
 *  writes. Every store that keeps a draft across a reload reads it back through this: a held
 *  send's, and the drafts a composer keeps for an address (`unsent-drafts.ts`). */
export function restoredDraft({ body, mentions, replacement }: KeptDraft): SentDraft {
  if (mentions === undefined) {
    return { body, replacement };
  }
  const written = [...mentions]
    .sort((one, other) => other.start - one.start)
    .reduce((text, mention) => {
      const { end, start } = mention;
      // The words a mention was typed as, matched against the draft and drawn nowhere.
      const words = `@${mention.text}`;
      if (!Number.isInteger(start) || !Number.isInteger(end) || start < 0 || end > text.length) {
        return text;
      }
      if (text.slice(start, end) !== words) {
        return text;
      }
      const link = partyMention(mention.target, mention.text) ?? words;
      return `${text.slice(0, start)}${link}${text.slice(end)}`;
    }, body);
  return { body: written, replacement };
}

/** The Inbox dialog's multi-recipient issue comment. */
export const INBOX_COMPOSE_COMMENT_KEY = ["inbox-compose-comment"] as const;

const INBOX_COMPOSE_SEND_PREFIX = ["agent-composer", "inbox-compose"] as const;

/** The send name of a recipient's editor, or the prefix for every send in this dialog. */
export function composeSendKey(dialogId: string, sessionId?: string): readonly string[] {
  const prefix = [...INBOX_COMPOSE_SEND_PREFIX, dialogId];
  return sessionId === undefined ? prefix : [...prefix, sessionId];
}

function isComposeSend(name: MutationKey): boolean {
  return partialMatchKey(name, INBOX_COMPOSE_SEND_PREFIX);
}

/** Once the dialog is gone, each direct message has its own session turn and controls. */
function releasedComposeName(sendKey: string): readonly string[] {
  return ["inbox-compose-session", sendKey];
}

/** With no dialog after a reload, Pending changes owns its issue comments. Direct messages
 *  still belong to the recipient's session. */
function isInboxComposeIssueComment({ mutationKey, request }: ComposerSend): boolean {
  return (
    request.owner.kind === "issue" &&
    ((mutationKey.length === INBOX_COMPOSE_COMMENT_KEY.length &&
      mutationKey[0] === INBOX_COMPOSE_COMMENT_KEY[0]) ||
      isComposeSend(mutationKey))
  );
}

/** Whether `send` saves an edit held to the body its editor read (`GuardedEdit`): one whose
 *  save sends the `If-Match` its press read. */
function savesHeldEdit({ request }: ComposerSend): boolean {
  return request.edit?.ifMatch !== undefined;
}

/**
 * A composer's send, one write of the store per press (`Writes`), kept across a reload with its
 * name, its request and its draft, and the request a stopped send went out as while its draft is
 * carried elsewhere (`stoppedSend`). A send to one session is ordered on that session
 * (`session:<id>`), so two presses reach it in press order, each once. A send that lands
 * refreshes what it wrote whether or not a composer is mounted (`refreshAfter`). A send a
 * composer owns also holds its name in TanStack's mutation cache, under `pastDeadlineKey` once
 * past its deadline, so a host's hold on the name (`useSending`) counts it. Its `untilDeadline`
 * hold ends at the deadline. A save of an edit held to the body its editor read is kept under a
 * name an older build's editor does not look under (`HELD_EDIT_NAME`), as a write Pending changes
 * shows (`keptInIndicator`), which a take-up here gives back to its editor, and made again from
 * its own record, held to the `If-Match` that record keeps (`KeptEditSave`). A kept edit an older
 * build sent over the old route is never sent again: each attempt of it reads the comment instead
 * (`checkKeptEdit`), against the text the reader last held, and a reload takes it up with that
 * read at once, however the older page left it (`checksOnTakeUp`), under a key of its own, its
 * record standing as that page kept it.
 */
export const composerSend = defineWriteKind<ComposerSend, KeptComposerSend>({
  checksOnTakeUp: ({ request }) => request.edit?.olderBuild === true,
  // A carried refusal's request can move without changing the line its press joined (`target`).
  destination: ({ request }) =>
    isSessionSend(request) ? `session:${request.owner.sessionId}` : undefined,
  draft: (write) => write.detail.draft.draft.body,
  keep: (send) => {
    const { draft, mutationKey, request, rowKey, stoppedSend } = send;
    return {
      draft,
      mutationKey: savesHeldEdit(send) ? [HELD_EDIT_NAME, ...mutationKey] : mutationKey,
      request: keptRequestOf(request),
      rowKey: rowKey === request.sendKey ? undefined : rowKey,
      stoppedSend: stoppedSend === undefined ? undefined : keptRequestOf(stoppedSend),
    };
  },
  kept: keptComposerSend,
  // The build before this one takes such a save up in no editor (`HELD_EDIT_NAME`), so its Pending
  // changes lists it.
  keptInIndicator: savesHeldEdit,
  landed: refreshAfter,
  name: "composer",
  // The store holds each send by its name and under each prefix of it, which the composers read
  // their sends by (`useHeldSend`, `useHeldSendsUnder`).
  named: (send) => send.mutationKey,
  recoverInIndicator: isInboxComposeIssueComment,
  // A server of this build refuses a save of a comment's body that sends no `If-Match`
  // (`400 PRECONDITION_REQUIRED`), and this build sends one with every save of an edit held to the
  // body its editor read: that refusal answered the request a build before this one made of the
  // record, with no `If-Match` (`HELD_EDIT_NAME`), and stored nothing.
  refusalOfAnotherBuild: (send, refusal) =>
    savesHeldEdit(send) &&
    refusal.kind === "api" &&
    refusal.status === 400 &&
    refusal.code === "PRECONDITION_REQUIRED",
  restore: ({ draft, mutationKey: kept, request, rowKey, stoppedSend }) => {
    const mutationKey = kept[0] === HELD_EDIT_NAME ? kept.slice(1) : kept;
    return {
      draft: { ask: draft.ask, draft: restoredDraft(draft.draft) },
      mutationKey:
        request.owner.kind === "session" && isComposeSend(mutationKey)
          ? releasedComposeName(request.sendKey)
          : mutationKey,
      request: restoredRequest(request),
      restored: true,
      rowKey: rowKey ?? request.sendKey,
      stoppedSend: stoppedSend === undefined ? undefined : restoredRequest(stoppedSend),
    };
  },
  // An older build's kept edit is made from its record, which reads the comment against the text
  // the reader last held, never from the request it went out as. A save held to the body its
  // editor read is made from its record too, through the default save (`sendAttempt`), held to
  // the `If-Match` the record keeps and never to one read since. A send an older page kept on a
  // message route whose key carried nothing goes on the comment routes, not as the message-route
  // request it was planned as. Every other request is made again as it last went out.
  resume: ({ draft, request }, wire, carried) => {
    const { edit } = request;
    if (edit?.olderBuild === true) return checkKeptEdit(edit.id, draft.draft.body);
    return edit !== undefined ||
      wire === null ||
      (request.messageRoute === true && carried === null)
      ? sendAttempt(request, carried)
      : (bounds) => api.send(wire, bounds);
  },
  started: (client, write, settled, late) => {
    if (write.presentation === "indicator" && isInboxComposeIssueComment(write.detail)) return;
    const name = write.detail.mutationKey;
    if (late) {
      hold(client, pastDeadlineKey(name), () => settled);
      return;
    }
    // Past its deadline the request is not refused: it goes on under `pastDeadlineKey`, held
    // before the name lets go, so a hold on the name never drops between them.
    hold(client, name, () => {
      const { promise, reject, resolve } = Promise.withResolvers<unknown>();
      const deadline = setTimeout(() => {
        hold(client, pastDeadlineKey(name), () => settled);
        resolve(undefined);
      }, SEND_DEADLINE_MS);
      settled.then(resolve, reject).finally(() => clearTimeout(deadline));
      return promise;
    });
  },
});

const views = new WeakMap<Write, HeldSend>();

/** `write`, a composer's send, as its composers read it: one value while the write stands. A
 *  stopped send whose draft the reader has carried to another address reads as stopped there in
 *  words of its own (`SendMovedError`): the first write may have been posted or delivered where
 *  it went, as what it was there. */
function heldSend(write: Write<ComposerSend>): HeldSend | undefined {
  // A newly opened Inbox dialog cannot take or act on a recovered write.
  if (write.presentation === "indicator" && isInboxComposeIssueComment(write.detail)) {
    return undefined;
  }
  let held = views.get(write);
  if (held !== undefined) return held;
  const { request, stoppedSend } = write.detail;
  const base = {
    draft: write.detail.draft,
    focus: write.detail.focus,
    id: write.id,
    mutationKey: write.detail.mutationKey,
    pressedAt: write.pressedAt,
    request,
    restored: write.detail.restored,
    rowKey: write.detail.rowKey,
    signingOutElsewhere: write.signingOutElsewhere,
  };
  switch (write.status) {
    case "made":
      return undefined;
    case "queued":
      held = write.sent ? { ...base, status: "sending" } : { ...base, status: "waiting" };
      break;
    case "sending":
      held = { ...base, status: "sending" };
      break;
    case "late":
      held = { ...base, status: "late", stopping: write.stopping };
      break;
    case "refused": {
      const refusal = stoppedSend === undefined ? write.refusal : new SendMovedError(stoppedSend);
      held = {
        ...base,
        refusal,
        status: "refused",
      };
      break;
    }
  }
  views.set(write, held);
  return held;
}

/** Every composer's send `rows` holds, as its composers read them. */
function heldIn(rows: readonly Write[]): HeldSend[] {
  const held: HeldSend[] = [];
  for (const row of rows) {
    const write = ofKind(row, composerSend);
    const view = write === undefined ? undefined : heldSend(write);
    if (view !== undefined) held.push(view);
  }
  return held;
}

/** The editor shows a send at its current address first, or the newest moved warning.
 *  Compose can also collect unconfirmed sends the editor does not show. */
function heldUnder(
  rows: readonly Write[],
  mutationKey: MutationKey,
  address?: Address,
  additional?: RefusedSend[]
): HeldSend | undefined {
  const name = hashKey(sendName(mutationKey));
  const compose = address !== undefined && isComposeSend(mutationKey);
  let primary: HeldSend | undefined;
  let movedPrimary: HeldSend | undefined;
  for (let i = rows.length - 1; i >= 0; i--) {
    const row = rows[i];
    if (row === undefined) continue;
    const write = ofKind(row, composerSend);
    if (write === undefined || hashKey(write.detail.mutationKey) !== name) continue;
    const held = heldSend(write);
    if (held === undefined) continue;
    const here =
      address === undefined || held.status !== "refused" || sameAddress(held.request, address);
    if (here && primary === undefined) {
      if (additional === undefined) return held;
      primary = held;
    } else if (
      held.status === "refused" &&
      endedWithoutVerdict(held.refusal) &&
      (!compose || !isRefusal(held.refusal))
    ) {
      if (!here) movedPrimary ??= held;
      additional?.push(held);
    }
  }
  if (primary === undefined) additional?.shift();
  return primary ?? movedPrimary;
}

/** `detail`, the record of a refused send whose refusal is `refusal`, carried to `to` by the
 *  reader's own move (`HeldSends.carry`): the request goes there, unless the send was stopped,
 *  whose key is used only at its own address. The statement it is on is `to`'s, so a send the
 *  issue page's box carries off a statement is on none, and it keeps none of the mentions the box
 *  wrote for the reply it leaves (`SentRequest.seeds`). `at` is the words and kind of a margin
 *  compose the reader takes the draft into (`carryInto`), another address of the same owner unless
 *  it names the stopped send's own words in its own kind (`sameAddress`): other words, the same
 *  words at another occurrence, or another kind there take the draft on under a new key. */
function carriedTo(
  { stoppedSend, ...detail }: ComposerSend,
  refusal: Error,
  to: CarriedAddress,
  at?: Pick<SentRequest, "anchor" | "kind">
): ComposerSend {
  const carried = { ...detail.request, ...to, seeds: undefined, statement: to.statement, ...at };
  const stopped = stoppedSend ?? (refusal instanceof SendStoppedError ? detail.request : undefined);
  if (stopped === undefined) return { ...detail, request: carried };
  if (sameAddress(stopped, carried)) return { ...detail, request: stopped };
  return {
    ...detail,
    request: { ...carried, sendKey: stoppedSend === undefined ? newSendKey() : carried.sendKey },
    stoppedSend: stopped,
  };
}

/** Whether the refused send `held` holds already what a keep of `draft` would write over it
 *  (`HeldSends.keep`): the same text and replacement, and the same ask - whether it takes more
 *  than one answer, its urgency, and each option's id, label and description, in order. Compared
 *  by value, since a composer builds each keep afresh from its fields. */
function holdsAlready(held: HeldSend, { ask, draft }: HeldDraft): boolean {
  const options = held.draft.ask.options;
  return (
    draft.body === held.draft.draft.body &&
    draft.replacement === held.draft.draft.replacement &&
    ask.multiple === held.draft.ask.multiple &&
    ask.urgency === held.draft.ask.urgency &&
    ask.options.length === options.length &&
    ask.options.every(
      (option, at) =>
        option.id === options[at]?.id &&
        option.label === options[at]?.label &&
        option.description === options[at]?.description
    )
  );
}

/** Whether the refused send `held`'s request holds already the mentions a keep by the issue
 *  page's box carries (`HeldDraft.seeds`), in order, where none and an empty list are alike
 *  (`heldSeeds`): a keep of an equal draft with other mentions still writes them. */
function holdsSeeds(held: HeldSend, seeds: HeldDraft["seeds"]): boolean {
  const kept = seeds ?? [];
  const holds = heldSeeds(held.request);
  return (
    kept.length === holds.length &&
    kept.every((seed, at) => seed.target === holds[at]?.target && seed.text === holds[at]?.text)
  );
}

/**
 * The app's held sends, as its composers read and make them, over the one write store
 * (`writesOf`). A generic composer holds one send; Inbox Compose keeps earlier sends recoverable
 * under the same dialog and recipient name, including when it sends to another issue.
 */
export class HeldSends {
  readonly #writes: Writes;

  constructor(writes: Writes) {
    this.#writes = writes;
  }

  /** Calls `listener` whenever any write the store holds changes. */
  subscribe(listener: () => void): () => void {
    return this.#writes.subscribe(listener);
  }

  get(mutationKey: MutationKey, address?: Address): HeldSend | undefined {
    return heldUnder(this.#writes.picked({ named: sendName(mutationKey) }), mutationKey, address);
  }

  /** Closes one dialog's recovery surface. Explicit Discard drops only its own sends. */
  closeCompose(prefix: MutationKey, action: "close" | "discard"): void {
    for (const row of this.#writes.picked({ under: prefix })) {
      const write = ofKind(row, composerSend);
      if (write?.presentation !== "composer") continue;
      if (action === "discard") {
        this.#writes.discard(write.id);
        continue;
      }
      const { detail } = write;
      const mutationKey =
        detail.request.owner.kind === "session"
          ? releasedComposeName(detail.request.sendKey)
          : detail.mutationKey;
      this.#writes.releaseComposer(write.id, composerSend, { ...detail, mutationKey });
    }
  }

  /** Clears every Dispatch refusal at this address. Returns the send to retry under its key,
   *  or the newest Dispatch refusal for `requestFor`. */
  #replaceComposeRefusals(
    mutationKey: MutationKey,
    next: SentRequest,
    visibleDraft: SentDraft
  ): RefusedComposeWrite | undefined {
    const rows = this.#writes.picked({ named: mutationKey });
    const name = hashKey(mutationKey);
    const now = Date.now();
    let retry: RefusedComposeWrite | undefined;
    let definitive: RefusedComposeWrite | undefined;
    for (let i = rows.length - 1; i >= 0; i--) {
      const row = rows[i];
      if (row === undefined) continue;
      const write = ofKind(row, composerSend);
      if (write?.status !== "refused" || hashKey(write.detail.mutationKey) !== name) continue;
      const { draft, request } = write.detail;
      if (!sameAddress(request, next)) continue;
      // Compose treats a 4xx as Dispatch's verdict even after an unanswered attempt.
      if (isRefusal(write.refusal) || refusedByDispatch(write.refusal)) {
        definitive ??= write;
        this.#writes.supersede(write.id);
        continue;
      }
      // A kept error can predate the key's expiry. A retry queued but not yet sent can also
      // inherit a key that went out before, so the age check must not depend on `write.sent`.
      // A remount can reseed a mention the request already supplied. In that case the editor
      // text differs, but the prepared draft still matches the one originally sent.
      if (
        retry === undefined &&
        retriesUnderItsKey(write.refusal) &&
        !keyExpired(request.sendKey, now) &&
        ((draft.draft.body === visibleDraft.body &&
          draft.draft.replacement === visibleDraft.replacement) ||
          unedited(request, next))
      ) {
        retry = write;
      }
    }
    return retry ?? definitive;
  }

  /** Whether a send under `mutationKey` is out now - from the task that starts it on. */
  sendingNow(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && held.status !== "refused";
  }

  /** Tells `listener` what becomes of every held send from now on. */
  onOutcome(listener: (outcome: HeldSendOutcome) => void): () => void {
    return this.#writes.onOutcome((outcome) => {
      const write = ofKind(outcome.write, composerSend);
      const send = write === undefined ? undefined : heldSend(write);
      if (send === undefined) return;
      listener(
        outcome.kind === "landed"
          ? { answer: outcome.answer, kind: "landed", readBack: outcome.readBack, send }
          : { kind: outcome.kind, send }
      );
    });
  }

  /** Sends `request` under `mutationKey` and holds it until it lands - unless a send under that
   *  name is out already, which refuses this one: a composer holds one draft. A refused send's
   *  entry gives way to the new one, its Retry, which is no Discard: a margin compose's mark stays
   *  in the document for it, and what the refused send kept stands for the reader's text until
   *  the new one's record is kept (`WriteSpec.takesPlaceOf`), so a storage that refuses the new
   *  record loses neither. The refused draft lives at its send's
   *  address, or at the one the reader carried it to (`carry`), so only a request to that address
   *  is its Retry (`sameAddress`): one from a composer its host has moved to another - another
   *  row's or thread's address, a Reply on a message - is refused too, and the refusal stands.
   *  Inbox Compose can send at another address without changing an earlier request. A save of
   *  an edit goes as the one request its press makes (`commentEditRequest`), kept from the press,
   *  through the host's save (`editAttempt`); its unedited Retry under its key makes that request
   *  again from the send's own record, the `If-Match` that press read with it, whatever request a
   *  build before this one kept beside the record. An edit an older build kept is never sent: it
   *  is no press, and its Check again reads (`retry`). An Inbox send keeps `focus`, the press it
   *  began under: the one armed now, unless its composer read something first
   *  (`useComposerSend`'s `prepare`), when it is the press Send was made with. */
  send(
    mutationKey: MutationKey,
    request: SentRequest,
    visibleDraft = request.draft,
    focus: WritePress = pressOfWrite()
  ): boolean {
    const held = this.get(mutationKey);
    if (held !== undefined && held.status !== "refused") return false;
    if (request.edit?.olderBuild === true) return false;
    let wire: WriteRequest | undefined;
    let takesPlaceOf: number | undefined;
    let retry: Pick<ComposerSend, "restored" | "rowKey"> | undefined;
    if (isComposeSend(mutationKey)) {
      const prior = this.#replaceComposeRefusals(mutationKey, request, visibleDraft);
      if (prior !== undefined) {
        retry = prior.detail;
        if (retriesUnderItsKey(prior.refusal)) {
          request = prior.detail.request;
          wire = this.#writes.requestOf(prior.id);
          this.#writes.supersede(prior.id);
        } else {
          request = requestFor(prior.detail.request, prior.refusal, request);
        }
      }
    } else if (held !== undefined) {
      if (!sameAddress(held.request, request)) return false;
      retry = held;
      takesPlaceOf = held.id;
    }
    const method = sendMethod(request);
    const { edit, owner } = request;
    const save =
      edit?.ifMatch === undefined
        ? undefined
        : { edit, request: commentEditRequest(edit, sentBody(request)) };
    this.#writes
      .run({
        detail: {
          draft: { ask: request.ask, draft: visibleDraft },
          focus: inboxThreadSentBy(mutationKey) === undefined ? undefined : focus,
          mutationKey: sendName(mutationKey),
          request,
          restored: retry?.restored,
          rowKey: retry?.rowKey ?? request.sendKey,
        },
        issue: owner.kind === "issue" ? owner.issueKey : undefined,
        key: request.sendKey,
        kind: composerSend,
        // What a row names the send, and what it says the send may have been once it ends
        // without Dispatch's verdict: a message delivered, a comment posted.
        label: SEND_KIND_WORDS[sendKind(request)].label,
        made: SEND_KIND_WORDS[sendKind(request)].made,
        presentation: "composer",
        takesPlaceOf,
        target:
          owner.kind === "session" && request.edit === undefined
            ? `session:${owner.sessionId}`
            : undefined,
        ...(save !== undefined
          ? { request: save.request, write: editAttempt(save.edit, save.request, request) }
          : wire === undefined
            ? { method, write: sendAttempt(request, this.#writes.carried(request.sendKey)) }
            : { request: wire }),
      })
      .catch(() => {});
    return true;
  }

  /** Stops trying the late send under `mutationKey` (Stop trying). Says whether it stopped one. */
  stop(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && this.#writes.stop(held.id);
  }

  /** Drops the refused or still waiting send under `mutationKey`, its draft and refusal with it,
   *  and says whether there was one. A send discarded before its first attempt never goes out, so
   *  its press gives no mark: the store ends its run as the send ends (`endNamedWrite`). */
  discard(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && this.#writes.discard(held.id);
  }

  /** Keeps what the reader wrote over a refusal. Its composer keeps its draft as it unmounts, as
   *  the page goes, and a short wait after it mounts as well as after each change, so one that
   *  mounts over a refusal keeps the very draft the send holds. A keep of what the send holds
   *  already writes nothing (`holdsAlready`): writing it again would only rewrite the entry and
   *  draw everything that reads the store again, for no change.
   *
   *  The issue page's box keeps with it the mentions it holds then (`HeldDraft.seeds`): they
   *  replace the request's (`SentRequest.seeds`), so a box that mounts again over the send takes
   *  out those and no link the reader wrote. A keep that carries none leaves the request none, and
   *  a keep of the draft the send holds already still writes where its mentions are not the
   *  request's (`holdsSeeds`). The box alone writes them, so every other composer's request holds
   *  none before the keep and after. */
  keep(mutationKey: MutationKey, { seeds, ...draft }: HeldDraft): void {
    // The dialog holds the unsent editor text. Recovery outside it shows exactly what went out.
    if (isComposeSend(mutationKey)) return;
    const held = this.get(mutationKey);
    if (held?.status !== "refused") return;
    if (holdsAlready(held, draft) && holdsSeeds(held, seeds)) return;
    this.#writes.amend(held.id, composerSend, (detail) => {
      const { seeds: _held, ...request } = detail.request;
      const kept = seeds === undefined || seeds.length === 0 ? request : { ...request, seeds };
      return { ...detail, draft, request: kept };
    });
  }

  /** Re-addresses the refused send under `mutationKey`: a margin compose's kind switch after a
   *  refusal retypes its mark, and its Retry sends to the retyped one. */
  readdress(mutationKey: MutationKey, request: SentRequest): void {
    const held = this.get(mutationKey);
    if (held?.status === "refused") {
      this.#writes.amend(held.id, composerSend, (detail) => ({ ...detail, request }));
    }
  }

  /** Carries the refused send under `mutationKey` from `from` to `to`, where the reader moved its
   *  composer with a control of the composer's own - Cancel reply, an Agents row's issue pick: the
   *  draft goes with that move, and its refusal with it, so its Retry and its next Send go from
   *  there. Only a refusal whose draft lives at `from`, the address the composer showed before
   *  the move, goes along (`sameAddress`): one the host moved the composer off stays with the
   *  address it was written for. A refusal Dispatch gave judged the send's key, so that Retry is
   *  a new write anyway. A send the reader stopped may have landed where it went, so its key is
   *  used only there: carried away, it keeps the request it went out as (`stoppedSend`) and the
   *  draft goes on under a key nothing has gone out under, its refusal saying the first may have
   *  been posted or delivered (`SendMovedError`); carried back, it is that request again, under
   *  its own key. A move of the host's carries nothing (`send`). */
  carry(mutationKey: MutationKey, from: Address, to: CarriedAddress): void {
    // Compose derives its refusal from the new address, without changing any stored request.
    if (isComposeSend(mutationKey)) return;
    const held = this.get(mutationKey);
    if (held?.status !== "refused" || !sameAddress(held.request, from)) return;
    this.#writes.amend(held.id, composerSend, (detail) => carriedTo(detail, held.refusal, to));
  }

  /** Carries the refused send under `mutationKey` to `to` as `carry` does, and into the composer
   *  named `into`: the reader's own move ended the composer the send was made in - the phone
   *  thread composer's Cancel reply - and `into` is the one that shows `to`, the docked composer
   *  at the issue's own address, which has taken the send's draft into its field. A composer
   *  takes a carried draft only while it holds no send of its own, out or refused
   *  (`DraftIntake`), so the send carried in is the only one under `into`. The margin carries a
   *  stopped compose set aside (`setAside`) into the newer compose that took its place this way,
   *  at its words and in its kind (`at`), when the reader presses Use my draft there. */
  carryInto(
    mutationKey: MutationKey,
    into: MutationKey,
    to: CarriedAddress,
    at?: Pick<SentRequest, "anchor" | "kind">
  ): void {
    const held = this.get(mutationKey);
    if (held?.status !== "refused") return;
    this.#writes.amend(held.id, composerSend, (detail) => ({
      ...carriedTo(detail, held.refusal, to, at),
      mutationKey: sendName(into),
    }));
  }

  /** Moves the refused send under `mutationKey` to the name `into`, and nothing else: its
   *  request, its key, its draft and its refusal stay as they are, since no address moves. The
   *  margin sets a stopped compose aside this way when a newer compose on its document takes its
   *  place, under a name no composer sends from (`marginComposeKeptKey`), and puts it back under
   *  its compose's own name the same way once no compose is open there (`useMarginSheet`). */
  setAside(mutationKey: MutationKey, into: MutationKey): void {
    const held = this.get(mutationKey);
    if (held?.status !== "refused") return;
    this.#writes.amend(held.id, composerSend, (detail) => ({
      ...detail,
      mutationKey: sendName(into),
    }));
  }

  /** Sends the refused send under `mutationKey` again as a press of its own. Every Retry but a
   *  mounted composer's is this one body - a session row's, and the margin's own re-send once it
   *  has written a refused compose's mark again and re-addressed the send to it - so what those
   *  carry is decided in one place: the request the store holds now, so the retry names the mark
   *  the margin wrote, and the draft the store holds, which the composer writes what the reader
   *  wrote over the refusal into. A composer on screen builds its own Retry from the fields the
   *  reader has in front of them instead (`MentionComposer`'s `sentRequest`), through the same
   *  `requestFor`. Unedited, that is the refused request itself, picked delivery mode included:
   *  it goes under its own key where the send ended without Dispatch's verdict, so Dispatch
   *  makes one message of the two. Edited, it is another message, in the mode this one went in,
   *  under a key of its own. A refusal Dispatch gave is its verdict on that send's key, so that
   *  attempt too goes out under a key of its own (`requestFor`): a second body under the
   *  answered key would be replayed that verdict or refused outright. An edit an older build kept
   *  is never saved again, so its Retry - the composer's Check again - is no press of its own: the
   *  store reads the comment again for the write it holds (`Writes.retry`), as Pending changes'
   *  Check again does, and the record that build kept stays as it was kept until the write goes
   *  (`Entry.takenUpFrom`). */
  retry(mutationKey: MutationKey): void {
    const held = this.get(mutationKey);
    if (held?.status !== "refused") return;
    if (held.request.edit?.olderBuild === true) {
      this.#writes.retry(held.id);
      return;
    }
    const { sendKey: _refused, ...addressed } = held.request;
    this.send(
      mutationKey,
      requestFor(held.request, held.refusal, {
        ...addressed,
        ask: held.draft.ask,
        draft: held.draft.draft,
      })
    );
  }
}

const facades = new WeakMap<Writes, HeldSends>();

/** The held sends that live with `client`: its write store's composer sends. */
export function heldSends(client: QueryClient): HeldSends {
  const writes = writesOf(client);
  let facade = facades.get(writes);
  if (facade === undefined) {
    facade = new HeldSends(writes);
    facades.set(writes, facade);
  }
  return facade;
}

export function useHeldSends(): HeldSends {
  return heldSends(useQueryClient());
}

/** The held send under `mutationKey`, as shown at the dialog's address when supplied. */
export function useHeldSend(
  mutationKey: MutationKey | undefined,
  address?: Address
): HeldSend | undefined {
  const key =
    mutationKey === undefined
      ? ""
      : hashKey(address === undefined ? mutationKey : [mutationKey, address]);
  const held = useWriteSelection(
    key,
    mutationKey === undefined ? [] : [{ named: sendName(mutationKey) }],
    (rows) => (mutationKey === undefined ? undefined : heldUnder(rows, mutationKey, address))
  );
  return useMemo(() => {
    if (held?.status !== "refused" || address === undefined || sameAddress(held.request, address)) {
      return held;
    }
    // Only the editor sees this projection. Recovery and retries still read the stored request.
    const { owner, replyTo, statement } = address;
    return {
      ...held,
      refusal: new SendMovedError(held.request),
      request: { ...held.request, owner, replyTo, statement },
    };
  }, [address, held]);
}

/** Unconfirmed sends beyond the active Compose editor's own warning and controls. */
export function useComposeAdditionalSends(
  mutationKey: MutationKey,
  address: Address | undefined
): readonly RefusedSend[] {
  const picks = address === undefined ? [] : [{ named: sendName(mutationKey) }];
  return useWriteSelection(hashKey([mutationKey, address]), picks, (rows) => {
    const additional: RefusedSend[] = [];
    if (address !== undefined) heldUnder(rows, mutationKey, address, additional);
    return additional;
  });
}

/** Every held send whose name starts with `prefix`, re-rendering only when one of them changes. */
export function useHeldSendsUnder(prefix: MutationKey): readonly HeldSend[] {
  return useWriteSelection(hashKey(prefix), [{ under: prefix }], heldIn);
}

/** Every held send to session `sessionId`, from any of its composers - the live view's presses,
 *  its Agents row's - in press order, re-rendering only when one of them changes. */
export function useHeldSendsTo(sessionId: string): readonly HeldSend[] {
  const destination = `session:${sessionId}`;
  return useWriteSelection(destination, [{ destination }], (rows) =>
    heldIn(rows).filter(
      ({ mutationKey, request, status }) =>
        isSessionSend(request) &&
        request.owner.sessionId === sessionId &&
        (status !== "refused" || !isComposeSend(mutationKey))
    )
  );
}

/** Calls `listener` each time a held send lands, is refused or is discarded while the caller is
 *  mounted. */
export function useHeldSendOutcomes(listener: (outcome: HeldSendOutcome) => void): void {
  const store = useHeldSends();
  const latest = useRef(listener);
  latest.current = listener;
  useEffect(() => store.onOutcome((outcome) => latest.current(outcome)), [store]);
}

/** Calls `listener` when a direct Send to `sessionId` lands while the caller is mounted, with the
 *  post Dispatch answered: the direct post, or, for a send an older page kept and this page made
 *  again on its message route, that route's message, which holds the same id. */
export function useSessionSendLandings(
  sessionId: string,
  listener: ((send: HeldSend, answer: CommentWithTrees | null) => void) | undefined
): void {
  const store = useHeldSends();
  const latest = useRef(listener);
  latest.current = listener;
  useEffect(
    () =>
      store.onOutcome((outcome) => {
        const { send } = outcome;
        const { request } = send;
        if (
          outcome.kind === "landed" &&
          isSessionSend(request) &&
          request.owner.sessionId === sessionId
        ) {
          // The write store erases the POST's result type; null means the answer was unavailable.
          latest.current?.(send, (outcome.answer ?? null) as CommentWithTrees | null);
        }
      }),
    [sessionId, store]
  );
}

/** The reply target a composer named `mutationKey` must show for a Reply tap on `target`: the
 *  comment or message a refusal is already held there, when one is and it names a different id,
 *  so the reader's Reply elsewhere redirects onto it instead of silently overwriting its draft -
 *  the docked composer's and the phone thread composer's `beginReply` both read this. The caller's
 *  own `sendingNow` guard must run first and refuse the tap while a send under `mutationKey` is
 *  out: an entry this reads can then only be refused or absent. */
export function redirectedReplyTarget(
  store: HeldSends,
  mutationKey: MutationKey,
  target: ReplyTarget
): ReplyTarget {
  const heldReply = store.get(mutationKey)?.request.replyTo;
  return heldReply !== undefined && heldReply !== null && heldReply.id !== target.id
    ? heldReply
    : target;
}

/** A host's reply for its composer under `mutationKey`, as state: it starts as the reply the send
 *  the store holds there - out, or refused - was sent with, so a host that mounts again shows that
 *  send under the reply it answers, and as none otherwise. The third value says the reply is still
 *  that one, drawn again as the host mounted, with no set since - the reader's Reply, their end of
 *  it: the composer shows it with its draft and its refusal and takes no focus for it
 *  (`MentionComposer`'s `replyKept`), since the Reply that asked for the focus has ended. */
export function useHeldReplyTo(
  mutationKey: MutationKey
): [ReplyTarget | null, Dispatch<SetStateAction<ReplyTarget | null>>, boolean] {
  const store = useHeldSends();
  const [replyTo, setReplyTo] = useState<ReplyTarget | null>(
    () => store.get(mutationKey)?.request.replyTo ?? null
  );
  const [kept, setKept] = useState(replyTo !== null);
  const set = useCallback<Dispatch<SetStateAction<ReplyTarget | null>>>((next) => {
    setKept(false);
    setReplyTo(next);
  }, []);
  return [replyTo, set, kept];
}
