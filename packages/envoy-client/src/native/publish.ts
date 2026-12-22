import type { Envelope } from "@legion/contracts";
import {
  type CatchupRefusalCode,
  type CatchupRefusalReason,
  type CatchupSettleOutcome,
  NATS_MSG_ID_HEADER,
} from "@legion/contracts/envoy-native";
import { type MsgHdrs, headers as natsHeaders } from "@nats-io/nats-core";
import { natsFailureReason } from "../errors";
import { type CatchupClient, type CatchupOutcome, isRetryRefusal } from "./catchup-client";
import { after, type NativeClock, type NativePeriods } from "./clock";
import { readEnvelope } from "./envelope";
import { type RandomBytes, type RandomId128, randomId128 } from "./ids";
import type { ContextInbox, InboxOutcome } from "./inbox";
import { type PubAck, pubAckAnswer } from "./kv-record";

/**
 * A session context's sends: each one message published straight into ENVOY_NOTIFICATIONS
 * through the session account's import, on the context's own connection, as a request on the
 * context inbox whose answer is the stream's acknowledgement. Nothing relays it.
 *
 * - A send is prepared once (`NativeSends.prepare`), and its body is read there: an empty body
 *   (`empty`), and one no recipient can read (`envelope`: bytes that are no UTF-8, no JSON, or no
 *   envelope the contracts' `EnvelopeSchema` takes, which refuses a `payload_summary` that is only
 *   white space), fail to the sender before anything is reserved or published, so no empty
 *   message reaches a recipient. A body that passes gets its publication id, 128 random bits
 *   drawn once (`randomId128`) and published as the message's `Nats-Msg-Id`. The caller names no
 *   id and draws none: every `publish()` of the prepared send, a retry after a lost
 *   acknowledgement among them, goes under that one id, so the stream stores the message once.
 * - The sender budget: when the deployment sets a sender rate (`senderBudget: "rated"`) and the
 *   envelope's source is `agent` and it names a sender (`sender.session_id`, the stated sender the
 *   contracts' `publicationDigest` reads), each publish first reserves through catch-up's
 *   `reserve`, under a request id of 128 random bits, with the publication id and the source. A
 *   reservation that gets no answer within `reservationWaitMs` answers `unavailable` with the
 *   unavailable interval and publishes nothing; a refusal that carries a retry answers
 *   `unavailable` with its `retry_after_ms`, and with its `reason` where it names one, and
 *   publishes nothing. The sender's empty budget is such a refusal: `unavailable` with the reason
 *   `sender_rate_limited` and the wait until the budget holds one message again, after which a
 *   publish again of the same send is decided again. A publish again of the same send keeps its
 *   publication id and reserves under it, which the service answers from the reservation it holds
 *   within one refill time of that reservation's making, so a duplicate send reuses its
 *   reservation, and charges again under a new instance after it. A counted reservation's answer
 *   names its instance, 128 random bits the service drew. After the publish, a counted
 *   reservation is settled through `settle`, naming that publish's reservation's instance, with
 *   the word the acknowledgement gives (CATCHUP_SETTLE_OUTCOMES): `stored` for a stored message;
 *   `uncertain` for no acknowledgement or a duplicate answer to this send's own resend; `refused`
 *   for a refusal before or at the server; `not_captured` where no stream captures the subject;
 *   `duplicate` for a duplicate answer to this send's first publish. A settle that names an
 *   instance the service does not hold open refunds nothing. With no rate, or a message the
 *   budget does not count, nothing is reserved or settled.
 * - The stream's refusal of a message past ENVOY_NOTIFICATIONS' `max_msg_size`, the source
 *   admission limit, and nats.js's refusal of one past the server's max payload before it sends
 *   it, are the too-large refusal. A stream at one of its limits that discards new messages (its
 *   bytes, its messages, or one subject's messages) refuses the message as `store_full`, naming
 *   that limit, and drops nothing it holds: the library sends it no more, its reservation is
 *   settled `refused`, and a publish again of the same send once the stream has room is stored
 *   under the send's id. Any other failure nats.js reports carries its error's name.
 */

/** Whether the deployment sets a sender rate. The token answer carries none: the caller supplies
 *  the deployment's setting, and `unrated` (a rate of zero or none) reserves nothing. */
export type SenderBudget = "rated" | "unrated";

/** Why a body cannot be sent, found before anything is reserved or published. */
export type NativeBodyRefusal =
  /** A body of no bytes. */
  | { readonly reason: "empty" }
  /** A body that holds no envelope a recipient can read, a blank `payload_summary` among them:
   *  what it is not. */
  | { readonly reason: "envelope"; readonly detail: string };

