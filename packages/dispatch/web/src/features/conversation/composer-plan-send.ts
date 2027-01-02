import type { QueryClient } from "@tanstack/react-query";
import type { RefObject } from "react";

import { beginNamedPress, type NamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { TIMING_ACTION, TIMING_MARK } from "../../lib/timing-contract";
import { addressNames, readAgentStates } from "../refs/agent-registry";
import type { DraftParties } from "../refs/draft-party-markdown";
import {
  type DraftPartyReader,
  loadDraftParties,
  loadedDraftPartyReader,
  readDraftParties,
} from "../refs/draft-party-reader";
import { mentionOptions } from "../refs/party-options";
import type { FollowedBlocks } from "./block-spans";
import {
  effectiveTargetsOf,
  modeTargetsOf,
  type PlainModes,
  replyInMode,
  resolveOutbound,
  resolvePlainDelivery,
} from "./composer-delivery";
import type { SeededMention } from "./composer-draft";
import type { ComposerKind, ComposerOwner, ReplyTarget } from "./composer-model";
import { type ComposedRequest, pickedDeliveryOf, sentRequestOf } from "./composer-request";
import { resolveSubmitReason, type SubmitReasonInput } from "./composer-send-reason";
import type { HeldSend } from "./held-sends";
import { type HostDraft, type PreparedComment, prepareHostedComment } from "./hosted-draft";
import type { SentDraft, SentRequest } from "./send-request";
import type { ComposerSend, PreparedSend } from "./useComposerSend";
import type { AgentsToReach } from "./useDraftDelivery";

function isIssueComment(
  owner: ComposerOwner,
  kind: ComposerKind,
  edit: unknown,
  replyTo: SentRequest["replyTo"]
): owner is Extract<ComposerOwner, { kind: "issue" }> {
  return (
    owner.kind === "issue" &&
    kind === "comment" &&
    edit === undefined &&
    replyTo?.parentKind !== "message"
  );
}

const ISSUE_COMMENT_ACTION = {
  "data-dd-action-name": TIMING_ACTION.issueComment,
  "data-timing-submit": "",
};

export function issueCommentAction(
  owner: ComposerOwner,
  kind: ComposerKind,
  edit: unknown,
  replyTo: SentRequest["replyTo"]
): typeof ISSUE_COMMENT_ACTION | undefined {
  return isIssueComment(owner, kind, edit, replyTo) ? ISSUE_COMMENT_ACTION : undefined;
}

interface DraftToSend {
  readonly closePicker: () => void;
  readonly dismissDiscardPrompt: () => void;
  readonly followedBlocks: RefObject<FollowedBlocks | undefined>;
  readonly hostSeeds: RefObject<readonly SeededMention[]>;
  readonly readBody: () => string;
  readonly readReplacement: () => string;
  readonly replySeeds: RefObject<readonly SeededMention[]>;
  readonly reseed: (
    draft: string,
    reader: DraftPartyReader | undefined,
    seeds: readonly SeededMention[]
  ) => { readonly body: string; readonly seeds: readonly SeededMention[] } | undefined;
  readonly seedPending: () => boolean;
}

interface SendInput {
  readonly client: QueryClient;
  readonly compose: (
    draft: SentDraft,
    modes: PlainModes,
    blocks: FollowedBlocks | undefined,
    seeds: readonly SeededMention[]
  ) => ComposedRequest;
  readonly draft: DraftToSend;
  readonly edit: { readonly body: string; readonly id: string } | undefined;
  readonly forgetUnsent: () => void;
  readonly hostDraft: HostDraft | undefined;
  readonly kind: ComposerKind;
  readonly outgoing: Pick<ComposerSend, "send">;
  readonly owner: ComposerOwner;
  readonly reach: AgentsToReach;
  readonly replyTo: ReplyTarget | null;
  readonly rereadComment: () => void;
  readonly submitInput: Omit<SubmitReasonInput, "body" | "preparedRefusal" | "replacement">;
  readonly unread: boolean;
}

interface PressedDraft {
  readonly blocks: FollowedBlocks | undefined;
  readonly body: string;
  readonly opening: readonly SeededMention[];
  readonly press: NamedPress | undefined;
  readonly replacement: string;
  readonly seedPending: boolean;
  readonly seeds: readonly SeededMention[];
}

interface AddressedSend {
  readonly addressed: DraftParties;
  readonly prepared: PreparedComment | undefined;
  readonly visibleBody: string;
  readonly sentBody: string;
}

function readSend(
  { draft, hostDraft }: SendInput,
  pressed: PressedDraft,
  reader: DraftPartyReader | undefined
): AddressedSend | undefined {
  const seeded = pressed.seedPending
    ? draft.reseed(pressed.body, reader, pressed.opening)
    : { body: pressed.body, seeds: pressed.opening };
  if (seeded === undefined || (hostDraft?.prepareComment !== undefined && reader === undefined)) {
    return undefined;
  }
  const prepared = prepareHostedComment(hostDraft, seeded.body, reader, seeded.seeds);
  const sentBody = prepared?.body ?? seeded.body;
  const addressed = prepared?.parties ?? readDraftParties(sentBody, reader);
  return addressed === undefined
    ? undefined
    : { addressed, prepared, sentBody, visibleBody: seeded.body };
}

function planSend(
  {
    client,
    compose,
    draft,
    edit,
    forgetUnsent,
    hostDraft,
    kind,
    owner,
    reach,
    replyTo,
    submitInput,
  }: SendInput,
  { blocks, press, replacement, seeds }: PressedDraft,
  { addressed, prepared, sentBody, visibleBody }: AddressedSend,
  refused: HeldSend | undefined
): PreparedSend | (() => Promise<PreparedSend>) | undefined {
  const modes = resolvePlainDelivery(owner, replyTo, addressed, reach.options);
  const composed = compose({ body: sentBody, replacement }, modes, blocks, seeds);
  const prior = refused?.request;
  const heldPicked = pickedDeliveryOf(prior, () => composed);
  const plan = resolveOutbound(sentBody, {
    heldPicked,
    owner,
    parties: addressed,
    plainMode: modes.plainMode,
    threadMode: modes.threadMode,
  });
  const reason = resolveSubmitReason(plan, {
    ...submitInput,
    body: visibleBody,
    preparedRefusal: prepared?.refusal,
    replacement,
  });
  if (reason !== undefined) return undefined;
  draft.dismissDiscardPrompt();
  draft.closePicker();
  const request = sentRequestOf(hostDraft !== undefined, refused, composed);
  if (
    isIssueComment(request.owner, request.kind, request.edit, request.replyTo) &&
    request.sendKey !== prior?.sendKey
  ) {
    registerNamedWrite(request.sendKey, press);
  }
  const next = {
    request,
    visibleDraft: prepared === undefined ? undefined : { body: visibleBody, replacement },
  };
  const targets = effectiveTargetsOf(owner, replyTo, addressed);
  const waitsForStates =
    request !== prior &&
    reach.read &&
    edit === undefined &&
    kind !== "ask" &&
    (replyTo?.thread === undefined || replyTo.thread.delivery === "steer") &&
    heldPicked === undefined &&
    targets.length > 0 &&
    plan.body === sentBody &&
    targets.join("\n") !== reach.statesKnownFor;
  if (waitsForStates) {
    return async () => {
      const rows = await readAgentStates(
        client,
        addressNames(modeTargetsOf(owner, replyTo, addressed))
      );
      const options = mentionOptions(rows, reach.labels);
      const late = resolvePlainDelivery(owner, replyTo, addressed, options);
      forgetUnsent();
      return {
        ...next,
        request: {
          ...request,
          plainDelivery: late.plainMode,
          replyTo: replyInMode(replyTo, late.threadMode),
        },
      };
    };
  }
  forgetUnsent();
  return next;
}

export function createSend(input: SendInput): (press: Event | undefined) => void {
  const { draft, edit, kind, outgoing, owner, replyTo } = input;
  return function send(press) {
    if (input.unread) {
      input.rereadComment();
      return;
    }
    const pressed: PressedDraft = {
      blocks: draft.followedBlocks.current,
      body: draft.readBody(),
      opening: draft.hostSeeds.current,
      press: isIssueComment(owner, kind, edit, replyTo)
        ? beginNamedPress(TIMING_MARK.issueComment, press, owner.issueKey)
        : undefined,
      replacement: draft.readReplacement(),
      seedPending: draft.seedPending(),
      seeds: draft.replySeeds.current,
    };
    outgoing.send((refused) => {
      const ready = readSend(input, pressed, loadedDraftPartyReader());
      if (ready !== undefined) return planSend(input, pressed, ready, refused);
      return async () => {
        const resolved = readSend(input, pressed, await loadDraftParties());
        if (resolved === undefined) return undefined;
        const planned = planSend(input, pressed, resolved, refused);
        return typeof planned === "function" ? planned() : planned;
      };
    });
  };
}
