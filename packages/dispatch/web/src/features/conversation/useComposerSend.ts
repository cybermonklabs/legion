import { hashKey, type MutationKey, useMutation } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef } from "react";

import { useKeyedMutationState } from "../../api/pending-writes";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { type HeldDraft, type HeldSend, useHeldSend, useHeldSends } from "./held-sends";
import type { Address, CarriedAddress, SentDraft, SentRequest } from "./send-request";

type PrepareSend = (request: SentRequest) => Promise<SentRequest>;

interface PreparingSend {
  readonly focus: WritePress;
  readonly mutationKey: MutationKey;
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

/**
 * The send behind a composer, held by its target rather than by the composer: `mutationKey` names
 * both, and a composer with none gets a name of its own mount. `landed` and `refused` are the
 * composer's own part of an outcome - its draft, its host's callbacks - and run only while it is
 * mounted; the store refreshes what a landed send wrote either way. `landed` is handed Dispatch's
 * answer with the request, `null` for a landing it had no answer to give for, and the press the
 * send began under (`HeldSend.focus`).
 */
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
  const preparation = useMutation({
    mutationFn: async ({ focus, mutationKey, prepare, request, visibleDraft }: PreparingSend) => {
      const ready = await prepare(request);
      store.send(mutationKey, ready, visibleDraft, focus);
    },
    mutationKey: preparationKey,
    networkMode: "always",
    retry: false,
  });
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
      const request = build(store.get(key, composeAddress));
      if (prepare === undefined) {
        if (preparation.error !== null) preparation.reset();
        store.send(key, request, visibleDraft);
      } else {
        preparation.mutate({
          focus: pressOfWrite(),
          mutationKey: key,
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
