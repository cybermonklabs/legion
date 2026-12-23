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
import { invalidateWaitingForPaused } from "../../api/query-client";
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

export interface HeldDraft {
  readonly ask: SentRequest["ask"];
  readonly draft: SentDraft;
  readonly seeds?: SentRequest["seeds"];
}

export interface ComposerSend {
  readonly mutationKey: readonly string[];
  readonly request: SentRequest;
  readonly draft: HeldDraft;
  /** The press the send began under (`pressOfWrite`), in memory only: the write keeps it live
   *  while it is out, and the surface holds it through the read the landing starts. */
  readonly focus?: WritePress;
  readonly rowKey: string;
  readonly restored?: true;
  readonly stoppedSend?: SentRequest;
}

type KeptEdit = string | { readonly base?: string; readonly id: string };

interface KeptEditSave {
  readonly blocks?: CarriedBlock[];
  readonly ifMatch: string;
}

type KeptSentRequest = Omit<SentRequest, "draft" | "edit" | "messageRoute" | "trimsBody"> & {
  readonly asWritten?: true;
  readonly commentRoutes?: true;
  readonly draft: KeptDraft;
  readonly edit: KeptEdit | null;
  readonly editSave?: KeptEditSave;
};

interface KeptComposerSend {
  readonly draft: { readonly ask: SentRequest["ask"]; readonly draft: KeptDraft };
  readonly mutationKey: readonly string[];
  readonly request: KeptSentRequest;
  readonly rowKey?: string;
  readonly stoppedSend?: KeptSentRequest;
}

export type HeldSend = {
  readonly id: number;
  readonly mutationKey: readonly string[];
  readonly request: SentRequest;
  readonly draft: HeldDraft;
  readonly focus?: WritePress;
  readonly pressedAt: number;
  readonly rowKey: string;
  readonly restored?: true;
  readonly signingOutElsewhere: boolean;
} & (
  | { readonly status: "waiting" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: Error }
);

type RefusedSend = Extract<HeldSend, { status: "refused" }>;
type RefusedComposeWrite = Extract<Write<ComposerSend>, { status: "refused" }>;

export function heldText(held: HeldSend): Pick<SentRequest, "draft" | "trimsBody"> {
  return { draft: held.draft.draft, trimsBody: held.request.trimsBody };
}

export function stoppable(held: HeldSend | undefined): boolean {
  return held?.status === "late" && !held.stopping;
}

/** What became of a held send: it landed, with Dispatch's answer (`null` for a landing it had no
 *  answer to give for) and the read its landing starts (`refreshAfter`), the server refused it, or
 *  the reader dropped its refusal. */
export type HeldSendOutcome =
  | {
      readonly kind: "landed";
      readonly send: HeldSend;
      readonly answer: unknown;
      readonly readBack?: Promise<void>;
    }
  | { readonly kind: "discarded" | "refused"; readonly send: HeldSend };

/** What a send that landed wrote, refreshed whether or not its composer is still on screen: the
 * caches it is named by its own request. It answers the read that draws the send: an Inbox reply's
 * Inbox read, held with the send's press, whose completion it shares with its host, or, for a
 * message to a session from outside the Inbox, the read of that session's conversation, for the
 * surface that sent it to hold with the send's press (`HeldSend.focus`). */
