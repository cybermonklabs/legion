import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { type QueryFunctionContext, queryOptions } from "@tanstack/react-query";

import type { DispatchApiClient } from "../../api/client";
import { readContextOf, readerOf } from "../../api/read-purpose";
import {
  attemptOrigin,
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
 *  targeted background read, a recovery read that a targeted refresh reached among them
 *  (`attemptOrigin`), which a recovery read is let start after. */
function urgency(read: ReadRequestContext): number {
  const kind = attemptReadKind(read);
  if (kind === "interactive") return 3;
  if (kind === "initial") return 2;
  return read.purpose === "background" && attemptOrigin(read) === "targeted" ? 1 : 0;
}

/** Whether a read waiting on the batch still wants its answer: its query is still in the cache
 *  (`ReadOwner.released`) and its fetch is still the query's fetch out (`ReadOwner.ended`), or it
 *  was read outside any query of the cache, which nothing releases or ends. */
function held(waiting: Waiting): boolean {
  const owner = waiting.read.query;
  return owner === undefined || (!owner.released.aborted && !owner.ended.aborted);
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
 * budget of background starts. A read whose query has left the cache, or whose fetch has ended,
 * lends it nothing.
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
 * handed to transport sends nothing, and `request` asks again for the reads still held, by what
 * they are now. It ends once every read it serves has ended; none is held then, so it is released
 * first. One read let go while one as urgent stays never ends the request the others wait on, and
 * a read promoted after its query left promotes nothing. Its listeners on those owners stay until
 * the request settles (`end`). As the client hands an attempt to transport, it tells each read it
 * serves that its answer is composing (`ReadOwner.composing`); a request sent at once tells them
 * as it is made.
 */
function sharedRead(live: readonly Waiting[], read: ReadRequestContext): SharedRead {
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

/**
 * Asks Dispatch about the ids of `chunk` in one request, for every read `taken` holds waiting on
 * them, through the client of the most urgent read still held (`sharedRead`). Where every one of
 * those reads has been let go - its query left the cache or its fetch ended - no request is made,
 * and each fails with the reason of its query's release, else of its fetch's end. A request
 * withdrawn before transport (`SharedRead.withdrawn`) is asked again for the reads still held;
 * any other answer or refusal is every read's.
 */
function request(chunk: readonly string[], taken: ReadonlyMap<string, readonly Waiting[]>): void {
  const waiting = chunk.flatMap((id) => taken.get(id) ?? []);
  const live = waiting.filter(held);
  if (live.length === 0) {
    for (const each of waiting) {
      const owner = each.read.query;
      each.reject(owner?.released.aborted === true ? owner.released.reason : owner?.ended.reason);
    }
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
