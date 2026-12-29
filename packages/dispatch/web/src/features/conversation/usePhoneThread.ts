import type { MutationKey } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useMemo, useRef, useState } from "react";

import { useSending } from "../../hooks/useSending";
import {
  type ComposerOwner,
  type DraftIntake,
  hasUnsavedInput,
  type ReplyTarget,
  repliedThread,
} from "./composer-model";
import { redirectedReplyTarget, useHeldReplyTo, useHeldSends } from "./held-sends";
import type { CarriedAddress, SentDraft } from "./send-request";

export function threadRepliesSendKey(sendKey: MutationKey): MutationKey {
  return [...sendKey, "thread-card"];
}

export function threadReplySendKey(sendKey: MutationKey, commentId: string): MutationKey {
  return [...threadRepliesSendKey(sendKey), commentId];
}

export function phoneThreadComposerKey(sendKey: MutationKey): MutationKey {
  return [...sendKey, "phone-thread"];
}

export interface PhoneThread {
  readonly id: string | undefined;
  readonly holds: (commentId: string) => boolean;
  readonly replyTo: ReplyTarget | null;
  readonly replyFrom: string | undefined;
  readonly replyKept: boolean;
  readonly parked: SentDraft | undefined;
  readonly dropParked: () => void;
  readonly composerKey: MutationKey;
  readonly cardReplySending: boolean;
  readonly open: (commentId: string) => void;
  readonly beginReply: (target: ReplyTarget, action?: "reply" | "quote") => boolean;
  readonly dockedIntake: RefObject<DraftIntake | null>;
  readonly threadIntake: RefObject<DraftIntake | null>;
  readonly cancelReply: (draft: SentDraft) => void;
  readonly endReply: () => void;
  readonly leave: () => void;
  readonly hide: () => void;
}

export function usePhoneThread({
  isPhoneViewport,
  owner,
  sendKey,
  sendingNow,
}: {
  readonly isPhoneViewport: boolean;
  readonly owner: ComposerOwner;
  readonly sendKey: MutationKey;
  readonly sendingNow: () => boolean;
}): PhoneThread {
  const store = useHeldSends();
  const [openId, setOpenId] = useState<string>();
  const composerKey = useMemo(() => phoneThreadComposerKey(sendKey), [sendKey]);
  const [replyTo, setReplyTo, replyKept] = useHeldReplyTo(composerKey);
  const [replyFrom, setReplyFrom] = useState(replyTo?.id);
  const [parked, setParked] = useState<SentDraft>();
  const dockedIntake = useRef<DraftIntake>(null);
  const threadIntake = useRef<DraftIntake>(null);
  const [outlived, setOutlived] = useState(false);
  const cardReplyKey = useMemo(() => threadReplySendKey(sendKey, openId ?? ""), [openId, sendKey]);
  const { sending: cardReplySending, sendingNow: cardReplySendingNow } = useSending(cardReplyKey, {
    untilDeadline: true,
  });
  const { sending: composerSending } = useSending(composerKey, { untilDeadline: true });
  const replySending = composerSending && replyTo !== null;
  useEffect(() => {
    if (isPhoneViewport || outlived) return;
    if (openId !== undefined && cardReplySending) {
      setOutlived(true);
      return;
    }
    if (replySending && replyTo !== null) {
      setOpenId(repliedThread(replyTo));
      setOutlived(true);
      return;
    }
    if (openId !== undefined) setOpenId(undefined);
  }, [cardReplySending, isPhoneViewport, openId, outlived, replySending, replyTo]);
  const holds = useCallback(
    (commentId: string) =>
      commentId === openId || (replyTo !== null && commentId === repliedThread(replyTo)),
    [openId, replyTo]
  );
  const endReply = () => {
    store.discard(composerKey);
    setReplyTo(null);
    setParked(undefined);
  };
  const cancelReply = (draft: SentDraft) => {
    const to: CarriedAddress = { owner, replyTo: null };
    if (store.get(composerKey) === undefined && !hasUnsavedInput(draft.body, draft.replacement)) {
      setReplyTo(null);
      return;
    }
    if (dockedIntake.current?.take(draft, to) === true) {
      store.carryInto(composerKey, sendKey, to);
      setReplyTo(null);
      return;
    }
    setParked(draft);
  };
  const hide = () => {
    setOpenId(undefined);
    setOutlived(false);
  };
  return {
    beginReply: (target, action = "reply") => {
      if (sendingNow()) return false;
      const reply = redirectedReplyTarget(store, composerKey, target);
      if (action === "reply" || reply.id === target.id) setReplyFrom(target.id);
      setReplyTo(reply);
      setParked(undefined);
      setOpenId(repliedThread(reply));
      return reply.id === target.id;
    },
    cancelReply,
    cardReplySending,
    composerKey,
    dockedIntake,
    dropParked: () => threadIntake.current?.drop(),
    endReply,
    hide,
    holds,
    id: isPhoneViewport || outlived || cardReplySending || replySending ? openId : undefined,
    leave: () => {
      if (cardReplySendingNow()) return;
      hide();
    },
    open: setOpenId,
    parked,
    replyKept,
    replyFrom,
    replyTo,
    threadIntake,
  };
}
