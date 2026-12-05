import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { type QueryFunctionContext, queryOptions } from "@tanstack/react-query";

import type { DispatchApiClient } from "../../api/client";
import { readContextOf, readerOf } from "../../api/read-purpose";
import {
  attemptReadKind,
  type ReadOwner,
  type ReadRequestContext,
} from "../../api/request-context";

/** What Dispatch answered about one session id: whether it holds any record of it, and the
 *  title its registry gives it when it lists the session. */
export interface KnownSessionAnswer {
  readonly known: boolean;
  readonly title: string | undefined;
}

/** One read waiting on the batch: the query fetch that asked, through the client that fetch was
 *  bound to (`readerOf`) and what it reads for (`readContextOf`). */
interface Waiting {
  readonly resolve: (answer: KnownSessionAnswer) => void;
  readonly reject: (error: unknown) => void;
  readonly reader: DispatchApiClient;
  readonly read: ReadRequestContext;
}

/** The ids asked for since the last flush, each with every read waiting on it. */
let batch: Map<string, Waiting[]> | undefined;

/** How much a read weighs against another's in a batch, by what its next attempt would name
 *  (`attemptReadKind`): a person's read first, a background read a person's read has met among
 *  them, then the page's first load - neither waits for the budget of background starts - then a
 *  targeted background read, which a recovery read is let start after. */
function urgency(read: ReadRequestContext): number {
  const kind = attemptReadKind(read);
  if (kind === "interactive") return 3;
  if (kind === "initial") return 2;
  return read.purpose === "background" && read.origin === "targeted" ? 1 : 0;
}

/** Whether a read waiting on the batch still wants its answer: its query is still in the cache
 *  (`ReadOwner.released`), or it was read outside any query of the cache, which nothing
 *  releases. */
function held(waiting: Waiting): boolean {
  return waiting.read.query?.released.aborted !== true;
}

/** The read one request of the batch makes (`sharedRead`): the context its client is bound to,
 *  what stops it listening to the owners of the reads it serves once it has settled, and whether
 *  an error it ended with is its own withdrawal before transport. */
interface SharedRead {
  readonly context: ReadRequestContext;
  readonly end: () => void;
  readonly withdrawn: (error: unknown) => boolean;
}

/**
 * The read one request of the batch makes for `live`, the reads still held on its ids, named by
 * `read`, the most urgent of them (`urgency`). One request answers every read of its ids, so it
 * goes for the one that is wanted most: a person waiting on one of the names, or the page's first
 * load, sends it at once, and only a request whose every held read is background waits for the
 * budget of background starts. A read whose query has left the cache lends it nothing.
 *
 * A background request carries an owner of its own (`ReadOwner`) over the owners of the reads it
 * serves, which the client's wait for a start listens to as it would to one query's, and it is as
 * urgent as the most urgent read still held. It is promoted once a person's read has met any of
 * them still held, before the request was made or since: the wait ends at once and the request
 * names `interactive`. It is released, as a withdrawal, once no read as urgent as the request is
 * held any more: none at all - each query removed, or all at a sign-out - so the wait ends and
 * nothing is sent; or only less urgent ones - the read that promoted it gone, since a promotion
 * cannot be taken back, or its last targeted read gone while recovery ones stay - so an attempt
 * not yet handed to transport sends nothing, and `request` asks again for the reads still held,
 * by what they are now. One query leaving the cache while one as urgent stays never ends the
 * request the others wait on, and a read promoted after its query left promotes nothing. Its
 * listeners on those owners stay until the request settles (`end`), and its `queryHash` names the
 * queries it serves, as a JSON list of their hashes.
 */
