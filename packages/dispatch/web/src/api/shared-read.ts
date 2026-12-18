import type { DispatchApiClient } from "./client";
import {
  attemptOrigin,
  attemptReadKind,
  type ReadOwner,
  type ReadRequestContext,
} from "./request-context";

/** One query fetch's read waiting on a request that answers several: the client that fetch was
 *  bound to (`readerOf`) and what it reads for (`readContextOf`). */
export interface HeldRead {
  readonly reader: DispatchApiClient;
  readonly read: ReadRequestContext;
}

/** How much a read weighs against another's in a batch, by what its next attempt would name
 *  (`attemptReadKind`): a person's read first, a background read a person's read has met among
 *  them, then the page's first load - neither waits for the budget of background starts - then a
 *  targeted background read, a recovery read that a targeted refresh reached among them
 *  (`attemptOrigin`), which a recovery read is let start after. */
export function urgency(read: ReadRequestContext): number {
  const kind = attemptReadKind(read);
  if (kind === "interactive") return 3;
  if (kind === "initial") return 2;
  return read.purpose === "background" && attemptOrigin(read) === "targeted" ? 1 : 0;
}

/** Whether a read waiting on the batch still wants its answer: its query is still in the cache
 *  (`ReadOwner.released`) and its fetch is still the query's fetch out (`ReadOwner.ended`), or it
 *  was read outside any query of the cache, which nothing releases or ends. */
export function held(waiting: HeldRead): boolean {
  const owner = waiting.read.query;
  return owner === undefined || (!owner.released.aborted && !owner.ended.aborted);
}

/** The read one request of the batch makes (`sharedRead`): the context its client is bound to,
 *  what stops it listening to the owners of the reads it serves once it has settled, and whether
 *  an error it ended with is its own withdrawal before transport. */
export interface SharedRead {
  readonly context: ReadRequestContext;
  readonly end: () => void;
  readonly withdrawn: (error: unknown) => boolean;
}

/**
 * The read one request of a batch makes for `live`, the reads still held on what it asks, named
 * by `read`, the most urgent of them (`urgency`). One request answers every read it carries, so it
 * goes for the one that is wanted most: a person waiting on one of them, or the page's first load,
 * sends it at once, and only a request whose every held read is background waits for the budget of
 * background starts. A read whose query has left the cache, or whose fetch has ended, lends it
 * nothing.
 *
 * A background request carries an owner of its own (`ReadOwner`) over the owners of the reads it
 * serves, which the client's wait for a start listens to as it would to one query's, and it is as
 * urgent as the most urgent read still held. It is promoted once a person's read has met any of
 * them still held, before the request was made or since: the wait ends at once and the request
 * names `interactive`. It is targeted once a targeted refresh has reached any of them still held
 * (`attemptOrigin`): its wait for a start goes on as a targeted one. It is released, as a
 * withdrawal, once no read as urgent as the request is held any more: none at all - each query
 * removed, all at a sign-out, or each fetch given up or replaced - so the wait ends and nothing is
 * sent; or only less urgent ones - the read that promoted it gone, since a promotion cannot be
 * taken back, or its last targeted read gone while recovery ones stay - so an attempt not yet
 * handed to transport sends nothing, and the caller asks again for the reads still held, by what
 * they are now. It ends once every read it serves has ended; none is held then, so it is released
 * first. One read let go while one as urgent stays never ends the request the others wait on, and
 * a read promoted after its query left promotes nothing. Its listeners on those owners stay until
 * the request settles (`end`). As the client hands an attempt to transport, it tells each read it
 * serves that its answer is composing (`ReadOwner.composing`); a request sent at once tells them
 * as it is made.
 */
export function sharedRead(live: readonly HeldRead[], read: ReadRequestContext): SharedRead {
  if (read.purpose !== "background") {
    for (const each of live) each.read.query?.composing();
    return { context: { purpose: read.purpose }, end: () => {}, withdrawn: () => false };
  }
  const promotion = new AbortController();
  const release = new AbortController();
  const ending = new AbortController();
  const targeting = new AbortController();
  const listening = new AbortController();
  const query: ReadOwner = Object.freeze({
    composing: () => {
      for (const each of live) each.read.query?.composing();
    },
    ended: ending.signal,
    promoted: promotion.signal,
    released: release.signal,
    targeted: targeting.signal,
  });
  const context: ReadRequestContext = { origin: attemptOrigin(read), purpose: "background", query };
  if (attemptReadKind(read) === "interactive") promotion.abort();
  // The urgency of the most urgent read still held, -1 once none is.
  const heldUrgency = () =>
    live.reduce((most, each) => (held(each) ? Math.max(most, urgency(each.read)) : most), -1);
  // A read let go: the request is released first where no read as urgent is held, so a wait or an
  // attempt it ends fails with the release's reason (`withdrawn`), and it ends with its last read.
  const letGoOf = () => {
    if (heldUrgency() < urgency(context)) release.abort();
    if (live.every((each) => each.read.query?.ended.aborted === true)) ending.abort();
  };
  for (const each of live) {
    const owner = each.read.query;
    if (owner === undefined) continue;
    owner.promoted.addEventListener(
      "abort",
      () => {
        if (!owner.released.aborted) promotion.abort();
      },
      { signal: listening.signal }
    );
    owner.targeted.addEventListener(
      "abort",
      () => {
        if (held(each)) targeting.abort();
      },
      { signal: listening.signal }
    );
    owner.released.addEventListener("abort", letGoOf, { signal: listening.signal });
    owner.ended.addEventListener("abort", letGoOf, { signal: listening.signal });
  }
  return {
    context,
    end: () => listening.abort(),
    // An attempt the client gives up before transport fails with the reason of the release, or,
    // where the release came after a promotion had ended the wait for a start but before the
    // attempt went on, with the promotion's (`admitted` in `api/client.ts`).
    withdrawn: (error) =>
      release.signal.aborted &&
      (error === release.signal.reason || error === promotion.signal.reason),
  };
}
