import type { CommentWithTrees } from "@legion/contracts";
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

import { api, apiErrorMessage, NETWORK_ERROR_MESSAGE, type WriteRequest } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { agentCommentsQuery, inboxKey } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { holdReadThrough, pressThroughReads } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { pastDeadlineKey } from "../../hooks/useSending";
import { newSendKey } from "../../lib/send-key";
import { readInboxAfterSend } from "../inbox/inbox-read-back";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { commentQuery } from "../refs/reference-target";
import {
  EarlierTryKeptError,
  endedWithoutVerdict,
  keyExpired,
  refusedByDispatch,
  retriesUnderItsKey,
  SEND_DEADLINE_MS,
  type Unseen,
} from "../writes/keyed-write";
import { useWriteSelection, writesOf } from "../writes/useWrites";
import { defineWriteKind, type IndicatorRow, ofKind } from "../writes/write-kind";
import type { Write } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import { SEND_KIND_WORDS } from "../writes/write-words";
import { commentListKey, type ReplyTarget } from "./composer-model";
import { KEPT_EDIT_WORDS } from "./composer-words";
import {
  type KeptComposerSend,
  keptComposerSend,
  keptRequestOf,
  restoredDraft,
  restoredRequest,
} from "./kept-sends";
import {
  type Address,
  type CarriedAddress,
  checkKeptEdit,
  commentEditRequest,
  editAttempt,
  heldSeeds,
  isSessionSend,
  KeptEditNotHeldError,
  KeptEditUncheckedError,
  requestFor,
  resentUnseen,
  SendMovedError,
  type SentDraft,
  type SentRequest,
  sameAddress,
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
  readonly focus?: WritePress;
  readonly rowKey: string;
  readonly restored?: true;
  readonly stoppedSend?: SentRequest;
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

export type HeldSendOutcome =
  | {
      readonly kind: "landed";
      readonly send: HeldSend;
      readonly answer: unknown;
      readonly readBack?: Promise<void>;
    }
  | { readonly kind: "discarded" | "refused"; readonly send: HeldSend };

function refreshAfter(client: QueryClient, send: Write<ComposerSend>): Promise<void> | void {
  return pressThroughReads(client, send.detail.focus ?? null, () => rereadAfter(client, send));
}

function rereadAfter(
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
      if (inInbox && request.replyTo !== null && request.replyTo.parentKind !== "ask") {
        keys.push(commentQuery(request.replyTo.id).queryKey);
      }
    } else {
      void readAfterOwnEdit(client, comments, request.edit.id);
    }
    if (!inInbox) keys.push(inboxKey);
    if (anchor !== undefined) keys.push(["artifact", anchor.artifact, "blocks"]);
    if (owner.kind === "issue") {
      keys.push(["events", owner.issueKey], ["issue", owner.issueKey]);
    } else {
      keys.push(["artifact", owner.artifactId], ["project", owner.project, "artifacts"]);
    }
  }
  for (const queryKey of keys) void client.invalidateQueries({ queryKey });
  if (!inInbox) return;
  return holdReadThrough(
    client,
    mutationKey,
    readInboxAfterSend(client, owner.kind !== "session"),
    focus ?? null
  );
}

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

const HELD_EDIT_NAME = "comment-body-save";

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

