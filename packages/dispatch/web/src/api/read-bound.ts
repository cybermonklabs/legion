import {
  hashKey,
  onlineManager,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { holdHandOff, type WritePress } from "../components/focus-place";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS, requestTimeoutMessage } from "./client";
import { invalidateWaitingForPaused } from "./query-client";

/**
 * Why a read has not settled once a bound of `deadlineMs` ended the wait for it, in the words of
 * the error a read that failed for that reason ends with: a `NetworkError`'s while the browser is
 * offline (`onlineManager`), and a `RequestTimeoutError`'s otherwise. A wait with no read to wait
 * on says it too, for the update it waits for in its place (`useHoldUntilDrawn`).
 */
export function unsettledReason(deadlineMs: number): string {
  return onlineManager.isOnline() ? requestTimeoutMessage(deadlineMs) : NETWORK_ERROR_MESSAGE;
}

/**
 * Waits for `read`, the re-read that draws what a landed write changed, for `REQUEST_DEADLINE_MS`
 * at the most. The timer starts at this call, whatever state the query is in. TanStack pauses a
 * fetch the browser starts offline until the network returns, and no request deadline runs while
 * a fetch is paused, so a paused read alone does not settle for as long as the browser is
 * offline. A read of a query whose fetch the network had already paused is the one that does
 * settle at once, since TanStack answers its refetch there and then: a caller that waits on such
 * a read reads again through `query-client.ts`'s `waitingForPausedReads`, which has it answered
 * when the fetch is, and past a cancel of the fetch by another press once a later fetch answers,
 * and this bound ends the wait either way. Answers `undefined` once the read settles, either way.
 * At the bound it answers why the read has not settled (`unsettledReason`).
 */
export function readWithinBound(read: Promise<unknown>): Promise<string | undefined> {
  const { promise, resolve } = Promise.withResolvers<string | undefined>();
  const bound = setTimeout(
    () => resolve(unsettledReason(REQUEST_DEADLINE_MS)),
    REQUEST_DEADLINE_MS
  );
  const settled = () => {
    clearTimeout(bound);
    resolve(undefined);
  };
  read.then(settled, settled);
  return promise;
}

/**
 * The latest hold through one read, as every caller of that read sees it (`useUnsettledRead`),
 * with the read it waits on: whose press made it, whether it holds still, and why its read has
 * not settled once the bound ended it.
 */
interface BoundHold {
  /** The row whose press made the hold, in its list's own key for the row (`useListReadBound`);
   *  `undefined` for a control's own hold (`useReadBound`). */
  readonly row: string | undefined;
  /** Whether the hold is on: from its start until its read settles or `readWithinBound`'s bound
   *  ends, whichever is first. */
  readonly holding: boolean;
  /** Why its read has not settled, once the bound ended the hold, until that read settles. While
   *  the hold is on it is `undefined`, but for a hold the reader's Retry began (`again`), which
   *  keeps why the read it reads again had not settled; and it is `undefined` once the read has
   *  settled. */
  readonly unsettled: string | undefined;
  /** The read the hold waits on, which tells a later hold of the same read from this one. */
  readonly read: Promise<unknown>;
}

/**
 * The holds through reads that live with one query client (`boundHoldsOf`): the latest hold of
 * each read, by the hash of the read's query key. Every caller of a read draws this one hold, so
 * two callers of one read share one bound and one reason, and a caller drawn again while the read
 * is out finds the hold and its reason where the caller drawn before it left them. A hold that
 * has ended - it holds no more and its read has settled - is kept only while a caller of its read
 * is drawn: with none drawn the store drops it, since the next caller drawn reads it as no hold.
 * A Retry of a read whose hold ran out reads it again under a hold of its own (`again`).
 */
class BoundHolds {
  readonly #holds = new Map<string, BoundHold>();
  readonly #listeners = new Map<string, Set<() => void>>();

