import {
  CATCHUP_RETRY_REFUSALS,
  CATCHUP_VERB_TYPES,
  type CatchupRefusal,
  type CatchupRegisterResult,
  type CatchupWireTypes,
  decodeCatchup,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextPartAnswer,
  decodeEnvoyContextRefusal,
  type EnvoyContextChallenge,
  type EnvoyContextCommitAnswer,
  type EnvoyContextPartAnswer,
  type EnvoyContextRefusal,
  encodeCatchup,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import type { Msg } from "@nats-io/nats-core";
import type { NativePeriods } from "./clock";
import { ContextChange } from "./context-change";
import { type RandomBytes, type RandomId128, randomId128 } from "./ids";
import type { ContextInbox, InboxOutcome, InboxRead } from "./inbox";
import { wireText } from "./wire-text";

/**
 * The catch-up service's session verbs as one context sends them: each request a NATS service
 * request on `sessionServiceSubject(verb, sid, ctx)`, its body written by the contracts'
 * `encodeCatchup`, on the context inbox (`ContextInbox`).
 *
 * A tail check, a catch-up read, an inherited read, a dead letter, a reservation and a settle are
 * answered in catch-up's envelope, which `decodeCatchup` reads: taken only when it decodes as that
 * verb's answer type and names the request's id. A tail check over a context whose head holds no
 * registration is answered with the native challenge answer in place of a result.
 *
 * A context change (a registration, a follow, an unfollow or a retirement) goes as its requests
 * (`ContextChange`): the whole change in one request, or part requests and its manifest last, each
 * on the change's subject. Each is answered bare and names no request id: a part request's answer
 * is the native context part answer, a registration's result is `CatchupRegisterResult` or the
 * native challenge answer, every other change's is the native context commit answer, and a refused
 * change's answer is the native context refusal, each read by its declarer's codec. A refusal, a
 * part answer, a challenge and a commit answer are taken only when they name the request's change;
 * a registration's result is taken whatever change its commit answer names, since an equal
 * registration that writes no record is answered under the registration in force's own change id,
 * and the answer comes on the request's own reply subject. A change catch-up will not read
 * (`bad_request`, `private_subject`, `restricted_lane`) is a NATS Services error answer, code 400,
 * whose description is the word.
 *
 * An answer taken is the request's one result; anything else on its reply subject is dropped and
 * counted. The answer of every verb comes through the session export, whose response threshold R
 * keeps its reply subject open, so a request waits R (`NativePeriods.catchupAnswerWaitMs`) on the
 * injected clock before its answer counts as lost, unless its caller gives a shorter wait of its
 * own (a send's reservation, which answers its caller sooner).
 */

/** The verbs answered in catch-up's envelope that the session sends in this library. */
export type CatchupClientVerb =
  | "tail"
  | "catchup"
  | "inherited"
  | "deadletter"
  | "reserve"
  | "settle";

/** The verbs of a context change, each answered bare. */
export type ContextChangeVerb = "register" | "follow" | "unfollow" | "retire";

/** The headers of a NATS Services error answer, which nats.go's micro package writes. */
const SERVICE_ERROR_HEADER = "Nats-Service-Error";
const SERVICE_ERROR_CODE_HEADER = "Nats-Service-Error-Code";
/** The code catch-up answers a context change it will not read with. */
const CONTEXT_SERVICE_ERROR_CODE = "400";

type RequestType<V extends CatchupClientVerb | ContextChangeVerb> =
  CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[V][0]];
type AnswerType<V extends CatchupClientVerb> = CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[V][1]];
type ResultOf<A> = A extends { readonly result: infer R } ? R : never;

/** A request body without its request id, which the client writes; one per form of a union. */
export type CatchupRequestBody<V extends CatchupClientVerb | ContextChangeVerb> =
  RequestType<V> extends infer T ? (T extends unknown ? Omit<T, "request_id"> : never) : never;