/** A limit of a stream that discards new messages: its bytes (`max_bytes`), its messages
 *  (`max_msgs`), or one subject's messages (`max_msgs_per_subject` with
 *  `discard_new_per_subject`). */
export type NativeStoreLimit = "bytes" | "messages" | "messages_per_subject";

/** Why a publish left nothing of the send stored. */
export type NativeSendRefusal =
  /** Past ENVOY_NOTIFICATIONS' `max_msg_size`, the source admission limit, which the stream
   *  refused, or past the server's max payload, which nats.js refused before sending. */
  | { readonly reason: "too_large"; readonly detail: string }
  /** The stream is at `limit` and discards new messages: a publish again of the same send once
   *  it has room is stored. */
  | { readonly reason: "store_full"; readonly limit: NativeStoreLimit }
  /** No stream captures the subject: the publish had no responder. */
  | { readonly reason: "not_captured" }
  /** The stream refused it for another reason: nats-server's error code and its words. */
  | { readonly reason: "stream_refused"; readonly errCode: number; readonly description: string }
  /** nats.js refused the publish before sending it: its error's name and the reason a log may
   *  print (`natsFailureReason`). */
  | { readonly reason: "publish_failed"; readonly name: string; readonly detail: string };

/** What became of a publish's reservation. */
export type NativeSendBudget =
  /** Nothing was charged: no rate, a message the budget does not count, or a reservation the
   *  service answered as uncounted. */
  | { readonly type: "uncounted" }
  /** The reservation was settled with `outcome`, and the service gave the charge back or not. */
  | {
      readonly type: "settled";
      readonly outcome: CatchupSettleOutcome;
      readonly refunded: boolean;
    }
  /** The settle got no answer, or a refusal that is no retry: the charge stays as reserved. */
  | { readonly type: "unsettled"; readonly outcome: CatchupSettleOutcome };

/** What became of one `publish()` of a prepared send. */
export type NativeSendOutcome =
  /** The stream stored the message at `seq`. */
  | {
      readonly type: "stored";
      readonly stream: string;
      readonly seq: number;
      readonly budget: NativeSendBudget;
    }
  /**
   * The stream answered with the message it already holds at `seq` under this send's id. With
   * `resend`, an earlier publish of this send went out, and the answer may name what it stored;
   * without, no publish of this send went out before, so another publish took the id and nothing
   * of this send is stored.
   */
  | {
      readonly type: "duplicate";
      readonly stream: string;
      readonly seq: number;
      readonly resend: boolean;
      readonly budget: NativeSendBudget;
    }
  /** No acknowledgement within `requestTimeoutMs`, or the session stopped first: the stream may
   *  hold the message. A publish again keeps its id. */
  | { readonly type: "unacknowledged"; readonly budget: NativeSendBudget }
  | {
      readonly type: "refused";
      readonly refusal: NativeSendRefusal;
      readonly budget: NativeSendBudget;
    }
  /**
   * The reservation got no answer, or one asking for a retry: nothing was published, and the send
   * keeps its publication id; publish again after `retryAfterMs`. `reason` is the refusal's, where
   * it names its cause: `sender_rate_limited` for the sender's empty budget, whose `retryAfterMs`
   * is the wait until the budget holds one message again.
   */
  | {
      readonly type: "unavailable";
      readonly retryAfterMs: number;
      readonly reason?: CatchupRefusalReason;
    }
  /** The catch-up service refused the reservation for good: nothing was published. */
  | { readonly type: "reservation_refused"; readonly code: CatchupRefusalCode }
  /** The session has stopped: nothing was published. */
  | { readonly type: "closed" };

/** One send, prepared: its publication id is drawn, and every `publish()` goes under it. */
export interface PreparedSend {
  readonly subject: string;
  readonly publicationId: RandomId128;
  /** Publishes the send, or answers the outcome of the publish of it already under way. */
  publish(): Promise<NativeSendOutcome>;
}

/** What `NativeSends.prepare` made of a body. */
export type PreparedSendResult =
  | { readonly type: "prepared"; readonly send: PreparedSend }
  | { readonly type: "refused"; readonly refusal: NativeBodyRefusal };

export interface NativeSendsOptions {
  /** The context inbox of the connection that publishes. */
  readonly inbox: ContextInbox;
  /** The catch-up client on that inbox, which reserves and settles. */
  readonly client: CatchupClient;
  readonly clock: NativeClock;
  readonly periods: NativePeriods;
  readonly random: RandomBytes;
  readonly senderBudget: SenderBudget;
  /** False once the session stopped: a publish then answers `closed`. */
  readonly open: () => boolean;
}