  /** Tells `listener` each time the latest hold of the read whose query key hashes to `hash`
   *  changes. As the last listener of that read goes, a hold of it that has ended goes too. */
  subscribe(hash: string, listener: () => void): () => void {
    let listeners = this.#listeners.get(hash);
    if (listeners === undefined) {
      listeners = new Set();
      this.#listeners.set(hash, listeners);
    }
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
      if (listeners.size > 0) return;
      this.#listeners.delete(hash);
      const hold = this.#holds.get(hash);
      if (hold !== undefined && !hold.holding && hold.unsettled === undefined) {
        this.#holds.delete(hash);
      }
    };
  }

  /** The latest hold through the read whose query key hashes to `hash`: the same object until it
   *  changes, and `undefined` where no hold of that read was taken, or where the latest ended
   *  with no caller of the read drawn. */
  latest(hash: string): BoundHold | undefined {
    return this.#holds.get(hash);
  }

  /**
   * Holds through `read`, a read of the query whose key hashes to `hash`, for `row`: it forgets
   * the earlier hold of that read, and why its read had not settled, as it begins, and answers
   * once `read` settles or `readWithinBound`'s bound ends, whichever is first, with whether `read`
   * settled within the bound. Where the bound ends first, the hold keeps why `read` has not
   * settled until it does. An earlier hold whose bound ends, or whose read settles, once a later
   * hold of the same read has begun changes nothing: the store holds the later hold then, or none
   * where that one has ended undrawn.
   */
  wait(hash: string, row: string | undefined, read: Promise<unknown>): Promise<boolean> {
    return this.#hold(hash, { holding: true, read, row, unsettled: undefined });
  }

  /**
   * Holds through `read`, the read the reader's Retry makes again of the query whose key hashes
   * to `hash` (`useUnsettledRead`'s `readAgain`), as `wait` does, for the row of the latest hold
   * of that read. It does not forget why the latest hold's read had not settled: it keeps that
   * reason while `read` is out, so the line that says it, and its Retry, held, stay on the page
   * from the press on. The reason goes once `read` settles; where the bound ends first, why
   * `read` has not settled takes its place. A later hold of the same read forgets it, as it
   * forgets any.
   */
  again(hash: string, read: Promise<unknown>): Promise<boolean> {
    const latest = this.#holds.get(hash);
    return this.#hold(hash, {
      holding: true,
      read,
      row: latest?.row,
      unsettled: latest?.unsettled,
    });
  }

  /** Begins `begun`, a hold of the read whose query key hashes to `hash`, as the latest, and
   *  holds through its read as `wait` says. */
  async #hold(hash: string, begun: BoundHold): Promise<boolean> {
    const { read, row } = begun;
    this.#keep(hash, begun);
    const unsettled = await readWithinBound(read);
    const settledInTime = unsettled === undefined;
    if (this.#holds.get(hash)?.read !== read) return settledInTime;
    this.#keep(hash, { holding: false, read, row, unsettled });
    if (settledInTime) return true;
    const settled = () => {
      if (this.#holds.get(hash)?.read === read) {
        this.#keep(hash, { holding: false, read, row, unsettled: undefined });
      }
    };
    read.then(settled, settled);
    return false;
  }

  /** Keeps `hold` as the latest of the read whose query key hashes to `hash`, or drops that
   *  read's entry where `hold` has ended and no caller of the read is drawn, and tells that
   *  read's callers. */
  #keep(hash: string, hold: BoundHold): void {
    const listeners = this.#listeners.get(hash);
    if (listeners === undefined && !hold.holding && hold.unsettled === undefined) {
      this.#holds.delete(hash);
    } else {
      this.#holds.set(hash, hold);
    }
    for (const listener of listeners ?? []) listener();
  }
}

const stores = new WeakMap<QueryClient, BoundHolds>();

/** The holds through reads that live with `client`: one store per app, as there is one client,
 *  as the writes are (`writesOf`). */
function boundHoldsOf(client: QueryClient): BoundHolds {
  let store = stores.get(client);
  if (store === undefined) {
    store = new BoundHolds();
    stores.set(client, store);
  }
  return store;
}

/** What a hold through one read answers its caller of why that read has not settled, and that
 *  reason's Retry (`unsettledLine`): `useReadBound`'s and `useListReadBound`'s, and the holds
 *  built on them or kept the same way (`useEditReadHold`, `useHoldUntilDrawn`). */
