import { hashKey, type MutationKey } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef, useState } from "react";

import { useReadBound } from "../../api/read-bound";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import { type HeldDraft, type HeldSend, useHeldSend, useHeldSends } from "./held-sends";
import {
  type Address,
  type CarriedAddress,
  type SentDraft,
  type SentRequest,
  sameAddress,
} from "./send-request";

/** A composer's send, read and written through the held-send store (`held-sends.ts`). */
export interface ComposerSend {
  /** The send its target holds - out, or refused - which a composer mounting now shows. */
  readonly held: HeldSend | undefined;
  readonly inboxThreadId: string | undefined;
  /** The Inbox Send control alone stays held through its bounded read after success. */
  readonly readHeld: boolean;
  readonly unsettled: string | undefined;
  /** Builds the request and sends it, unless a send under the composer's name is out, or the
   *  refusal it holds lives at another address than the request's (`HeldSends.send`); `build`
   *  runs only when no send is out, handed the refused send it replaces, if any - its request and
   *  what refused it. `visibleDraft` is the text to give back if the request adds an address. */
  readonly send: (
    build: (refused: HeldSend | undefined) => SentRequest,
    visibleDraft?: SentDraft
  ) => void;
  /** Whether a send is out, past its deadline included, as of the last render. */
  readonly sending: boolean;
  /** What the server refused, for the reader: a deadline is not a refusal, and the answer that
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
  const inboxThreadId = inboxThreadSentBy(key);
  const [unsettled, , readHeld] = useReadBound(key);
  const store = useHeldSends();
  const held = useHeldSend(key, composeAddress);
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
    discard: () => store.discard(key),
    held,
    inboxThreadId,
    keep: (draft) => store.keep(key, draft),
    readHeld,
    refusal: held?.status === "refused" ? held.refusal : undefined,
    retry: () => store.retry(key),
    send: (build, visibleDraft) => {
      if (store.sendingNow(key)) return;
      // No send is out, so what the store holds under the name, if anything, is a refusal.
      store.send(key, build(store.get(key, composeAddress)), visibleDraft);
    },
    sending: held !== undefined && held.status !== "refused",
    sendingNow: () => store.sendingNow(key),
    stop: () => store.stop(key),
    unsettled,
  };
}

/** A press of Send the composer took but holds back (`useWaitingSend`). */
interface WaitingSend {
  /** Takes `press`, made at the address the composer shows, to go once nothing is awaited. */
  readonly hold: (press: Event | undefined) => void;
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
 * (`useKeptDrafts`).
 */
export function useWaitingSend(
  address: Address,
  awaiting: boolean,
  release: (press: Event | undefined) => void
): WaitingSend {
  const [held, setHeld] = useState<{
    readonly address: Address;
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
    if (here) releaseNow.current(held.press);
  }, [awaiting, held, here]);
  return {
    hold: (press) => {
      now.current = true;
      setHeld({ address, press });
    },
    waiting: here,
    waitingNow: () => now.current,
  };
}