/** nats-server's error code for a message larger than its stream's `max_msg_size`
 *  (JSStreamMessageExceedsMaximumErr), which nats.js names no constant for. */
const STREAM_MESSAGE_EXCEEDS_MAXIMUM = 10054;

/** nats-server's error code for a message its stream did not store (JSStreamStoreFailedF), whose
 *  description is the store's own error; nats.js names no constant for it. */
const STREAM_STORE_FAILED = 10077;

/** The store's errors under STREAM_STORE_FAILED from a stream at a limit that discards new
 *  messages (nats-server's ErrMaxBytes, ErrMaxMsgs and ErrMaxMsgsPerSubject), by the limit each
 *  names. The code alone also answers a store that failed otherwise, a closed one among them. */
const FULL_STORE_LIMITS: ReadonlyMap<string, NativeStoreLimit> = new Map([
  ["maximum bytes exceeded", "bytes"],
  ["maximum messages exceeded", "messages"],
  ["maximum messages per subject exceeded", "messages_per_subject"],
]);

/** nats.js's words for a message past the server's max payload, which it refuses with an
 *  `InvalidArgumentError` before it sends anything (protocol.js `publish`). */
const MAX_PAYLOAD_EXCEEDED = "'payload' max_payload size exceeded";

/** The envelope `body` holds, or why no recipient could read it. A body of a format newer than
 *  this library reads is refused too: the library cannot check what it would publish. */
function readBody(
  body: Uint8Array
): { readonly envelope: Envelope } | { readonly refusal: NativeBodyRefusal } {
  if (body.length === 0) return { refusal: { reason: "empty" } };
  const read = readEnvelope(body);
  if ("envelope" in read) return read;
  const detail =
    "newerFormat" in read
      ? `the body names envelope format ${read.newerFormat}, newer than this library reads`
      : read.not;
  return { refusal: { reason: "envelope", detail } };
}

/** A refusal nats.js made before sending: too large where it names the max payload. */
function publishRefusal(error: unknown): NativeSendRefusal {
  const detail = natsFailureReason(error);
  if (!(error instanceof Error)) return { reason: "publish_failed", name: typeof error, detail };
  if (error.name === "InvalidArgumentError" && error.message === MAX_PAYLOAD_EXCEEDED) {
    return { reason: "too_large", detail: "past the server's max payload" };
  }
  return { reason: "publish_failed", name: error.name, detail };
}

/** The stream's refusal of a message: too large past its `max_msg_size`, full at a limit that
 *  discards new messages, or else its code and words. */
function streamRefusal(errCode: number, description: string): NativeSendRefusal {
  if (errCode === STREAM_MESSAGE_EXCEEDS_MAXIMUM) {
    return { reason: "too_large", detail: description };
  }
  const limit = errCode === STREAM_STORE_FAILED ? FULL_STORE_LIMITS.get(description) : undefined;
  if (limit !== undefined) return { reason: "store_full", limit };
  return { reason: "stream_refused", errCode, description };
}

/** A context's sends, on its inbox and its catch-up client. */
export class NativeSends {
  private readonly options: NativeSendsOptions;

  constructor(options: NativeSendsOptions) {
    this.options = options;
  }

  /** Reads `body`, and draws the send's publication id when it is one a recipient can read. */
  prepare(subject: string, body: Uint8Array): PreparedSendResult {
    const read = readBody(body);
    if ("refusal" in read) return { type: "refused", refusal: read.refusal };
    const { envelope } = read;
    const { options } = this;
    const counted =
      options.senderBudget === "rated" &&
      envelope.source === "agent" &&
      envelope.sender !== undefined;
    return {
      type: "prepared",
      send: new OneSend(options, subject, body, counted ? envelope.source : undefined),
    };
  }
}

/** What a reservation answered: a reservation, with the instance a counted one's settle names
 *  (undefined for an uncounted one), or the outcome the send answers with. */
type Reservation =
  | { readonly type: "reserved"; readonly instance: string | undefined }
  | NativeSendOutcome;

class OneSend implements PreparedSend {
  readonly subject: string;
  readonly publicationId: RandomId128;
  private readonly options: NativeSendsOptions;
  private readonly body: Uint8Array;
  private readonly headers: MsgHdrs;
  /** The source a reservation names, for a counted send; undefined for one never reserved. */
  private readonly countedSource: string | undefined;
  /** An earlier publish of this send went out, so a duplicate answer may name its message. */
  private published = false;
  private underWay: Promise<NativeSendOutcome> | undefined;

