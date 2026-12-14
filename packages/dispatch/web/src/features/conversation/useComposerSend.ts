import {
  hashKey,
  type MutationKey,
  useMutation,
  useMutationState,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef, useState } from "react";

import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useSending } from "../../hooks/useSending";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { type HeldDraft, type HeldSend, holdAsSend, useHeldSend, useHeldSends } from "./held-sends";
import {
  type Address,
  type CarriedAddress,
  type SentDraft,
  type SentRequest,
  sameAddress,
} from "./send-request";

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
   *  every host's controls stay held from this press through that read and the write after it.
   *  The read and the write each start a `SEND_DEADLINE_MS` of their own, up to which a host's
   *  hold `untilDeadline` counts them (`holdAsSend`): a write that goes once the read is past
   *  its deadline holds such a hold again. */
  readonly send: (
    build: (refused: HeldSend | undefined) => SentRequest,
    visibleDraft?: SentDraft,
    prepare?: PrepareSend,
    focus?: WritePress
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
  const client = useQueryClient();
  const store = useHeldSends();
  const pending = useSending(preparationKey);
  // The preparation goes under no name: a host counts it by the holds on its name (`holdAsSend`),
  // which a hold `untilDeadline` lets go at the send's deadline.
  const preparation = useMutation({
    mutationFn: async ({ focus, mutationKey, prepare, request, visibleDraft }: PreparingSend) => {
      const ready = await prepare(request);
      store.send(mutationKey, ready, visibleDraft, focus);
    },
    // Preparation must reject offline, not pause while every host's controls stay held.
    networkMode: "always",
    retry: false,
  });
  const held = useHeldSend(key, composeAddress);
  const preparingFocus = useMutationState({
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
    send: (build, visibleDraft, prepare, focus) => {
      if (store.sendingNow(key) || pending.sendingNow()) return;
      // Freeze every field before awaiting capabilities: a host's next render cannot retarget it.
      const request = build(store.get(key, composeAddress));
      if (prepare === undefined) {
        if (preparation.error !== null) preparation.reset();
        store.send(key, request, visibleDraft, focus);
      } else {
        const preparing: PreparingSend = {
          focus: focus ?? pressOfWrite(),
          mutationKey: key,
          prepare,
          request,
          visibleDraft,
        };
        holdAsSend(client, preparationKey, preparation.mutateAsync(preparing), preparing);
      }
    },
    sending: (held !== undefined && held.status !== "refused") || pending.sending,
    sendingNow: () => store.sendingNow(key) || pending.sendingNow(),
    stop: () => store.stop(key),
    unsettled,
  };
}

/** A press of Send the composer took but holds back (`useWaitingSend`). */
interface WaitingSend {
  /** Takes `press`, made at the address the composer shows, to go once nothing is awaited. */
  readonly hold: (press: Event | undefined) => void;
  readonly focus: WritePress | undefined;
  /** Whether a press waits at the address the composer shows, as of the last render. */
  readonly waiting: boolean;
  /** Whether a press waits now, from the press's own task on, before React has rendered it. */
  readonly waitingNow: () => boolean;
}

/**
 * A press of Send held back while `awaiting` - while the list of every session that the mode of
 * its send is read from has not given its first answer, a failed one included - which goes by
 * itself once nothing is awaited: `release` is handed the press in the commit of the first render
 * that awaits nothing, so it builds the send from that render's answered rows. A press waits at
 * the address it was made at: a host that moves the composer to another address while it waits
 * ends the wait with nothing sent, and the draft goes where a host's move takes it
 * (`useKeptDrafts`). Every host's hold on the composer's name counts the press while it waits, a
 * hold `untilDeadline` up to `SEND_DEADLINE_MS` from the press (`holdAsSend`). The send it goes
 * as starts a deadline of its own, so a press that goes once the wait is past that deadline holds
 * such a hold again.
 */
export function useWaitingSend(
  address: Address,
  awaiting: boolean,
  release: (press: Event | undefined, focus: WritePress) => void,
  mutationKey: MutationKey | undefined
): WaitingSend {
  const mount = useId();
  const client = useQueryClient();
  const [held, setHeld] = useState<{
    readonly address: Address;
    readonly focus: WritePress;
    readonly resolve: () => void;
    readonly press: Event | undefined;
  }>();
  const now = useRef(false);
  const releaseNow = useRef(release);
  releaseNow.current = release;
  const here = held !== undefined && sameAddress(held.address, address);
  useEffect(() => {
    if (held === undefined || (here && awaiting)) return;
    now.current = false;
    setHeld(undefined);
    if (here) releaseNow.current(held.press, held.focus);
    held.resolve();
  }, [awaiting, held, here]);
  useEffect(() => () => held?.resolve(), [held]);
  return {
    focus: here ? held.focus : undefined,
    hold: (press) => {
      if (now.current) return;
      now.current = true;
      const answer = Promise.withResolvers<void>();
      holdAsSend(
        client,
        [...(mutationKey ?? ["composer", mount]), "waiting-for-sessions"],
        answer.promise
      );
      setHeld({ address, focus: pressOfWrite(), press, resolve: answer.resolve });
    },
    waiting: here,
    waitingNow: () => now.current,
  };
}