function rowOfCheckedEdit(write: Write<ComposerSend>): IndicatorRow | undefined {
  const { draft, request } = write.detail;
  if (request.edit?.olderBuild !== true) return undefined;
  const row = (line: string, retryLabel?: string): IndicatorRow => ({
    draft: draft.draft.body,
    line,
    retryLabel,
  });
  if (write.status === "late") return row(KEPT_EDIT_WORDS.checking);
  if (write.status !== "refused") return row(KEPT_EDIT_WORDS.checkingNow);
  const { refusal } = write;
  if (refusal instanceof KeptEditNotHeldError) return row(KEPT_EDIT_WORDS.notHeldInPending);
  return row(
    refusal instanceof KeptEditUncheckedError
      ? `${KEPT_EDIT_WORDS.readFailed} ${apiErrorMessage(refusal.cause, NETWORK_ERROR_MESSAGE)}`
      : KEPT_EDIT_WORDS.stopped,
    KEPT_EDIT_WORDS.checkAgain
  );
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
    savesHeldEdit(send) && refusal.kind === "api" && refusal.code === "PRECONDITION_REQUIRED",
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
  rowInIndicator: rowOfCheckedEdit,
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

const movedRefusals = new WeakMap<
  Error,
  { readonly refusal: SendMovedError; readonly request: SentRequest }
>();

function movedRefusal(refused: Error, request: SentRequest): SendMovedError {
  const known = movedRefusals.get(refused);
  if (known !== undefined && sameAddress(known.request, request)) return known.refusal;
  const refusal = new SendMovedError(request);
  movedRefusals.set(refused, { refusal, request });
  return refusal;
}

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
      const refusal =
        stoppedSend === undefined ? write.refusal : movedRefusal(write.refusal, stoppedSend);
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
    } else if (held.status === "refused" && endedWithoutVerdict(held.refusal)) {
      if (!here) movedPrimary ??= held;
      additional?.push(held);
    }
  }
  if (primary === undefined) additional?.shift();
  return primary ?? movedPrimary;
}

function addressedAs(
  { stoppedSend, ...detail }: ComposerSend,
  refusal: Error,
  request: SentRequest
): ComposerSend {
  const stopped = stoppedSend ?? (endedWithoutVerdict(refusal) ? detail.request : undefined);
  if (stopped === undefined) return { ...detail, request };
  if (sameAddress(stopped, request)) return { ...detail, request: stopped };
  return {
    ...detail,
    request: { ...request, sendKey: stoppedSend === undefined ? newSendKey() : request.sendKey },
    stoppedSend: stopped,
  };
}