/** The result of a verb's answer. */
export type CatchupResult<V extends CatchupClientVerb> = ResultOf<AnswerType<V>>;

/** A verb's answer: its result, or its refusal, and for a tail check the challenge answer in
 *  place of a result. */
export type CatchupReply<V extends CatchupClientVerb> =
  | { readonly result: CatchupResult<V> }
  | { readonly refusal: CatchupRefusal }
  | (V extends "tail" ? { readonly challenge: EnvoyContextChallenge } : never);

/** What became of one request. */
export type CatchupOutcome<V extends CatchupClientVerb> = InboxOutcome<CatchupReply<V>>;

/** The result of a context change: a registration's, or the commit answer of the others. */
export type ContextChangeResult<V extends ContextChangeVerb> = V extends "register"
  ? CatchupRegisterResult
  : EnvoyContextCommitAnswer;

/** A refused context change: its refusal, or the word of a Services error answer. */
export type ContextChangeRefusal =
  | { readonly refusal: EnvoyContextRefusal }
  | { readonly serviceError: string };

/** A context change's answer: its result, why it was refused, or for a registration the challenge
 *  that withholds it. */
export type ContextChangeReply<V extends ContextChangeVerb> =
  | { readonly result: ContextChangeResult<V> }
  | ContextChangeRefusal
  | (V extends "register" ? { readonly challenge: EnvoyContextChallenge } : never);

/** What became of one context change request. */
export type ContextChangeOutcome<V extends ContextChangeVerb> = InboxOutcome<ContextChangeReply<V>>;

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

/** Whether a context change refused `refusal` is sent again after its `retry_after_ms`: the
 *  words of CATCHUP_RETRY_REFUSALS, which the context operation's refusal shares. */
export function isRetryChangeRefusal(refusal: EnvoyContextRefusal): boolean {
  return (CATCHUP_RETRY_REFUSALS as readonly string[]).includes(refusal.refused);
}

/** The word a context change was refused with: its refusal's, or its Services error's. */
export function changeRefusalWord(refusal: ContextChangeRefusal): string {
  return "refusal" in refusal ? refusal.refusal.refused : refusal.serviceError;
}

/** A context change's answer in its body: its result, its refusal, a registration's challenge, or
 *  a part request's answer, that catch-up stored the request's items. */
type ChangeBodyAnswer<V extends ContextChangeVerb> =
  | { readonly result: ContextChangeResult<V> }
  | { readonly refusal: EnvoyContextRefusal }
  | { readonly challenge: EnvoyContextChallenge }
  | { readonly stored: EnvoyContextPartAnswer };

function decoded<T>(decode: () => T): T | undefined {
  try {
    return decode();
  } catch {
    return undefined;
  }
}

/** The bare answer `text` is to a request of a change of `verb` that stores `items` items (0 for
 *  a commit), or undefined for any other text. */
function decodeChangeAnswer<V extends ContextChangeVerb>(
  verb: V,
  items: number,
  text: string
): ChangeBodyAnswer<V> | undefined {
  const refusal = decoded(() => decodeEnvoyContextRefusal(text));
  if (refusal !== undefined) return { refusal };
  if (items > 0) {
    const part = decoded(() => decodeEnvoyContextPartAnswer(text));
    return part === undefined || part.stored !== items ? undefined : { stored: part };
  }
  if (verb === "register") {
    const challenge = decoded(() => decodeEnvoyContextChallenge(text));
    if (challenge !== undefined) return { challenge };
  }
  const result = decoded(() =>
    verb === "register"
      ? decodeCatchup("CatchupRegisterResult", text)
      : decodeEnvoyContextCommitAnswer(text)
  );
  return result === undefined ? undefined : { result: result as ContextChangeResult<V> };
}

/** Whether a decoded answer answers change `change`: a registration's result whatever change its
 *  commit answer names, and every other answer only when it names `change`. */
