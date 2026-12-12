import {
  CATCHUP_RETRY_REFUSALS,
  CATCHUP_VERB_TYPES,
  type CatchupRefusal,
  type CatchupWireTypes,
  decodeCatchup,
  encodeCatchup,
  sessionServiceSubject,
} from "@legion/contracts";
import type { NativePeriods } from "./clock";
import { type RandomBytes, type RandomId128, randomId128 } from "./ids";
import type { ContextInbox, InboxOutcome, InboxRead } from "./inbox";
import { wireText } from "./wire-text";

/**
 * The catch-up service's session verbs as one context sends them: each request a NATS service
 * request on `sessionServiceSubject(verb, sid, ctx)`, its body written by the contracts'
 * `encodeCatchup` and its answer read by `decodeCatchup`, on the context inbox (`ContextInbox`).
 * An answer is taken only when it decodes as that verb's answer type and names the request's id;
 * it is the request's one result, and anything else on its reply subject is dropped and counted.
 *
 * The answer of every verb comes through the session export, whose response threshold R keeps its
 * reply subject open, so a request waits R (`NativePeriods.catchupAnswerWaitMs`) on the injected
 * clock before its answer counts as lost, unless its caller gives a shorter wait of its own (a
 * send's reservation, which answers its caller sooner).
 */

/** The verbs the session sends in this library. */
export type CatchupClientVerb =
  | "tail"
  | "catchup"
  | "register"
  | "follow"
  | "unfollow"
  | "retire"
  | "deadletter"
  | "reserve"
  | "settle";

type RequestType<V extends CatchupClientVerb> = CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[V][0]];
type AnswerType<V extends CatchupClientVerb> = CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[V][1]];
type ResultOf<A> = A extends { readonly result: infer R } ? R : never;

/** A request body without its request id, which the client writes; one per form of a union. */
export type CatchupRequestBody<V extends CatchupClientVerb> =
  RequestType<V> extends infer T ? (T extends unknown ? Omit<T, "request_id"> : never) : never;

/** The result of a verb's answer. */
export type CatchupResult<V extends CatchupClientVerb> = ResultOf<AnswerType<V>>;

/** A verb's answer: its result, or its refusal. */
export type CatchupReply<V extends CatchupClientVerb> =
  | { readonly result: CatchupResult<V> }
  | { readonly refusal: CatchupRefusal };

/** What became of one request. */
export type CatchupOutcome<V extends CatchupClientVerb> = InboxOutcome<CatchupReply<V>>;

/** Whether `refusal` is one the same request is sent again after: a retry refusal
 *  (CATCHUP_RETRY_REFUSALS) with the interval it carries. */
export function isRetryRefusal(
  refusal: CatchupRefusal
): refusal is CatchupRefusal & { readonly retry_after_ms: number } {
  return (
    (CATCHUP_RETRY_REFUSALS as readonly string[]).includes(refusal.code) &&
    refusal.retry_after_ms !== undefined
  );
}

export interface CatchupClientOptions {
  readonly inbox: ContextInbox;
  readonly session: string;
  readonly context: string;
  readonly periods: NativePeriods;
  readonly random: RandomBytes;
}

export class CatchupClient {
  private readonly inbox: ContextInbox;
  private readonly session: string;
  private readonly context: string;
  private readonly periods: NativePeriods;
  private readonly random: RandomBytes;

  constructor(options: CatchupClientOptions) {
    this.inbox = options.inbox;
    this.session = options.session;
    this.context = options.context;
    this.periods = options.periods;
    this.random = options.random;
  }

  /** A new request id: 128 random bits, one attempt's. */
  newRequestId(): RandomId128 {
    return randomId128(this.random);
  }

  /** A new change id: 128 random bits, one change's (a registration, a follow, an unfollow or a
   *  retirement), which every retry of that change sends again, a retry after a lost answer
   *  included. */
  newChangeId(): RandomId128 {
    return randomId128(this.random);
  }

  /**
   * Sends `body` as request `requestId` of `verb` and resolves with what became of it once its
   * answer comes or `waitMs` of the injected clock pass, R unless given. The publish is made
   * before this returns, so a caller that must record the attempt first (the frame-acceptance
   * machine's `catchupSent`) does so before the call.
   */
  send<V extends CatchupClientVerb>(
    verb: V,
    requestId: RandomId128,
    body: CatchupRequestBody<V>,
    waitMs: number = this.periods.catchupAnswerWaitMs
  ): Promise<CatchupOutcome<V>> {
    const [requestType, answerType] = CATCHUP_VERB_TYPES[verb];
    const text = encodeCatchup(requestType, { ...body, request_id: requestId } as never);
    const read = (message: { readonly data: Uint8Array }): InboxRead<CatchupReply<V>> => {
      let answer: {
        readonly request_id: string;
        readonly result?: unknown;
        readonly refusal?: CatchupRefusal;
      };
      try {
        answer = decodeCatchup(answerType, wireText(message.data));
      } catch {
        return { drop: "undecodable_answer" };
      }
      if (answer.request_id !== requestId) return { drop: "wrong_request_id" };
      return {
        value:
          answer.refusal === undefined
            ? { result: answer.result as CatchupResult<V> }
            : { refusal: answer.refusal },
      };
    };
    return this.inbox.request(
      sessionServiceSubject(verb, this.session, this.context),
      text,
      waitMs,
      read
    );
  }
}