function refreshAfter(
  client: QueryClient,
  { detail: { focus, mutationKey, request } }: Write<ComposerSend>
): Promise<void> | void {
  const { anchor, owner } = request;
  const inInbox = inboxThreadSentBy(mutationKey) !== undefined;
  const keys: QueryKey[] = [];
  if (owner.kind === "session") {
    const conversation = agentCommentsQuery(owner.sessionId).queryKey;
    if (!inInbox) return invalidateWaitingForPaused(client, conversation);
    keys.push(conversation);
  } else {
    const comments = commentListKey(owner);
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

export const keptAsk = shape.record({
  multiple: shape.boolean,
  options: shape.array(
    shape.record({ description: shape.optional(shape.string), label: shape.string })
  ),
  urgency: shape.oneOf(...ASK_URGENCIES),
});

interface KeptMention {
  readonly end: number;
  readonly start: number;
  readonly target: string;
  readonly text: string;
}

export interface KeptDraft extends SentDraft {
  readonly mentions?: readonly KeptMention[];
}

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

const keptEdit = shape.either(
  shape.string,
  shape.record({ base: shape.optional(shape.string), id: shape.string })
) satisfies Shape<KeptEdit>;

const keptEditSave = shape.record({
  blocks: shape.optional(shape.array(shape.record({ from: shape.number, id: shape.string }))),
  ifMatch: shape.string,
}) satisfies Shape<KeptEditSave>;

export const keptAnchor = shape.either(
  shape.record({
    artifact: shape.string,
    mark_id: shape.string,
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

export const keptKind = shape.oneOf("ask", "comment", "suggestion");

export const keptOwner = shape.either(
  shape.record({ issueKey: shape.string, kind: shape.oneOf("issue") }),
  shape.record({
    artifactId: shape.string,
    kind: shape.oneOf("artifact"),
    project: shape.string,
  }),
  shape.record({ kind: shape.oneOf("session"), sessionId: shape.string })
);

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

export const keptSeeds = shape.array(shape.record({ target: shape.string, text: shape.string }));

export const keptStatement = shape.record({
  artifact: shape.string,
  quote: shape.string,
  row: shape.string,
});

const keptRequest = shape.record({
  anchor: shape.optional(keptAnchor),
  asWritten: shape.optional(shape.oneOf(true)),
  ask: keptAsk,
  commentRoutes: shape.optional(shape.oneOf(true)),
  draft: keptDraft,
  edit: shape.nullable(keptEdit),
  editSave: shape.optional(keptEditSave),
  kind: keptKind,
  mentions: shape.optional(shape.array(shape.string)),
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  owner: keptOwner,
  pickedDelivery: shape.optional(keptDelivery),
  plainDelivery: keptDelivery,
  replyTo: shape.nullable(keptReplyTo),
  seeds: shape.optional(keptSeeds),
  sendKey: shape.string,
  statement: shape.optional(keptStatement),
}) satisfies Shape<KeptSentRequest>;

const keptComposerSend = shape.record({
  draft: shape.record({ ask: keptAsk, draft: keptDraft }),
  mutationKey: shape.array(shape.string),
  request: keptRequest,
  rowKey: shape.optional(shape.string),
  stoppedSend: shape.optional(keptRequest),
}) satisfies Shape<KeptComposerSend>;

function sendName(mutationKey: MutationKey): readonly string[] {
  return mutationKey.map((part) => (typeof part === "string" ? part : JSON.stringify(part)));
}

function hold(client: QueryClient, mutationKey: MutationKey, answer: () => Promise<unknown>): void {
  client
    .getMutationCache()
    .build(client, { mutationFn: answer, mutationKey, networkMode: "always" })
    .execute(undefined)
    .catch(() => {});
}

function restoredEdit(edit: KeptEdit, kept: KeptEditSave | undefined): SentEdit {
  const { base, id } = typeof edit === "string" ? { base: undefined, id: edit } : edit;
  return kept === undefined
    ? { base, id, olderBuild: true, save: saveCommentEdit }
    : { base, blocks: kept.blocks, id, ifMatch: kept.ifMatch, save: saveCommentEdit };
}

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

const HELD_EDIT_NAME = "comment-body-save";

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

export function restoredDraft({ body, mentions, replacement }: KeptDraft): SentDraft {
  if (mentions === undefined) {
    return { body, replacement };
  }
  const written = [...mentions]
    .sort((one, other) => other.start - one.start)
    .reduce((text, mention) => {
      const { end, start } = mention;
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

export const INBOX_COMPOSE_COMMENT_KEY = ["inbox-compose-comment"] as const;

const INBOX_COMPOSE_SEND_PREFIX = ["agent-composer", "inbox-compose"] as const;

export function composeSendKey(dialogId: string, sessionId?: string): readonly string[] {
  const prefix = [...INBOX_COMPOSE_SEND_PREFIX, dialogId];
  return sessionId === undefined ? prefix : [...prefix, sessionId];
}

function isComposeSend(name: MutationKey): boolean {
  return partialMatchKey(name, INBOX_COMPOSE_SEND_PREFIX);
}

function releasedComposeName(sendKey: string): readonly string[] {
  return ["inbox-compose-session", sendKey];
}

function isInboxComposeIssueComment({ mutationKey, request }: ComposerSend): boolean {
  return (
    request.owner.kind === "issue" &&
    ((mutationKey.length === INBOX_COMPOSE_COMMENT_KEY.length &&
      mutationKey[0] === INBOX_COMPOSE_COMMENT_KEY[0]) ||
      isComposeSend(mutationKey))
  );
}

function savesHeldEdit({ request }: ComposerSend): boolean {
  return request.edit?.ifMatch !== undefined;
}

export const composerSend = defineWriteKind<ComposerSend, KeptComposerSend>({
  checksOnTakeUp: ({ request }) => request.edit?.olderBuild === true,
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
  keptInIndicator: savesHeldEdit,
  landed: refreshAfter,
  name: "composer",
  named: (send) => send.mutationKey,
  recoverInIndicator: isInboxComposeIssueComment,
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

function heldSend(write: Write<ComposerSend>): HeldSend | undefined {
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

function heldIn(rows: readonly Write[]): HeldSend[] {
  const held: HeldSend[] = [];
  for (const row of rows) {
    const write = ofKind(row, composerSend);
    const view = write === undefined ? undefined : heldSend(write);
    if (view !== undefined) held.push(view);
  }
  return held;
}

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

function holdsSeeds(held: HeldSend, seeds: HeldDraft["seeds"]): boolean {
  const kept = seeds ?? [];
  const holds = heldSeeds(held.request);
  return (
    kept.length === holds.length &&
    kept.every((seed, at) => seed.target === holds[at]?.target && seed.text === holds[at]?.text)
  );
}

export class HeldSends {
  readonly #writes: Writes;

  constructor(writes: Writes) {
    this.#writes = writes;
  }

  subscribe(listener: () => void): () => void {
    return this.#writes.subscribe(listener);
  }

  get(mutationKey: MutationKey, address?: Address): HeldSend | undefined {
    return heldUnder(this.#writes.picked({ named: sendName(mutationKey) }), mutationKey, address);
  }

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
      if (isRefusal(write.refusal) || refusedByDispatch(write.refusal)) {
        definitive ??= write;
        this.#writes.supersede(write.id);
        continue;
      }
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

  sendingNow(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && held.status !== "refused";
  }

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
   *  is no press, and its Check again reads (`retry`). Every send keeps `focus`, the press it
   *  began under, which the write keeps live while it is out (`WriteSpec.press`) and its surface
   *  holds through the read its landing starts - an Inbox reply's and a message to a session's
   *  (`refreshAfter`), or its host's (`MentionComposerProps.onSent`): the one armed now, unless
   *  its composer read something first (`useComposerSend`'s `prepare`), when it is the press Send
   *  was made with. */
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
          focus,
          mutationKey: sendName(mutationKey),
          request,
          restored: retry?.restored,
          rowKey: retry?.rowKey ?? request.sendKey,
        },
        issue: owner.kind === "issue" ? owner.issueKey : undefined,
        key: request.sendKey,
        kind: composerSend,
        label: SEND_KIND_WORDS[sendKind(request)].label,
        made: SEND_KIND_WORDS[sendKind(request)].made,
        presentation: "composer",
        press: focus,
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

  stop(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && this.#writes.stop(held.id);
  }

  discard(mutationKey: MutationKey): boolean {
    const held = this.get(mutationKey);
    return held !== undefined && this.#writes.discard(held.id);
  }

  keep(mutationKey: MutationKey, { seeds, ...draft }: HeldDraft): void {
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

  readdress(mutationKey: MutationKey, request: SentRequest): void {
    const held = this.get(mutationKey);
    if (held?.status === "refused") {
      this.#writes.amend(held.id, composerSend, (detail) => ({ ...detail, request }));
    }
  }

  carry(mutationKey: MutationKey, from: Address, to: CarriedAddress): void {
    if (isComposeSend(mutationKey)) return;
    const held = this.get(mutationKey);
    if (held?.status !== "refused" || !sameAddress(held.request, from)) return;
    this.#writes.amend(held.id, composerSend, (detail) => carriedTo(detail, held.refusal, to));
  }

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

  setAside(mutationKey: MutationKey, into: MutationKey): void {
    const held = this.get(mutationKey);
    if (held?.status !== "refused") return;
    this.#writes.amend(held.id, composerSend, (detail) => ({
      ...detail,
      mutationKey: sendName(into),
    }));
  }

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
    const { owner, replyTo, statement } = address;
    return {
      ...held,
      refusal: new SendMovedError(held.request),
      request: { ...held.request, owner, replyTo, statement },
    };
  }, [address, held]);
}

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

export function useHeldSendsUnder(prefix: MutationKey): readonly HeldSend[] {
  return useWriteSelection(hashKey(prefix), [{ under: prefix }], heldIn);
}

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

export function useHeldSendOutcomes(listener: (outcome: HeldSendOutcome) => void): void {
  const store = useHeldSends();
  const latest = useRef(listener);
  latest.current = listener;
  useEffect(() => store.onOutcome((outcome) => latest.current(outcome)), [store]);
}

/** Calls `listener` when a direct Send to `sessionId` lands while the caller is mounted, with
 *  Dispatch's answer and the read its landing starts (`HeldSendOutcome.readBack`). */
export function useSessionSendLandings(
  sessionId: string,
  listener:
    | ((send: HeldSend, answer: CommentWithTrees | null, readBack?: Promise<void>) => void)
    | undefined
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
          latest.current?.(
            send,
            (outcome.answer ?? null) as CommentWithTrees | null,
            outcome.readBack
          );
        }
      }),
    [sessionId, store]
  );
}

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