export interface UnsettledRead {
  /** Why the read of the caller's latest hold has not settled, once that hold ran out, and
   *  nothing of an earlier hold's. */
  readonly unsettled: string | undefined;
  /** The Retry of a read whose hold ran out: it reads it again and never makes the write again. */
  readonly readAgain: () => void;
  /** Whether the caller's latest hold is on: while `unsettled` is said, that is `readAgain`'s. */
  readonly retrying: boolean;
}

/** A caller's part of the hold through one read (`useUnsettledRead`), as `useReadBound` and
 *  `useListReadBound` give it. */
interface BoundRead<Hold> extends UnsettledRead {
  /** Holds through a read as it begins, and answers whether it settled within the bound. */
  readonly holdThrough: Hold;
}

/** The line that says why a read has not settled, as `QueryError` and `DetailsErrorLine` take
 *  it (`unsettledLine`). */
export interface UnsettledLine {
  readonly message: string;
  readonly onRetry: () => void;
  readonly retrying: boolean;
}

/**
 * The line that says why `read` has not settled, once its hold ran out: `words`, the page's words
 * for that read failing, then the reason (`unsettledReason`), with the Retry that reads it again
 * (`readAgain`), held while that read is out (`retrying`); `undefined` while `read` says no
 * reason: its read settled, or its hold is still on.
 */
export function unsettledLine(words: string, read: UnsettledRead): UnsettledLine | undefined {
  return read.unsettled === undefined
    ? undefined
    : { message: `${words} ${read.unsettled}.`, onRetry: read.readAgain, retrying: read.retrying };
}

/**
 * The latest hold through the read `readKey` names, the query key of the read its caller holds
 * through (`BoundHold`), as the caller drawn for `row` reads it, and the hold that caller takes
 * (`holdThrough`). Every caller of one read, and every caller drawn again while it is out, reads
 * that one hold (`BoundHolds`). A caller reads it where `row`'s press made it - `undefined` for
 * the holds no row made (`useReadBound`) - and as no hold where another row's press did, so a
 * hold of another row of a list draws this one again with nothing changed: the store hands it the
 * same `undefined` (`useSyncExternalStore`). `unsettled` and `retrying` are that hold's.
 * `holdThrough` takes a read as it begins, with the row whose press made it, forgets at once why
 * the earlier read of that key had not settled, and answers once the read settles or
 * `readWithinBound`'s bound ends, whichever is first, with whether the read settled within the
 * bound. While it waits, the hold keeps the armed hand-off of the reader's press that made the
 * write live (`holdHandOff`), so a row or a form that read takes away is still the press's doing
 * (`causedByReader`). That press is `press`, the one the write began under (`pressOfWrite`),
 * which the caller reads as the write begins - a keyed write in its `onMutate` - since this hold
 * begins only as the write's answer comes, by when the reader may have pressed again: a later
 * press is no doing of this write's, and one that has ended keeps nothing live.
 *
 * `readAgain` is the Retry of a read whose hold ran out: it reads `readKey` again, waiting on a
 * fetch the network has paused (`invalidateWaitingForPaused`), and never makes the write again.
 * Its hold keeps why the latest hold's read had not settled until its own read settles or the
 * bound ends again (`BoundHolds`'s `again`), and the hand-off of the press armed as it begins,
 * the Retry's own, since the read begins at that press. Dispatch's client never runs two requests
 * for one query (`DispatchQueryClient`): where the earlier read is still out, paused or not, this
 * one follows it, and the bound runs over both.
 */
function useUnsettledRead(
  readKey: QueryKey,
  row: string | undefined
): BoundRead<
  (row: string | undefined, read: Promise<unknown>, press: WritePress) => Promise<boolean>
