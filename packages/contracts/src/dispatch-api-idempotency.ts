/**
 * The idempotency keys of Dispatch's write routes: the request header that names one write's
 * intent, the header and codes of the keyed-write layer's answers, how long a key is kept, and
 * the two rules a client retries by. `dispatch-api-constants.ts` re-exports every name here, so a
 * reader takes them from that module, its subpath or `dispatch-api.ts` as from any other module of
 * the split; they are a module of their own to keep each module of the split within its bound
 * (`dispatch-api-size.test.ts`). Like that module, this one builds no schema: it imports only
 * `outage` of `http-status.ts`, which imports nothing.
 */

import { outage } from "./http-status";

/**
 * The request header that names one write's intent: the same on every retry of that write, and
 * different for every new press. Dispatch accepts it, optionally, on every `POST` and `PATCH`
 * route (`PUT` and `DELETE` are idempotent already): a repeat with the same key and the same
 * request, once the first has finished, is answered with the first's stored status and body and
 * `IDEMPOTENCY_REPLAYED_HEADER`, and runs nothing again; the same key with a different request is
 * `422 IDEMPOTENCY_KEY_REUSED`; the same key while the first is still running (within
 * `IDEMPOTENCY_LEASE_MS`) is `409 IDEMPOTENCY_KEY_IN_FLIGHT` with `Retry-After: 1`, which a client
 * asks again after. A 5xx, 401, 408 or 429 is not stored, so the next attempt runs the request
 * again - unless the first attempt's write committed before its answer was lost, which a repeat
 * is answered `409 IDEMPOTENCY_KEY_COMMITTED` for, or the first attempt was a `POST
 * /api/v1/definitions` that had called its model, whose 5xx is stored, so a repeat is answered it,
 * or the definition it committed, and the model is not called again. Keys belong to the signed-in
 * login that sent them and are kept `IDEMPOTENCY_KEY_TTL_MS`.
 * Five routes answer a repeat from the record they made rather than the stored body: `POST
 * /api/v1/agents/{session_id}/messages`, `POST /api/v1/broadcasts`, `POST
 * /api/v1/issues/{key}/messages`, `POST /api/v1/issues/{key}/comments` and `POST
 * /api/v1/artifacts/{id}/comments` resume any delivery still owed and answer `201` with
 * `IDEMPOTENCY_REPLAYED_HEADER` and the resource read afresh in the first answer's shape (a
 * broadcast with the first answer's `excluded`), so a recipient whose attempt a live sender holds
 * can still read `pending`, and a repeat after a lost answer is that replay, never
 * `409 IDEMPOTENCY_KEY_COMMITTED`. `POST /api/v1/issues/{key}/status-change` keeps a recovery
 * point too: a repeat of a finished call answers its `200` from what its steps stored, each issue
 * as its step's write answered it, and a repeat that takes the key of a call that stopped runs
 * only the steps the point does not hold. Where a first answer was a comment or an issue message,
 * eight routes answer its repeat with that post read afresh, under the first answer's status: a
 * comment's edit, resolve, reopen, accept and reject, an issue message's edit, and a session's
 * reply to a comment or a message. Any other stored success is not replayed once it holds a
 * comment or an issue message that is deleted (an object whose own id is the post, such as a
 * related-item hit with its snippet) or a document version a delete renamed: such a repeat is the
 * first answer's status with `IDEMPOTENCY_ANSWER_NOT_KEPT`, and where one of the five routes above
 * answers a repeat of an answer a delete so ended from what it made, that replay keeps none of the
 * first answer's other members, such as its `advice`. A post named only in a text, a citation,
 * holds no part of it and ends nothing, and a stored refusal is replayed as it was. A route that
 * writes nothing, one of the four markdown round trips, stores its success as its status and
 * headers alone: a repeat of that success is the first answer's status with
 * `IDEMPOTENCY_ANSWER_NOT_KEPT`, and a call that wrote nothing asks again under a new key. A
 * refusal of such a route is stored and replayed as it was, as any route's. A write without the
 * header is run as it always was, with no replay (the IETF `Idempotency-Key` draft; Google
 * AIP-155).
 */
export const IDEMPOTENCY_KEY_HEADER = "Idempotency-Key";

/** The response header (`?1`, a structured-field boolean) on an answer Dispatch replayed from
 *  the first request under the key rather than ran again. */
export const IDEMPOTENCY_REPLAYED_HEADER = "Idempotency-Replayed";

/** The code of the `409` (with `Retry-After: 1`) for a key whose first request is still running;
 *  nothing was run, and the client asks again under the same key. */
export const IDEMPOTENCY_KEY_IN_FLIGHT = "KEY_IN_FLIGHT";

/** The code of the `409` for a key whose write landed before its answer was lost: Dispatch will
 *  not run it again and has no answer to replay. The write is done; a client treats it as landed
 *  and reads again what it wrote (the event feed carries the change too). */
export const IDEMPOTENCY_KEY_COMMITTED = "KEY_COMMITTED";

/** The code a replay's body carries when Dispatch gives no copy of the first answer: one larger
 *  than it keeps (1 MiB), a success that holds a deleted post or a version a delete renamed, or a
 *  success of a route that writes nothing (`IDEMPOTENCY_KEY_HEADER` says which). The replay has
 *  the first answer's status and this body instead of the first's, and its message says what the
 *  request did, as the key recorded it: a request that wrote ran, and its caller reads what it
 *  wrote; a request that wrote nothing, such as the markdown round trip or the related-item check,
 *  may be sent again under a new key. */
export const IDEMPOTENCY_ANSWER_NOT_KEPT = "ANSWER_NOT_KEPT";

/**
 * Whether an attempt Dispatch answered with `status` (and `code`, its error body's) ended without
 * Dispatch's verdict on the key, so a client asks again under the same key: an outage (`outage`: a
 * 5xx, a 408 or a 429, which Dispatch does not store, `IDEMPOTENCY_KEY_HEADER`), or
 * `409 IDEMPOTENCY_KEY_IN_FLIGHT` (the first request under the key is still running), which is
 * Dispatch's keyed-write layer rather than an outage. Any other answer is Dispatch's verdict, and
 * the same key would be answered with it again. The page and the `dispatch` command both retry by
 * this one rule, but for the one 5xx Dispatch stores, a Define's after its model call, which the
 * page reads as Dispatch's refusal before it asks this rule.
 */
export function retriesUnderKey(status: number, code: string | undefined): boolean {
  return outage(status) || (status === 409 && code === IDEMPOTENCY_KEY_IN_FLIGHT);
}

/**
 * Whether an answer of `status`, `replayed` (it carried `IDEMPOTENCY_REPLAYED_HEADER`) and parsed
 * `body` is a replay whose first answer Dispatch did not keep: a replayed 2xx whose body is
 * `{ code: IDEMPOTENCY_ANSWER_NOT_KEPT }`. Its caller takes no resource from this body: a write
 * that ran reads what it wrote again, and a call that writes nothing asks again under a new key.
 * An answer that is not a replay is the resource itself, whatever it holds.
 */
export function answerNotKept(status: number, replayed: boolean, body: unknown): boolean {
  return (
    replayed &&
    status >= 200 &&
    status < 300 &&
    typeof body === "object" &&
    body !== null &&
    Reflect.get(body, "code") === IDEMPOTENCY_ANSWER_NOT_KEPT
  );
}

/** How long Dispatch keeps a key's answer: 24 hours. */
export const IDEMPOTENCY_KEY_TTL_MS = 24 * 60 * 60 * 1000;