  constructor(
    options: NativeSendsOptions,
    subject: string,
    body: Uint8Array,
    countedSource: string | undefined
  ) {
    this.options = options;
    this.subject = subject;
    this.body = body;
    this.countedSource = countedSource;
    this.publicationId = randomId128(options.random);
    this.headers = natsHeaders();
    this.headers.set(NATS_MSG_ID_HEADER, this.publicationId);
  }

  publish(): Promise<NativeSendOutcome> {
    if (this.underWay !== undefined) return this.underWay;
    const underWay = this.attempt().finally(() => {
      this.underWay = undefined;
    });
    this.underWay = underWay;
    return underWay;
  }

  /** One publish: its reservation where counted, the publish itself, then the settle. A send
   *  that reserves nothing publishes before this returns its promise. */
  private async attempt(): Promise<NativeSendOutcome> {
    if (!this.options.open()) return { type: "closed" };
    let instance: string | undefined;
    if (this.countedSource !== undefined) {
      const reservation = await this.reserve(this.countedSource);
      if (reservation.type !== "reserved") return reservation;
      instance = reservation.instance;
      if (!this.options.open()) return { type: "closed" };
    }
    const { inbox, periods } = this.options;
    const resend = this.published;
    let acknowledged: Promise<InboxOutcome<PubAck>>;
    try {
      acknowledged = inbox.request<PubAck>(
        this.subject,
        this.body,
        periods.requestTimeoutMs,
        pubAckAnswer,
        this.headers
      );
    } catch (error) {
      const refusal = publishRefusal(error);
      return { type: "refused", refusal, budget: await this.settle(instance, "refused") };
    }
    this.published = true;
    const outcome = await acknowledged;
    switch (outcome.type) {
      case "answer": {
        const ack = outcome.value;
        if ("errCode" in ack) {
          const refusal = streamRefusal(ack.errCode, ack.description);
          return { type: "refused", refusal, budget: await this.settle(instance, "refused") };
        }
        if (!ack.duplicate) {
          const budget = await this.settle(instance, "stored");
          return { type: "stored", stream: ack.stream, seq: ack.seq, budget };
        }
        const budget = await this.settle(instance, resend ? "uncertain" : "duplicate");
        return { type: "duplicate", stream: ack.stream, seq: ack.seq, resend, budget };
      }
      case "no_responders":
        return {
          type: "refused",
          refusal: { reason: "not_captured" },
          budget: await this.settle(instance, "not_captured"),
        };
      case "lost":
      case "closed":
        return { type: "unacknowledged", budget: await this.settle(instance, "uncertain") };
    }
  }

  private async reserve(source: string): Promise<Reservation> {
    const { client, periods } = this.options;
    const outcome: CatchupOutcome<"reserve"> = await client.send(
      "reserve",
      client.newRequestId(),
      { publication_id: this.publicationId, source },
      periods.reservationWaitMs
    );
    switch (outcome.type) {
      case "answer": {
        const reply = outcome.value;
        // The contracts' decoder takes an instance exactly when the reservation is counted.
        if ("result" in reply) return { type: "reserved", instance: reply.result.instance };
        const { refusal } = reply;
        if (!isRetryRefusal(refusal)) return { type: "reservation_refused", code: refusal.code };
        const { retry_after_ms: retryAfterMs, reason } = refusal;
        return reason === undefined
          ? { type: "unavailable", retryAfterMs }
          : { type: "unavailable", retryAfterMs, reason };
      }
      case "lost":
      case "no_responders":
        return { type: "unavailable", retryAfterMs: periods.unavailableRetryMs };
      case "closed":
        return { type: "closed" };
    }
  }

  /** Settles the counted reservation of `instance` with `outcome`, naming that instance, and
   *  sends the same settle again after each retry refusal's interval; nothing for an uncounted
   *  reservation, which has no instance. */
  private async settle(
    instance: string | undefined,
    outcome: CatchupSettleOutcome
  ): Promise<NativeSendBudget> {
    if (instance === undefined) return { type: "uncounted" };
    const { client, clock, periods } = this.options;
    const requestId = client.newRequestId();
    for (;;) {
      const answer = await client.send(
        "settle",
        requestId,
        { publication_id: this.publicationId, instance, outcome },
        periods.reservationWaitMs
      );
      if (answer.type !== "answer") return { type: "unsettled", outcome };
      const reply = answer.value;
      if ("result" in reply) return { type: "settled", outcome, refunded: reply.result.refunded };
      if (!isRetryRefusal(reply.refusal) || !this.options.open()) {
        return { type: "unsettled", outcome };
      }
      await after(clock, reply.refusal.retry_after_ms);
    }
  }
}