> {
  const client = useQueryClient();
  const holds = boundHoldsOf(client);
  const hash = hashKey(readKey);
  const subscribe = useCallback(
    (listener: () => void) => holds.subscribe(hash, listener),
    [hash, holds]
  );
  const latest = useSyncExternalStore(subscribe, () => {
    const hold = holds.latest(hash);
    return hold?.row === row ? hold : undefined;
  });
  const holdThrough = useCallback(
    async (heldRow: string | undefined, read: Promise<unknown>, press: WritePress) => {
      const answered = holdHandOff(press);
      const settledInTime = await holds.wait(hash, heldRow, read);
      answered();
      return settledInTime;
    },
    [hash, holds]
  );
  const readAgain = () => {
    const answered = holdHandOff();
    void holds.again(hash, invalidateWaitingForPaused(client, readKey)).then(answered);
  };
  return {
    holdThrough,
    readAgain,
    retrying: latest?.holding === true,
    unsettled: latest?.unsettled,
  };
}

/**
 * A control's hold through the re-read that draws what its write changed, `readKey`'s read,
 * bounded by `readWithinBound`. `holdThrough` answers once its read settles or the bound runs
 * out, whichever is first, with whether the read settled within it, so a write that returns it
 * from `onSuccess` stays pending, and its control held, for that long and no longer, with the
 * press's hand-off kept live while it waits (`useUnsettledRead`). `unsettled` is why the read of
 * the latest hold has not settled, once that hold ran out, and nothing of an earlier hold's. The
 * page shows it after the sentence it shows for a read that failed, with a Retry, `readAgain`,
 * held while `retrying` (`unsettledLine`). It goes once that read settles, and at once as a later
 * hold of the same read begins, but for the hold `readAgain` begins, which keeps it until its own
 * read settles, or until its bound ends and gives the reason anew. An earlier hold whose bound
 * ends, or whose read settles, once a later hold has begun changes nothing.
 * `retrying` is whether the latest hold is on: while the line shows, that is `readAgain`'s.
 * Every caller of one read takes and reads that read's one hold, so a control's hold and reason
 * are those of every control drawn over the same read. This hook's are the holds no row made: a
 * row's hold of the same read (`useListReadBound`) forgets this one's reason as it begins, and is
 * said only on its row.
 */
export function useReadBound(
  readKey: QueryKey
): BoundRead<(read: Promise<unknown>, press: WritePress) => Promise<boolean>> {
  const { holdThrough: holdRowThrough, ...bound } = useUnsettledRead(readKey, undefined);
  const holdThrough = useCallback(
    (read: Promise<unknown>, press: WritePress) => holdRowThrough(undefined, read, press),
    [holdRowThrough]
  );
  return { ...bound, holdThrough };
}

/** A list's hold through its re-read, as each of its rows takes it (`useListReadBound`): it holds
 *  as `useReadBound`'s `holdThrough` does, with `row` the list's key for the row whose press made
 *  `read`. */
export type ListReadHold = (
  row: string,
  read: Promise<unknown>,
  press: WritePress
) => Promise<boolean>;

/**
 * One hold through a list's re-read, `readKey`'s read, for every row of the list
 * (`useReadBound`), for a list whose rows each press a write that reads the whole list again and
 * that says why that read has not settled on the row whose press made it: the expired requests of
 * the Inbox's Credential requests section (`CredentialRequestsSection`), and the documents of an
 * issue, each of whose Remove takes the hold of the issue's one document list, on its row of the
 * Artifacts tab and in a document page's header alike (`RemoveDocument`), and the Inbox's thread
 * cards, each of whose Mark read reads the reader's replies again (`ThreadRowCard`).
 * `holdThrough` takes the row whose press made the read with the read (`ListReadHold`). Each
 * press begins a new read of the same list, so it forgets why an earlier read had not settled,
 * whichever row's press made that one. The caller is drawn for `row`, in the list's key for its
 * rows: `unsettled` is that reason where `row`'s press made the latest read, and nothing for every
 * other row, which another row's hold does not draw again (`useUnsettledRead`). `readAgain` and
 * `retrying` are the Retry of that reason and its hold, as `useReadBound` gives them: the read
 * again keeps the reason on that row.
 */
export function useListReadBound(readKey: QueryKey, row: string): BoundRead<ListReadHold> {
  return useUnsettledRead(readKey, row);
}
