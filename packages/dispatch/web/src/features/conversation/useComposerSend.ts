import { hashKey, type MutationKey, useMutation } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef } from "react";

import { useKeyedMutationState } from "../../api/pending-writes";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import { type HeldDraft, type HeldSend, useHeldSend, useHeldSends } from "./held-sends";
import type { Address, CarriedAddress, SentDraft, SentRequest } from "./send-request";

type PrepareSend = (request: SentRequest) => Promise<SentRequest>;

interface PreparingSend {
  /** The press Send began under, which the write keeps once the read is done (`pressOfWrite`):
   *  the reader may have pressed again while it was out. */
  readonly focus: WritePress;
  readonly mutationKey: MutationKey;
  readonly prepare: PrepareSend;
  readonly request: SentRequest;
  readonly visibleDraft: SentDraft | undefined;
}

/** A composer's send, read and written through the held-send store (`held-sends.ts`). */
export interface ComposerSend {
  /** The send its target holds - out, or refused - which a composer mounting now shows. */
  readonly held: HeldSend | undefined;
  readonly inboxThreadId: string | undefined;
  /** The Inbox Send control alone stays held through its bounded read after success. */
  readonly readHeld: boolean;
  /** The press of a send still reading what it needs before its write (`prepare`), which the
   *  Inbox keeps as it keeps a held send's press; undefined once the write holds it. */
  readonly preparingFocus: WritePress | undefined;
  readonly unsettled: string | undefined;
  /** Builds the request and sends it, unless a send under the composer's name is out, or the
   *  refusal it holds lives at another address than the request's (`HeldSends.send`); `build`
   *  runs only when no send is out, handed the refused send it replaces, if any - its request and
   *  what refused it. `visibleDraft` is the text to give back if the request adds an address.
   *  `prepare` awaits a read the request needs before it can be sent; the frozen request and
   *  every host's controls stay held from this press through that read and the write after it. */
  readonly send: (
    build: (refused: HeldSend | undefined) => SentRequest,
    visibleDraft?: SentDraft,
    prepare?: PrepareSend
  ) => void;
  /** Whether a send is preparing or out, past its deadline included, as of the last render. */
  readonly sending: boolean;
  /** What refused preparation or the write: a deadline is not a refusal, and the answer that
   *  follows one is. */
  readonly refusal: Error | undefined;
  /** Whether a send is out now, from Send's own task on, before React has rendered it. */
  readonly sendingNow: () => boolean;
  /** Drops a refusal, its draft with it. */
  readonly discard: () => void;
  /** Stops trying a late send (Stop trying; `HeldSends.stop`). */
  readonly stop: () => void;
  /** Keeps what the reader wrote over a refusal, for the composer that mounts next. */
  readonly keep: (draft: HeldDraft) => void;
  /** Sends the refused send again as the store holds it, whatever the field shows now
   *  (`HeldSends.retry`): Check again of an edit an older build kept, which reads the comment. */
  readonly retry: () => void;
  /** Takes a refusal that lives at `from`, the address the composer showed, to where the reader
   *  moved the composer with its own controls (`HeldSends.carry`). */
  readonly carry: (from: Address, to: CarriedAddress) => void;
}

/**
 * The send behind a composer, held by its target rather than by the composer: `mutationKey` names
 * both, and a composer with none gets a name of its own mount. `landed` and `refused` are the
 * composer's own part of an outcome - its draft, its host's callbacks - and run only while it is
 * mounted; the store refreshes what a landed send wrote either way. `landed` is handed Dispatch's
 * answer with the request, `null` for a landing it had no answer to give for.
 */
export function useComposerSend(
  mutationKey: MutationKey | undefined,
  {
    composeAddress,
    landed,
    refused,
  }: {
    /** Inbox Compose selects a refusal by the request's address as well as its send name. */
    readonly composeAddress?: Address;
    readonly landed: (sent: SentRequest, answer: unknown) => void;
    /** A refusal hands back exactly the draft the request turned down, not a later edit. */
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
    // Preparation must reject offline, not pause while every host's controls stay held.
    networkMode: "always",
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
          outcomes.current.landed(outcome.send.request, outcome.answer);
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
      // Freeze every field before awaiting capabilities: a host's next render cannot retarget it.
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
