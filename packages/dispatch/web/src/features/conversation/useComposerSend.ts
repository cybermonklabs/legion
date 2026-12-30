import { hashKey, type MutationKey, useMutation } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef, useState } from "react";

import { useKeyedMutationState } from "../../api/pending-writes";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { EarlierTryKeptError } from "../writes/keyed-write";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import { type HeldDraft, type HeldSend, useHeldSend, useHeldSends } from "./held-sends";
import type { Address, CarriedAddress, SentDraft, SentRequest } from "./send-request";

type PrepareSend = (request: SentRequest) => Promise<SentRequest>;

interface PreparingSend {
  readonly focus: WritePress;
  readonly mutationKey: MutationKey;
  readonly over: Error | undefined;
  readonly prepare: PrepareSend;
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
  const preparationOptions = useStableMutationOptions({
    mutationFn: async ({ focus, mutationKey, prepare, request, visibleDraft }: PreparingSend) => {
      const ready = await prepare(request);
      store.send(mutationKey, ready, visibleDraft, focus);
    },
    mutationKey: preparationKey,
    networkMode: "always",
    retry: false,
  });
  const preparation = useMutation(preparationOptions);
  const [kept, setKept] = useState<
    | {
        readonly error: EarlierTryKeptError;
        readonly id: number | undefined;
        readonly over: Error | undefined;
      }
    | undefined
  >(undefined);
  const held = useHeldSend(key, composeAddress);
  const refusedHeld = held?.status === "refused" ? held : undefined;
  const keptNow =
    kept !== undefined && refusedHeld?.id === kept.id && refusedHeld?.refusal === kept.over
      ? kept.error
      : undefined;
  const prepared =
    preparation.error instanceof EarlierTryKeptError &&
    (refusedHeld === undefined || refusedHeld.refusal !== preparation.variables?.over)
      ? null
      : preparation.error;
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
      setKept(undefined);
      store.discard(key);
    },
    held,
    inboxThreadId,
    keep: (draft) => store.keep(key, draft),
    preparingFocus,
    readHeld,
    refusal: prepared ?? keptNow ?? refusedHeld?.refusal,
    retry: () => {
      setKept(
        store.retry(key)
          ? undefined
          : { error: new EarlierTryKeptError(), id: refusedHeld?.id, over: refusedHeld?.refusal }
      );
    },
    send: (build, visibleDraft, prepare) => {
      if (store.sendingNow(key) || pending.sendingNow()) return;
      setKept(undefined);
      const request = build(store.get(key, composeAddress));
      if (prepare === undefined) {
        if (preparation.error !== null) preparation.reset();
        try {
          store.send(key, request, visibleDraft);
        } catch (error) {
          if (!(error instanceof EarlierTryKeptError)) throw error;
          setKept({ error, id: refusedHeld?.id, over: refusedHeld?.refusal });
        }
      } else {
        preparation.mutate({
          focus: pressOfWrite(),
          mutationKey: key,
          over: refusedHeld?.refusal,
          prepare,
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
