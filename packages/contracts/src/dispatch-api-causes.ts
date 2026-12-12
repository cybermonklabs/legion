/**
 * The causes a delivery attempt of Dispatch records: the strings the server settles an attempt
 * with and the dashboard reads that attempt by, each one literal that `scripts/gen-go.ts` emits
 * into Go, and `POSSIBLY_DELIVERED_CAUSES`, the list of those the dashboard warns of a second
 * delivery on.
 *
 * This module builds no schema and imports nothing: a constant the dashboard reads must not drag
 * a schema builder into a browser (`dispatch-api-constants.ts`). That module re-exports this one
 * whole, so a reader takes each of these through `@legion/contracts/dispatch-api-constants`, and
 * `dispatch-api.ts` and the package index answer them with that module's other names.
 */

/**
 * The cause a delivery attempt records when the listener never answered its send. The listener
 * publishes before it answers, so a send whose answer missed the window may already have reached
 * the recipient — which is what makes re-sending in another mode a genuine second delivery, and
 * what the dashboard keys that wording on (`POSSIBLY_DELIVERED_CAUSES`). Generated into Go as
 * `contracts.ReceiptTimeoutCause`, so the string the server writes and the string the dashboard
 * recognises are one literal.
 *
 * It is the CAUSE only: the advice that follows from it expires with
 * `DELIVERY_DUPLICATE_WINDOW_MS`, so it is composed at render time and never stored.
 */
export const RECEIPT_TIMEOUT_CAUSE =
  "The listener didn't answer within the send window; the message may already have been delivered.";

/**
 * The error a delete settles each send of its post still pending with: the post's delete ended
 * the attempt, and nothing more - not whether its frame had already reached the session. Each
 * such attempt also gets a failed receipt carrying it. Generated into Go as
 * `contracts.DeletedPostDeliveryError`, so the string the server writes and the string the
 * dashboard reads a delete's receipts and attempts by are one literal.
 */
export const DELETED_POST_DELIVERY_ERROR = "ended by the post's delete";

/**
 * The cause a delivery attempt records when the listener answered its send 503 with the code that
 * says the message may be stored (`maybe_stored`): the listener published it and the message bus
 * never acknowledged the publish, so it may already have reached the recipient, as a receipt
 * timeout may. It is a cause of its own so the attempt's record names what happened - the listener
 * answered, and could not confirm the store - and the dashboard words it as such while giving it
 * the receipt timeout's possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`). Generated
 * into Go as `contracts.StoreUnconfirmedCause`.
 *
 * It is the CAUSE only, as `RECEIPT_TIMEOUT_CAUSE` is.
 */
export const STORE_UNCONFIRMED_CAUSE =
  "The listener sent the message but could not confirm it was stored; the message may already have been delivered.";

/**
 * The last sentence of the failure Dispatch writes (`model.KeptDeliveryFailure` in
 * packages/envoy/internal/dispatch/model) when a copy the Envoy listener deferred for a role ended
 * after a forward of it to the role's holder began and was never confirmed (the expiry notice's
 * `forward_unconfirmed`): the stream may hold that forward, so the holder may already have the
 * message, as a receipt timeout's recipient may. Dispatch settles such an attempt `failed` with
 * `The listener deferred the message, and its forward to the holder of <role> was not confirmed.
 * The holder may already have the message.`, ending in this literal, and the dashboard gives it
 * the receipt timeout's possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`). Generated
 * into Go as `contracts.KeptForwardUnconfirmedCause`.
 */
export const KEPT_FORWARD_UNCONFIRMED_CAUSE = "The holder may already have the message.";

/**
 * The last sentence of each failure Dispatch records, without publishing anything, for a send to a
 * Legion role whose agent the daemon suspended at a person's or at the controller's request: the
 * Dispatch server sent nothing, so no copy of the message is anywhere. The dashboard gives an
 * attempt whose cause ends in it no line about a second delivery and keeps its Retry, which
 * delivers once the daemon resumes the agent. Generated into Go as `contracts.SentNothingCause`,
 * which the server ends each such failure with.
 */
export const SENT_NOTHING_CAUSE = "The Dispatch server sent nothing.";

/**
 * The failure Dispatch of the release before settled an attempt with when a deferred copy's forward
 * to the role's holder was not confirmed. Attempts that release stored still carry it, so the
 * dashboard still warns of a second delivery for it; this build never writes it.
 */
const EARLIER_RELEASE_KEPT_FORWARD_UNCONFIRMED_CAUSE =
  "The Envoy listener kept this message for the role, and a forward to its holder was not confirmed before the listener dropped it; the message may already have been delivered.";

/**
 * The causes whose send may already have reached the recipient, so that re-sending it in another
 * mode delivers it a second time: the one list the dashboard keys that warning on (by exact match
 * or by sentence-ending match, since `KEPT_FORWARD_UNCONFIRMED_CAUSE` is the last sentence of a
 * failure naming its role).
 */
export const POSSIBLY_DELIVERED_CAUSES: readonly string[] = [
  RECEIPT_TIMEOUT_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  EARLIER_RELEASE_KEPT_FORWARD_UNCONFIRMED_CAUSE,
];
