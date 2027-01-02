import { hashKey, type MutationKey, useMutation } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef, useState } from "react";

import { useKeyedMutationState } from "../../api/pending-writes";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { sendMade } from "../../lib/key-send";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { EarlierTryKeptError } from "../writes/keyed-write";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import {
  addressedSend,
  type HeldDraft,
  type HeldSend,
  useHeldSend,
  useHeldSends,
} from "./held-sends";
import type { Address, CarriedAddress, SentDraft, SentRequest } from "./send-request";

export interface PreparedSend {
  readonly request: SentRequest;
  readonly visibleDraft?: SentDraft;
}

type PrepareSend = () => Promise<PreparedSend | undefined>;

interface PreparingSend {
  readonly focus: WritePress;
  readonly mutationKey: MutationKey;
  readonly prepare: PrepareSend;
  readonly refused: () => void;
}

const preparedOver = new WeakMap<Error, Error | undefined>();

export interface ComposerSend {
  readonly held: HeldSend | undefined;
  readonly inboxThreadId: string | undefined;
  readonly readHeld: boolean;
  readonly preparingFocus: WritePress | undefined;
  readonly unsettled: string | undefined;
  readonly send: (
    build: (refused: HeldSend | undefined) => PreparedSend | PrepareSend | undefined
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
  const refusedNow = () => {
    const now = addressedSend(store.get(key, composeAddress), composeAddress);
    return now?.status === "refused" ? now : undefined;
  };
  const preparationOptions = useStableMutationOptions({
    mutationFn: async ({ focus, mutationKey, prepare, refused }: PreparingSend) => {
      const ready = await prepare();
      if (ready === undefined) {
        refused();
        return;
      }
      try {
        store.send(mutationKey, ready.request, ready.visibleDraft, focus, refused);
      } catch (error) {
        if (error instanceof EarlierTryKeptError) preparedOver.set(error, refusedNow()?.refusal);
        throw error;
      }
    },
    mutationKey: preparationKey,
    networkMode: "always",
    onError: (_error, { refused }: PreparingSend) => refused(),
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
    (refusedHeld === undefined || refusedHeld.refusal !== preparedOver.get(preparation.error))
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
      store.discard(key, composeAddress);
    },
    held,
    inboxThreadId,
    keep: (draft) => store.keep(key, draft),
    preparingFocus,
    readHeld,
    refusal: prepared ?? keptNow ?? refusedHeld?.refusal,
    retry: () => {
      const now = refusedNow();
      setKept(
        store.retry(key, composeAddress)
          ? undefined
          : { error: new EarlierTryKeptError(), id: now?.id, over: now?.refusal }
      );
    },
    send: (build) => {
      if (store.sendingNow(key, composeAddress) || pending.sendingNow()) return;
      const send = build(store.get(key, composeAddress));
      if (send === undefined) return;
      setKept(undefined);
      const refused = sendMade();
      if (typeof send === "function") {
        preparation.mutate({ focus: pressOfWrite(), mutationKey: key, prepare: send, refused });
      } else {
        if (preparation.error !== null) preparation.reset();
        try {
          store.send(key, send.request, send.visibleDraft, undefined, refused);
        } catch (error) {
          if (!(error instanceof EarlierTryKeptError)) throw error;
          refused();
          const now = refusedNow();
          setKept({ error, id: now?.id, over: now?.refusal });
        }
      }
    },
    sending: (held !== undefined && held.status !== "refused") || pending.sending,
    sendingNow: () => store.sendingNow(key, composeAddress) || pending.sendingNow(),
    stop: () => store.stop(key, composeAddress),
    unsettled,
  };
}
