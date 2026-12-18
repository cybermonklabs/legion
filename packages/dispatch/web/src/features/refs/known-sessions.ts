import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { type QueryFunctionContext, queryOptions } from "@tanstack/react-query";

import { readContextOf, readerOf } from "../../api/read-purpose";
import { type HeldRead, held, sharedRead, urgency } from "../../api/shared-read";

/** What Dispatch answered about one session id: whether it holds any record of it, and the
 *  title its registry gives it when it lists the session. */
export interface KnownSessionAnswer {
  readonly known: boolean;
  readonly title: string | undefined;
}

/** One read waiting on the batch: the query fetch that asked, through the client that fetch was
 *  bound to and what it reads for (`HeldRead`). */
interface Waiting extends HeldRead {
  readonly resolve: (answer: KnownSessionAnswer) => void;
  readonly reject: (error: unknown) => void;
}

/** The ids asked for since the last flush, each with every read waiting on it. */
let batch: Map<string, Waiting[]> | undefined;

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