function sharedRead(live: readonly Waiting[], read: ReadRequestContext): SharedRead {
  if (read.purpose !== "background") {
    return { context: { purpose: read.purpose }, end: () => {}, withdrawn: () => false };
  }
  const promotion = new AbortController();
  const release = new AbortController();
  const listening = new AbortController();
  const query: ReadOwner = Object.freeze({
    promoted: promotion.signal,
    queryHash: JSON.stringify(live.flatMap((each) => each.read.query?.queryHash ?? [])),
    released: release.signal,
  });
  const context: ReadRequestContext = { origin: read.origin, purpose: "background", query };
  if (attemptReadKind(read) === "interactive") promotion.abort();
  // The urgency of the most urgent read still held, -1 once none is.
  const heldUrgency = () =>
    live.reduce((most, each) => (held(each) ? Math.max(most, urgency(each.read)) : most), -1);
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
    owner.released.addEventListener(
      "abort",
      () => {
        if (heldUrgency() < urgency(context)) release.abort();
      },
      { signal: listening.signal }
    );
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

/**
 * Asks Dispatch about the ids of `chunk` in one request, for every read `taken` holds waiting on
 * them, through the client of the most urgent read still held (`sharedRead`). Where every one of
 * those reads has left the cache, no request is made, and each fails with its own release. A
 * request withdrawn before transport (`SharedRead.withdrawn`) is asked again for the reads still
 * held; any other answer or refusal is every read's.
 */
function request(chunk: readonly string[], taken: ReadonlyMap<string, readonly Waiting[]>): void {
  const waiting = chunk.flatMap((id) => taken.get(id) ?? []);
  const live = waiting.filter(held);
  if (live.length === 0) {
    for (const each of waiting) each.reject(each.read.query?.released.reason);
    return;
  }
  const { read, reader } = live.reduce((most, each) =>
    urgency(each.read) > urgency(most.read) ? each : most
  );
  const shared = sharedRead(live, read);
  reader
    .reading(shared.context)
    .getKnownSessions(chunk)
    .then(
      (answer) => {
        shared.end();
        const found = new Map(
          (answer.sessions ?? []).map((session) => [session.session_id, session])
        );
        for (const id of chunk) {
          const session = found.get(id);
          const reply = { known: session !== undefined, title: session?.title ?? undefined };
          for (const each of taken.get(id) ?? []) each.resolve(reply);
        }
      },
      (error: unknown) => {
        shared.end();
        if (shared.withdrawn(error)) {
          request(chunk, taken);
          return;
        }
        for (const each of waiting) each.reject(error);
      }
    );
}

/**
 * Asks Dispatch which of the session ids read since the last task are ones it holds a record of,
 * in one request per `KNOWN_SESSIONS_MAX` of them, each id in an `id` parameter of its own. Every
 * reference a page draws mounts in one commit, so the reads of every unlisted session it names
 * start in one task and are answered by one request (`GET /api/v1/agents/known`), whatever their
 * number: a page naming many ended sessions costs the read budget one read, not one each
 * (`e2e/refetch-budget.e2e.ts`). Each request is owned by the reads waiting on its ids that are
 * still held, and names the purpose of the most urgent of them (`request`).
 */
function flush(): void {
  const taken = batch;
  batch = undefined;
  if (taken === undefined) {
    return;
  }
  const ids = [...taken.keys()];
  for (let at = 0; at < ids.length; at += KNOWN_SESSIONS_MAX) {
    request(ids.slice(at, at + KNOWN_SESSIONS_MAX), taken);
  }
}

/** Puts `session` in the batch for the query fetch `context` belongs to, whose client and purpose
 *  are taken now, as its function is called. */
function readKnownSession(
  session: string,
  context: QueryFunctionContext
): Promise<KnownSessionAnswer> {
  // The route refuses an id longer than a `dispatch://agent/<session id>` reference's target may
  // be, since no reference in text names one, and that refusal would fail every read of its
  // batch. So such an id is answered unknown here and never sent.
  if (!referenceTargetFits(session)) {
    return Promise.resolve({ known: false, title: undefined });
  }
  const reader = readerOf(context);
  const read = readContextOf(context);
  if (batch === undefined) {
    batch = new Map();
    setTimeout(flush, 0);
  }
  const { promise, reject, resolve } = Promise.withResolvers<KnownSessionAnswer>();
  const waiting: Waiting = { read, reader, reject, resolve };
  const list = batch.get(session);
  if (list === undefined) {
    batch.set(session, [waiting]);
  } else {
    list.push(waiting);
  }
  return promise;
}

/** Whether Dispatch holds any record of `session`, read in the page's one batched request. A
 *  session that held a role and ended keeps its records, so it is known; an id no agent ever held
 *  is not. Read once per id per page: a session's records do not go away. */
export const knownSessionQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["known-session", session],
    queryFn: (context) => readKnownSession(session ?? "", context),
    staleTime: Number.POSITIVE_INFINITY,
  });
