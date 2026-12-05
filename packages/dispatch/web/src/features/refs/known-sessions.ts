import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { type QueryFunctionContext, queryOptions } from "@tanstack/react-query";

import type { DispatchApiClient } from "../../api/client";
import { readContextOf, readerOf } from "../../api/read-purpose";
import type { ReadRequestContext } from "../../api/request-context";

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

/** How much a read's purpose weighs against another's in a batch: a person's read first, then
 *  the page's first load - neither waits for the budget of background starts - then a targeted
 *  background read, which a recovery read is let start after. */
function urgency(read: ReadRequestContext): number {
  if (read.purpose === "background") return read.origin === "targeted" ? 1 : 0;
  return read.purpose === "initial" ? 2 : 3;
}

/**
 * The client one request of the batch goes through: the client of the most urgent read waiting
 * on it (`urgency`), bound to that read's purpose alone. One request answers every read of its
 * ids, so it goes for the one that is wanted most: a person waiting on one of the names, or the
 * page's first load, takes it out of the background budget, and only a batch that every read of
 * it is background waits for it. It carries no read's query (`ReadOwner`): the request is no one
 * fetch's, so one query leaving the cache, or one fetch a person's read met, neither ends nor
 * changes the read the others wait on.
 */
function batchReader(waiting: readonly Waiting[]): DispatchApiClient {
  const { read, reader } = waiting.reduce((most, each) =>
    urgency(each.read) > urgency(most.read) ? each : most
  );
  return reader.reading(
    read.purpose === "background"
      ? { origin: read.origin, purpose: "background" }
      : { purpose: read.purpose }
  );
}

/**
 * Asks Dispatch which of the session ids read since the last task are ones it holds a record of,
 * in one request per `KNOWN_SESSIONS_MAX` of them, each id in an `id` parameter of its own. Every
 * reference a page draws mounts in one commit, so the reads of every unlisted session it names
 * start in one task and are answered by one request (`GET /api/v1/agents/known`), whatever their
 * number: a page naming many ended sessions costs the read budget one read, not one each
 * (`e2e/refetch-budget.e2e.ts`). Each request names the purpose of the most urgent read waiting
 * on its ids (`batchReader`).
 */
function flush(): void {
  const taken = batch;
  batch = undefined;
  if (taken === undefined) {
    return;
  }
  const ids = [...taken.keys()];
  for (let at = 0; at < ids.length; at += KNOWN_SESSIONS_MAX) {
    const chunk = ids.slice(at, at + KNOWN_SESSIONS_MAX);
    batchReader(chunk.flatMap((id) => taken.get(id) ?? []))
      .getKnownSessions(chunk)
      .then(
        (answer) => {
          const found = new Map(
            (answer.sessions ?? []).map((session) => [session.session_id, session])
          );
          for (const id of chunk) {
            const session = found.get(id);
            const reply = { known: session !== undefined, title: session?.title ?? undefined };
            for (const waiting of taken.get(id) ?? []) waiting.resolve(reply);
          }
        },
        (error: unknown) => {
          for (const id of chunk) {
            for (const waiting of taken.get(id) ?? []) waiting.reject(error);
          }
        }
      );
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
