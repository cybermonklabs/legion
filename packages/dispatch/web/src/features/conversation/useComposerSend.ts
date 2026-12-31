import { hashKey, type MutationKey, useMutation } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef } from "react";

import { useKeyedMutationState } from "../../api/pending-writes";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { sendMade } from "../shell/typing-hold";
import { retriesUnderItsKey } from "../writes/keyed-write";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import { type HeldDraft, type HeldSend, useHeldSend, useHeldSends } from "./held-sends";
import type { Address, CarriedAddress, SentDraft, SentRequest } from "./send-request";

type PrepareSend = (request: SentRequest) => Promise<SentRequest>;

interface PreparingSend {
  readonly focus: WritePress;
  readonly mutationKey: MutationKey;
  readonly prepare: PrepareSend;
  readonly refused: () => void;
  readonly request: SentRequest;
  readonly visibleDraft: SentDraft | undefined;
}

export interface ComposerSend {
  readonly held: HeldSend | undefined;
  readonly inboxThreadId: string | undefined;
  readonly readHeld: boolean;
  readonly preparingFocus: WritePress | undefined;
  readonly unsettled: string | undefined;
  readonly send: (
    build: (refused: HeldSend | undefined) => SentRequest,
    visibleDraft?: SentDraft,
    prepare?: PrepareSend
  ) => void;
  readonly sending: boolean;
  readonly refusal: Error | undefined;
  readonly sendingNow: () => boolean;
  readonly discard: () => void;
  readonly stop: () => void;
  readonly keep: (draft: HeldDraft) => void;
  readonly retry: () => void;
  readonly carry: (from: Address, to: CarriedAddress) => void;
}

export function useComposerSend(
  mutationKey: MutationKey | undefined,
  {
    composeAddress,
    landed,
    refused,
  }: {
    readonly composeAddress?: Address;
    readonly landed: (sent: SentRequest, answer: unknown, press: WritePress) => void;
    readonly refused: (held: HeldSend) => void;
  }
): ComposerSend {
  const mount = useId();
  const key = useMemo<MutationKey>(() => mutationKey ?? ["composer", mount], [mount, mutationKey]);
  const preparationKey = useMemo<MutationKey>(() => [...key, "preparing"], [key]);
  const inboxThreadId = inboxThreadSentBy(key);
  const [unsettled, , readHeld] = useReadBound(key);
  const store = useHeldSends();
  const pending = useSending(preparationKey);
  const storeSend = (
    mutationKey: MutationKey,
    refused: () => void,
    ...sent: [request: SentRequest, visibleDraft?: SentDraft, focus?: WritePress]
  ): void => {
    const name = hashKey(mutationKey);
    const unhear = store.onOutcome(({ kind, send }) => {
      if (kind === "discarded" || hashKey(send.mutationKey) !== name) return;
      unhear();
      if (send.status === "refused" && !retriesUnderItsKey(send.refusal)) refused();
    });
    if (!store.send(mutationKey, ...sent)) unhear();
  };
  const preparationOptions = useStableMutationOptions({
    mutationFn: async (sent: PreparingSend) => {
      const ready = await sent.prepare(sent.request);
      storeSend(sent.mutationKey, sent.refused, ready, sent.visibleDraft, sent.focus);
    },
    mutationKey: preparationKey,
    networkMode: "always",
    onError: (_error, { refused }: PreparingSend) => refused(),
    retry: false,
  });
  const preparation = useMutation(preparationOptions);
  const held = useHeldSend(key, composeAddress);
  const preparingFocus = useKeyedMutationState({
    filters: { mutationKey: preparationKey, status: "pending" },
    select: (mutation) => (mutation.state.variables as PreparingSend | undefined)?.focus,
  }).at(-1);
  const outcomes = useRef({ landed, refused });
  outcomes.current = { landed, refused };
  const id = useMemo(() => hashKey(key), [key]);
  useEffect(
    () =>
      store.onOutcome((outcome) => {
        if (hashKey(outcome.send.mutationKey) !== id) return;
        if (outcome.kind === "landed")
          outcomes.current.landed(outcome.send.request, outcome.answer, outcome.send.focus ?? null);
        if (outcome.kind === "refused") outcomes.current.refused(outcome.send);
      }),
    [id, store]
  );
  return {
    carry: (from, to) => store.carry(key, from, to),
    discard: () => {
      if (preparation.error !== null) preparation.reset();
      store.discard(key);
    },
    held,
    inboxThreadId,
    keep: (draft) => store.keep(key, draft),
    preparingFocus,
    readHeld,
    refusal: preparation.error ?? (held?.status === "refused" ? held.refusal : undefined),
    retry: () => store.retry(key),
    send: (build, visibleDraft, prepare) => {
      if (store.sendingNow(key) || pending.sendingNow()) return;
      const refused = sendMade();
      const request = build(store.get(key, composeAddress));
      if (prepare === undefined) {
        if (preparation.error !== null) preparation.reset();
        storeSend(key, refused, request, visibleDraft);
      } else {
        preparation.mutate({
          focus: pressOfWrite(),
          mutationKey: key,
          prepare,
          refused,
          request,
          visibleDraft,
        });
      }
    },
    sending: (held !== undefined && held.status !== "refused") || pending.sending,
    sendingNow: () => store.sendingNow(key) || pending.sendingNow(),
    stop: () => store.stop(key),
    unsettled,
  };
}
