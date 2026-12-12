import {
  buildServiceFrame,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  type CatchupAnswer,
  type CatchupFramesResult,
  type CatchupGap,
  type CatchupRefusal,
  type CatchupRegisterResult,
  type CatchupSettleOutcome,
  type CatchupVerb,
  type CatchupWireTypes,
  decodeCatchup,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_SESSION_MAILBOX_PREFIX,
  encodeCatchup,
  formatNatsTimeStamp,
  parseNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "@legion/contracts";
import {
  type JetStreamManager,
  jetstreamManager,
  type MsgRequest,
  type StoredMsg,
} from "@nats-io/jetstream";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import { mailboxesState, msgHeaders, nativeHeaders } from "./cluster";

/**
 * A stand-in of the catch-up service, in the store account: it serves
 * `envoy.catchup.v1.<verb>.session.<sid>.<ctx>` for the verbs the native library sends, decodes
 * each request and encodes each answer through the contracts' catch-up codec, and publishes each
 * catch-up frame on the context's live subject through the contracts' frame builder. It follows
 * R1 and R2 of the catch-up service's spec as far as the library's cases need:
 * - it reads its own clock, then ENVOY_MAILBOXES' identity and tail together, and returns that
 *   time with the tail in each tail, registration and read answer;
 * - a read takes the copies of the context's own mailbox after `mailbox_seq` (or, for a merged
 *   view, of every mailbox of the session after `read_seq`) up to the tail it captured, reads
 *   them again when the stream's identity changed under it, sends a frame for each in stream
 *   order, each `Nats-Last-Sequence` the previous frame's sequence (the start cursor for the
 *   first), and answers with the last frame's sequence;
 * - it holds one outstanding read per context: a second gets `unavailable` with a one-second
 *   retry until the first is answered or its answer is dropped;
 * - a retry of a registration (its request id again) gets the answer the first got;
 * - after a retirement it answers the context's tail check `retired`, until it registers again;
 * - it keeps each request it serves under the id the service stores a queued request under, the
 *   authenticated session and context of its subject with its request id, so two contexts'
 *   requests that carry one request id are both kept and both served. Made with
 *   `storeKey: "request_id"` it keeps a request under its request id alone, as an endpoint that
 *   drops that prefix would: a request whose id another context's request holds is then a
 *   duplicate store, answered `unavailable` as the service answers one, and never served. It keeps
 *   them in memory, never in a stream;
 * - it keeps each sender reservation under its session and publication id: a reservation again of
 *   a publication it holds reuses it and charges nothing more, and each settle records its
 *   outcome and gives the charge back once for `refused`, `not_captured` and `duplicate`.
 *
 * It leaves out the rest: no ENVOY_CATCHUP_REQUESTS queue, replicas, Q, D or S; no context,
 * transfer or dead-letter record in any stream (a record's sequence is a count of its own); no
 * topic limit, context cap, scope, transfer key or profile check; no merged-view floor, filter or
 * eligibility (a merged view under another identity is a `stream_replaced` gap from its first
 * copy); no retention gap of its own (a test hands the next read's answer one with
 * `answerGap`), no page bound, and no sender rate (every reservation is counted, and a test
 * refuses one with `refuse`). A request of a verb it does not serve
 * (`follow`, `unfollow`, `read`), or one that does not decode, is recorded and not answered.
 */

/** The verbs the native library sends, which the stand-in answers. */
export const SERVED_VERBS = [
  "tail",
  "catchup",
  "register",
  "retire",
  "deadletter",
  "reserve",
  "settle",
] as const satisfies readonly CatchupVerb[];
export type ServedVerb = (typeof SERVED_VERBS)[number];

/** Each served verb's request and answer type in the codec. */
const WIRE = {
  tail: { request: "CatchupTailRequest", answer: "CatchupTailAnswer" },
  catchup: { request: "CatchupCatchupRequest", answer: "CatchupCatchupAnswer" },
  register: { request: "CatchupRegisterRequest", answer: "CatchupRegisterAnswer" },
  retire: { request: "CatchupRetireRequest", answer: "CatchupRetireAnswer" },
  deadletter: { request: "CatchupDeadLetterRequest", answer: "CatchupDeadLetterAnswer" },
  reserve: { request: "CatchupReserveRequest", answer: "CatchupReserveAnswer" },
  settle: { request: "CatchupSettleRequest", answer: "CatchupSettleAnswer" },
} as const satisfies Record<
  ServedVerb,
  { readonly request: keyof CatchupWireTypes; readonly answer: keyof CatchupWireTypes }
>;

/** A decoded request of a served verb. */
export type ServedRequest = CatchupWireTypes[(typeof WIRE)[ServedVerb]["request"]];

/** One request the stand-in received, whatever became of it. */
export interface CatchupRequestRecord {
  /** The verb its subject names. */
  readonly verb: string;
  readonly sid: string;
  readonly ctx: string;
  /** The stand-in's clock when the request arrived. */
  readonly receivedAt: number;
  /** The request as it decoded; undefined when `unanswered` says why not. */
  readonly request?: ServedRequest;
  /** Why the stand-in answers nothing: an unserved verb, no reply subject, or the decoder's
   *  refusal. */
  readonly unanswered?: string;
  /** The request whose stored id it duplicated: it was answered `unavailable` and not served. */
  readonly duplicateOf?: StoredRequest;
}

/** What a request is kept under: its authenticated session and context with its request id, as
 *  the catch-up service keeps it, or its request id alone. */
export type StoreKey = "authenticated" | "request_id";

/** A request the stand-in kept, which it then served. */
export interface StoredRequest {
  readonly verb: ServedVerb;
  readonly sid: string;
  readonly ctx: string;
  readonly requestId: string;
}

/** A sender reservation the stand-in holds. */
export interface SenderReservation {
  readonly sid: string;
  readonly publicationId: string;
  readonly source: string;
  /** How many reservations named it: the first made it, and each later one reused it. */
  readonly reserves: number;
  /** Each settle's outcome, in order. */
  readonly settles: readonly CatchupSettleOutcome[];
  /** Whether a settle gave its charge back. */
  readonly refunded: boolean;
}

/** What a tail check of a context answers: its tail (`registered`), `retired` with the
 *  retirement record's sequence, or `unknown`. */
export type TailState =
  | { readonly state: "registered" }
  | { readonly state: "retired"; readonly retirementSeq: number }
  | { readonly state: "unknown" };

/** A registration answer's first watermark: `accounted_at` is required above 0. */
export interface Watermark {
  readonly accounted_seq: number;
  readonly accounted_at?: string;
}

/** Which frame of the next catch-up read is left out: the middle one, the last one, or the one at
 *  an index from 0. */
export type DroppedFrame = "middle" | "last" | number;

export interface CatchupStandInOptions {
  /** A store-account connection (`cluster.connectStore("catchup")`), which the stand-in uses and
   *  leaves open. */
  readonly connection: NatsConnection;
  /** The stand-in's clock, milliseconds since the Unix epoch: its receive times and the times its
   *  answers return. `Date.now` unless given. */
  readonly now?: () => number;
  /** What it keeps each request under: `authenticated` unless given. */
  readonly storeKey?: StoreKey;
}

export interface CatchupStandIn {
  /** Every request, in the order it arrived. */
  readonly requests: readonly CatchupRequestRecord[];
  /** Every request it kept, in the order it kept them. */
  readonly stored: readonly StoredRequest[];
  /** The reservations of session `sid`'s sends, in the order they were made. */
  reservations(sid: string): readonly SenderReservation[];
  /** Answers the next `times` requests of `verb` with `refusal`: an `unavailable` or a
   *  `transfer_pending` with its `retry_after_ms`, a retirement that fails, … */
  refuse(verb: ServedVerb, refusal: CatchupRefusal, times?: number): void;
  /** Holds the next `times` answers of `verb` until {@link release}; a held read stays the
   *  context's outstanding one. */
  hold(verb: ServedVerb, times?: number): void;
  /** Sends every held answer of `verb` (of every verb when none is given), in the order they were
   *  held, and returns how many it sent. */
  release(verb?: ServedVerb): number;
  /** Sends none of the next `times` answers of `verb`, as an answer lost on its way. */
  dropAnswer(verb: ServedVerb, times?: number): void;
  /** Leaves one frame out of the next catch-up read that sends any; its answer still names the
   *  read's last frame. */
  dropFrame(which: DroppedFrame): void;
  /** Puts `gap` in the answer of the next catch-up read, as a read that returned no copy above
   *  the context's watermark reports a retention gap. */
  answerGap(gap: CatchupGap): void;
  /** What the context's tail checks answer from now on. */
  tailState(sid: string, ctx: string, state: TailState): void;
  /** The first watermark the context's registrations return from now on, in place of the
   *  captured tail and time. */
  watermark(sid: string, ctx: string, watermark: Watermark): void;
  /** The results of the context's registrations, in the order they were made: a retry of one
   *  gets the first's result again and adds none. */
  registered(sid: string, ctx: string): readonly CatchupRegisterResult[];
  /** Stops serving: drains its subscription, waits for the request it is serving, and sends no
   *  held answer. */
  close(): Promise<void>;
}

/** An answer on its way: its verb, the context it is for, where it goes and its text. */
interface Answer {
  readonly verb: ServedVerb;
  readonly context: string;
  readonly reply: string;
  readonly text: string;
}

/** The values a knob gives the next requests of each verb, one per request. */
class Countdown<T> {
  private readonly queued = new Map<ServedVerb, T[]>();
  add(verb: ServedVerb, value: T, times: number): void {
    if (!Number.isSafeInteger(times) || times < 1) throw new RangeError(`${times} is no count`);
    this.queued.set(verb, [...(this.queued.get(verb) ?? []), ...Array<T>(times).fill(value)]);
  }
  take(verb: ServedVerb): T | undefined {
    return this.queued.get(verb)?.shift();
  }
}

/** The index of the frame `which` leaves out of a read of `count` frames. */
function droppedIndex(which: DroppedFrame, count: number): number {
  if (which === "middle") return Math.floor((count - 1) / 2);
  if (which === "last") return count - 1;
  return which;
}

/** Starts the stand-in on `options.connection`, subscribed once the returned promise resolves. */
export async function catchupStandIn(options: CatchupStandInOptions): Promise<CatchupStandIn> {
  const { connection } = options;
  const now = options.now ?? Date.now;
  const jsm: JetStreamManager = await jetstreamManager(connection, { checkAPI: false });
  const requests: CatchupRequestRecord[] = [];
  const refusals = new Countdown<CatchupRefusal>();
  const holds = new Countdown<true>();
  const drops = new Countdown<true>();
  const held: Answer[] = [];
  /** The contexts whose read is outstanding. */
  const reading = new Set<string>();
  const tailStates = new Map<string, TailState>();
  const watermarks = new Map<string, Watermark>();
  const registrations = new Map<string, CatchupRegisterResult>();
  const storeKey = options.storeKey ?? "authenticated";
  /** Each kept request, by the key `storeKey` names. */
  const store = new Map<string, StoredRequest>();
  const stored: StoredRequest[] = [];
  /** Each reservation, by `<sid>.<publication id>`. */
  const reservations = new Map<
    string,
    { -readonly [K in keyof SenderReservation]: SenderReservation[K] } & {
      settles: CatchupSettleOutcome[];
    }
  >();
  let droppedFrame: DroppedFrame | undefined;
  let answerGap: CatchupGap | undefined;
  let recordSeq = 0;

  function send(answer: Answer): void {
    if (answer.verb === "catchup") reading.delete(answer.context);
    connection.publish(answer.reply, answer.text);
  }

  /** Sends `answer` unless a knob holds or drops it. */
  function deliver(answer: Answer): void {
    if (drops.take(answer.verb) !== undefined) {
      if (answer.verb === "catchup") reading.delete(answer.context);
    } else if (holds.take(answer.verb) !== undefined) {
      held.push(answer);
    } else {
      send(answer);
    }
  }

  /** Reads the clock, then ENVOY_MAILBOXES' identity and tail. */
  async function capture() {
    const at = formatNatsTimeStamp(BigInt(Math.floor(now())) * 1_000_000n);
    return { at, ...(await mailboxesState(jsm)) };
  }

  /** The stored messages after `cursor` up to `tail` whose subject `filter` matches, each read
   *  from the stream's leader. */
  async function read(filter: string, cursor: number, tail: number): Promise<StoredMsg[]> {
    const items: StoredMsg[] = [];
    for (let seq = cursor + 1; seq <= tail; ) {
      // The leader's message get takes `next_by_subj` (a subject filter, wildcards allowed) from
      // `seq`, which nats.js's MsgRequest type leaves out; a direct get could be answered by a
      // replica behind the tail.
      const query = { seq, next_by_subj: filter } as unknown as MsgRequest;
      const item = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, query);
      if (item === null || item.seq > tail) break;
      items.push(item);
      seq = item.seq + 1;
    }
    return items;
  }

  async function catchup(
    sid: string,
    ctx: string,
    request: CatchupWireTypes["CatchupCatchupRequest"]
  ): Promise<CatchupFramesResult> {
    const merged = "read_seq" in request;
    const filter = merged
      ? `${ENVOY_SESSION_MAILBOX_PREFIX}${sid}.*`
      : sessionMailboxSubject(sid, ctx);
    const cursor = merged ? request.read_seq : request.mailbox_seq;
    let captured = await capture();
    let items = await read(filter, cursor, captured.tail);
    while ((await mailboxesState(jsm)).identity !== captured.identity) {
      captured = await capture();
      items = await read(filter, cursor, captured.tail);
    }
    const { at, identity, tail } = captured;
    const drop =
      droppedFrame === undefined || items.length === 0
        ? -1
        : droppedIndex(droppedFrame, items.length);
    if (items.length > 0) droppedFrame = undefined;
    const live = sessionLiveSubject(sid, ctx);
    let last = cursor;
    for (const [index, item] of items.entries()) {
      const storedAtNs = parseNatsTimeStamp(item.timestamp);
      if (storedAtNs === undefined) {
        throw new Error(`message ${item.seq} of ${ENVOY_MAILBOXES_STREAM} has no stored time`);
      }
      const frame = buildServiceFrame({
        kind: "catchup",
        stored: {
          subject: item.subject,
          sequence: BigInt(item.seq),
          storedAtNs,
          headers: nativeHeaders(item.header),
        },
        readStreamId: identity,
        requestId: request.request_id,
        lastSequence: BigInt(last),
      });
      if (!frame.ok) {
        throw new Error(
          `the contracts refuse a catch-up frame of message ${item.seq}: ${JSON.stringify(frame.refusal)}`
        );
      }
      last = item.seq;
      if (index !== drop) connection.publish(live, item.data, { headers: msgHeaders(frame.value) });
    }
    let gap: CatchupGap | null = null;
    if (answerGap !== undefined) {
      gap = answerGap;
      answerGap = undefined;
    } else if (merged && request.mailbox_stream_id !== identity) {
      gap = { kind: "stream_replaced", first_seq: BigInt(items[0]?.seq ?? tail + 1) };
    }
    return {
      mailbox_stream_id: identity,
      tail_seq: tail,
      tail_at: at,
      last_frame_seq: last,
      gap,
      bound_ended: false,
    };
  }

  /** The result, or the refusal, of one decoded request of `verb`. */
  async function answer(
    verb: ServedVerb,
    sid: string,
    ctx: string,
    request: ServedRequest
  ): Promise<CatchupAnswer<unknown>> {
    const context = `${sid}.${ctx}`;
    const { request_id } = request;
    const refusal = refusals.take(verb);
    if (refusal !== undefined) return { request_id, refusal };
    switch (verb) {
      case "tail": {
        const state = tailStates.get(context) ?? { state: "registered" };
        if (state.state === "retired") {
          return { request_id, refusal: { code: "retired", retirement_seq: state.retirementSeq } };
        }
        if (state.state === "unknown") return { request_id, refusal: { code: "unknown" } };
        const { at, identity, tail } = await capture();
        return { request_id, result: { mailbox_stream_id: identity, tail_seq: tail, tail_at: at } };
      }
      case "catchup": {
        const read = request as CatchupWireTypes["CatchupCatchupRequest"];
        return { request_id, result: await catchup(sid, ctx, read) };
      }
      case "register": {
        const key = `${context}.${request_id}`;
        let result = registrations.get(key);
        if (result === undefined) {
          const { at, identity, tail } = await capture();
          recordSeq += 1;
          result = {
            mailbox_stream_id: identity,
            tail_seq: tail,
            tail_at: at,
            ...(watermarks.get(context) ?? { accounted_seq: tail, accounted_at: at }),
            registration_seq: recordSeq,
          };
          registrations.set(key, result);
        }
        tailStates.set(context, { state: "registered" });
        return { request_id, result };
      }
      case "retire":
        recordSeq += 1;
        tailStates.set(context, { state: "retired", retirementSeq: recordSeq });
        return { request_id, result: { record_seq: recordSeq } };
      case "deadletter":
        recordSeq += 1;
        return { request_id, result: { record_seq: recordSeq } };
      case "reserve": {
        const { publication_id, source } = request as CatchupWireTypes["CatchupReserveRequest"];
        const key = `${sid}.${publication_id}`;
        const reservation = reservations.get(key);
        if (reservation === undefined) {
          reservations.set(key, {
            sid,
            publicationId: publication_id,
            source,
            reserves: 1,
            settles: [],
            refunded: false,
          });
        } else {
          reservation.reserves += 1;
        }
        return { request_id, result: { counted: true } };
      }
      case "settle": {
        const { publication_id, outcome } = request as CatchupWireTypes["CatchupSettleRequest"];
        const reservation = reservations.get(`${sid}.${publication_id}`);
        const refund = outcome !== "stored" && outcome !== "uncertain";
        let refunded = false;
        if (reservation !== undefined) {
          reservation.settles.push(outcome);
          if (refund && !reservation.refunded) {
            reservation.refunded = true;
            refunded = true;
          }
        }
        return { request_id, result: { refunded } };
      }
    }
  }

  /** The JSON text of `value`, through the codec's answer type of `verb`. */
  const encode = (verb: ServedVerb, value: CatchupAnswer<unknown>) =>
    encodeCatchup(WIRE[verb].answer, value as never);

  async function receive(message: Msg): Promise<void> {
    const receivedAt = now();
    const [, , , verb = "", , sid = "", ctx = ""] = message.subject.split(".");
    const base = { verb, sid, ctx, receivedAt };
    const served = SERVED_VERBS.find((each) => each === verb);
    if (served === undefined) {
      requests.push({ ...base, unanswered: `the stand-in serves no ${verb}` });
      return;
    }
    if (message.reply === undefined || message.reply === "") {
      requests.push({ ...base, unanswered: "a request with no reply subject" });
      return;
    }
    let request: ServedRequest;
    try {
      if (sessionServiceSubject(served, sid, ctx) !== message.subject) {
        throw new Error(`${message.subject} is no session service subject`);
      }
      request = decodeCatchup(WIRE[served].request, message.string());
    } catch (error) {
      requests.push({
        ...base,
        unanswered: error instanceof Error ? error.message : String(error),
      });
      return;
    }
    const context = `${sid}.${ctx}`;
    const key =
      storeKey === "authenticated" ? `${context}.${request.request_id}` : request.request_id;
    const holder = store.get(key);
    if (holder !== undefined && (holder.sid !== sid || holder.ctx !== ctx)) {
      // A duplicate store: the request is lost, and the service answers it `unavailable`.
      requests.push({ ...base, request, duplicateOf: holder });
      const refusal: CatchupRefusal = {
        code: "unavailable",
        retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      };
      connection.publish(
        message.reply,
        encode(served, { request_id: request.request_id, refusal })
      );
      return;
    }
    if (holder === undefined) {
      const kept: StoredRequest = { verb: served, sid, ctx, requestId: request.request_id };
      store.set(key, kept);
      stored.push(kept);
    }
    requests.push({ ...base, request });
    if (served === "catchup" && reading.has(context)) {
      const refusal: CatchupRefusal = {
        code: "unavailable",
        retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      };
      connection.publish(
        message.reply,
        encode(served, { request_id: request.request_id, refusal })
      );
      return;
    }
    if (served === "catchup") reading.add(context);
    let result: CatchupAnswer<unknown>;
    try {
      result = await answer(served, sid, ctx, request);
    } catch (error) {
      reading.delete(context);
      throw error;
    }
    deliver({ verb: served, context, reply: message.reply, text: encode(served, result) });
  }

  // Requests are served one after another, in the order they arrived.
  let serving: Promise<void> = Promise.resolve();
  const subscription = connection.subscribe(`${ENVOY_CATCHUP_PREFIX}*.session.*.*`, {
    callback: (error, message) => {
      if (error !== null) return;
      serving = serving.then(() =>
        receive(message).catch((failure: unknown) => {
          console.error(`catch-up stand-in: ${message.subject}: ${String(failure)}`);
        })
      );
    },
  });
  await connection.flush();

  return {
    requests,
    stored,
    reservations: (sid) =>
      [...reservations.values()]
        .filter((reservation) => reservation.sid === sid)
        .map((reservation) => ({ ...reservation, settles: [...reservation.settles] })),
    refuse: (verb, refusal, times = 1) => refusals.add(verb, refusal, times),
    hold: (verb, times = 1) => holds.add(verb, true, times),
    release(verb) {
      const due = held.filter((entry) => verb === undefined || entry.verb === verb);
      for (const entry of due) {
        held.splice(held.indexOf(entry), 1);
        send(entry);
      }
      return due.length;
    },
    dropAnswer: (verb, times = 1) => drops.add(verb, true, times),
    dropFrame(which) {
      droppedFrame = which;
    },
    answerGap(next) {
      answerGap = next;
    },
    tailState(sid, ctx, state) {
      tailStates.set(`${sid}.${ctx}`, state);
    },
    watermark(sid, ctx, watermark) {
      watermarks.set(`${sid}.${ctx}`, watermark);
    },
    registered(sid, ctx) {
      const prefix = `${sid}.${ctx}.`;
      return [...registrations]
        .filter(([key]) => key.startsWith(prefix))
        .map(([, result]) => result);
    },
    async close() {
      await subscription.drain();
      await serving;
    },
  };
}