function answers(answer: ChangeBodyAnswer<ContextChangeVerb>, change: string): boolean {
  if ("refusal" in answer) return answer.refusal.change === change;
  if ("stored" in answer) return answer.stored.change === change;
  if ("challenge" in answer) return answer.challenge.change === change;
  const { result } = answer;
  return "commit" in result || result.change === change;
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

  /** Change `body.change` of `verb`, whose attempts `change` sends. */
  stageChange<V extends ContextChangeVerb>(
    verb: V,
    body: CatchupRequestBody<V> & { readonly change: string }
  ): ContextChange<V> {
    return new ContextChange(this.session, verb, body);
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
    const read = (message: Msg): InboxRead<CatchupReply<V>> => {
      let answer: {
        readonly request_id: string;
        readonly result?: unknown;
        readonly refusal?: CatchupRefusal;
        readonly challenge?: EnvoyContextChallenge;
      };
      try {
        answer = decodeCatchup(answerType, wireText(message.data));
      } catch {
        return { drop: "undecodable_answer" };
      }
      if (answer.request_id !== requestId) return { drop: "wrong_request_id" };
      if (answer.refusal !== undefined) return { value: { refusal: answer.refusal } };
      if (answer.challenge !== undefined) {
        return { value: { challenge: answer.challenge } as CatchupReply<V> };
      }
      return { value: { result: answer.result as CatchupResult<V> } };
    };
    return this.inbox.request(
      sessionServiceSubject(verb, this.session, this.context),
      text,
      waitMs,
      read
    );
  }

  /**
   * Sends `staged` as attempt `requestId` and resolves with what became of it, as `send` does:
   * each request of the change in turn, the next once catch-up answered that it stored the one
   * before, and all of them again from the first after a refusal that names a text or part catch-up
   * does not hold, each request on a reply subject of its own and waiting `waitMs` for its answer.
   * A commit answer, any other refusal or a Services error answer ends the attempt; a lost answer,
   * no responder or the inbox's close ends it with the change at the request whose answer it
   * lacks, which the next attempt sends again. The first request is published before this
   * returns. The change id stands where a request id stands for `send`: an answer that names
   * another change is dropped as naming another request, but a registration's result.
   */
  async change<V extends ContextChangeVerb>(
    staged: ContextChange<V>,
    requestId: RandomId128,
    waitMs: number = this.periods.catchupAnswerWaitMs
  ): Promise<ContextChangeOutcome<V>> {
    const subject = sessionServiceSubject(staged.verb, this.session, this.context);
    for (;;) {
      const { body, items } = staged.request(requestId);
      const read = (message: Msg): InboxRead<ChangeBodyAnswer<V> | ContextChangeRefusal> => {
        const code = message.headers?.get(SERVICE_ERROR_CODE_HEADER) ?? "";
        if (code !== "") {
          const description = message.headers?.get(SERVICE_ERROR_HEADER) ?? "";
          return code === CONTEXT_SERVICE_ERROR_CODE && description !== ""
            ? { value: { serviceError: description } }
            : { drop: "undecodable_answer" };
        }
        const text = decoded(() => wireText(message.data));
        const answer =
          text === undefined ? undefined : decodeChangeAnswer(staged.verb, items, text);
        if (answer === undefined) return { drop: "undecodable_answer" };
        if (!answers(answer, staged.change)) return { drop: "wrong_request_id" };
        return { value: answer as ChangeBodyAnswer<V> };
      };
      const outcome = await this.inbox.request(subject, body, waitMs, read);
      if (outcome.type !== "answer") return outcome;
      const answer = outcome.value;
      if ("stored" in answer) {
        staged.stored();
        continue;
      }
      if ("refusal" in answer && staged.restores(answer.refusal.refused)) {
        staged.again();
        continue;
      }
      // A challenge decodes only for a registration (`decodeChangeAnswer`).
      return { type: "answer", value: answer as ContextChangeReply<V> };
    }
  }
}