function carriedTo(
  detail: ComposerSend,
  refusal: Error,
  to: CarriedAddress,
  at?: Pick<SentRequest, "anchor" | "kind">
): ComposerSend {
  return addressedAs(detail, refusal, {
    ...detail.request,
    ...to,
    seeds: undefined,
    statement: to.statement,
    ...at,
  });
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
  ): { readonly prior?: RefusedComposeWrite; readonly replaces: number[] } {
    const rows = this.#writes.picked({ named: mutationKey });
    const name = hashKey(mutationKey);
    const now = Date.now();
    const replaces: number[] = [];
    let retry: RefusedComposeWrite | undefined;
    let definitive: RefusedComposeWrite | undefined;
    for (let i = rows.length - 1; i >= 0; i--) {
      const row = rows[i];
      if (row === undefined) continue;
      const write = ofKind(row, composerSend);
      if (write?.status !== "refused" || hashKey(write.detail.mutationKey) !== name) continue;
      const { draft, request } = write.detail;
      if (!sameAddress(request, next)) continue;
      if (refusedByDispatch(write.refusal)) {
        definitive ??= write;
        replaces.push(write.id);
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
    return { prior: retry ?? definitive, replaces };
  }

  sendingNow(mutationKey: MutationKey, address?: Address): boolean {
    const held = this.get(mutationKey, address);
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

  send(
    mutationKey: MutationKey,
    request: SentRequest,
    visibleDraft = request.draft,
    focus: WritePress = pressOfWrite(),
    refused?: () => void
  ): boolean {
    const held = this.get(mutationKey);
    if (held !== undefined && held.status !== "refused") return false;
    if (request.edit?.olderBuild === true) return false;
    let wire: WriteRequest | undefined;
    let takesPlaceOf: number | readonly number[] | undefined;
    let unseen: Unseen | undefined;
    let retry: Pick<ComposerSend, "restored" | "rowKey"> | undefined;
    if (isComposeSend(mutationKey)) {
      const { prior, replaces } = this.#replaceComposeRefusals(mutationKey, request, visibleDraft);
      takesPlaceOf = replaces;
      if (prior !== undefined) {
        retry = prior.detail;
        if (retriesUnderItsKey(prior.refusal)) {
          request = prior.detail.request;
          wire = this.#writes.requestOf(prior.id);
          unseen = prior.unseen;
          replaces.push(prior.id);
        } else {
          request = requestFor(prior.detail.request, prior.refusal, request);
        }
      }
    } else if (held !== undefined) {
      if (!sameAddress(held.request, request)) return false;
      retry = held;
      takesPlaceOf = held.id;
      unseen = resentUnseen(
        { ...held, unseen: this.#writes.picked({ id: held.id })[0]?.unseen },
        request
      );
      if (
        request.messageRoute === true
          ? this.#writes.carried(request.sendKey) !== null
          : sendKind(request) === "comment"
      ) {
        wire = this.#writes.requestUnderKey(held.id, request.sendKey);
      }
    }
    const method = sendMethod(request);
    const { edit, owner } = request;
    const save =
      edit?.ifMatch === undefined
        ? undefined
        : { edit, request: commentEditRequest(edit, sentBody(request)) };
    if (!this.#writes.retireEarlierTries(takesPlaceOf, request.sendKey)) {
      throw new EarlierTryKeptError();
    }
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
        earlierTriesRetired: true,
        kind: composerSend,
        label: SEND_KIND_WORDS[sendKind(request)].label,
        made: SEND_KIND_WORDS[sendKind(request)].made,
        presentation: "composer",
        press: focus,
        refused,
        takesPlaceOf,
        target:
          owner.kind === "session" && request.edit === undefined
            ? `session:${owner.sessionId}`
            : undefined,
        unseen,
        ...(save !== undefined
          ? { request: save.request, write: editAttempt(save.edit, save.request, request) }
          : wire === undefined
            ? { method, write: sendAttempt(request, this.#writes.carried(request.sendKey)) }
            : { request: wire }),
      })
      .catch(() => {});
    return true;
  }

  stop(mutationKey: MutationKey, address?: Address): boolean {
    const held = this.get(mutationKey, address);
    return held !== undefined && this.#writes.stop(held.id);
  }

  discard(mutationKey: MutationKey, address?: Address): boolean {
    const held = this.get(mutationKey, address);
    return held !== undefined && this.#writes.discard(held.id);
  }

  stopRow(id: number): boolean {
    return this.#writes.stop(id);
  }

  discardRow(id: number): boolean {
    return this.#writes.discard(id);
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
      this.#writes.amend(held.id, composerSend, (detail) =>
        addressedAs(detail, held.refusal, request)
      );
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

  retry(mutationKey: MutationKey, address?: Address): boolean {
    const held = this.get(mutationKey, address);
    if (held?.status !== "refused") return true;
    if (held.request.edit?.olderBuild === true) return this.#writes.retry(held.id);
    const { sendKey: _refused, ...addressed } = held.request;
    try {
      this.send(
        mutationKey,
        requestFor(held.request, held.refusal, {
          ...addressed,
          ask: held.draft.ask,
          draft: held.draft.draft,
        })
      );
    } catch (error) {
      if (error instanceof EarlierTryKeptError) return false;
      throw error;
    }
    return true;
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

export function addressedSend(
  held: HeldSend | undefined,
  address: Address | undefined
): HeldSend | undefined {
  if (held?.status !== "refused" || address === undefined || sameAddress(held.request, address)) {
    return held;
  }
  const { owner, replyTo, statement } = address;
  return {
    ...held,
    refusal: movedRefusal(held.refusal, held.request),
    request: { ...held.request, owner, replyTo, statement },
  };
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
  return useMemo(() => addressedSend(held, address), [address, held]);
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
