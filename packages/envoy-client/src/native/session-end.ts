import {
  type ContextChangeOutcome,
  type ContextChangeReply,
  isRetryChangeRefusal,
} from "./catchup-client";
import { after, type NativeClock } from "./clock";
import type { RandomId128 } from "./ids";
import type { NativeSession } from "./session";

/**
 * The one operation that ends a native session (`endNativeSession`). The host calls it when the
 * session itself ends, with every context the session holds, and never at a suspension: a
 * context's `close()` suspends it, sends no retirement and leaves the context registered.
 * 1. Each context first stops its background registration, its registration again after a
 *    challenge, its reconnect recovery and every other step it runs (the heartbeat, the presence,
 *    catch-up reads, handing items to its host, role receipts and sends), and keeps only its
 *    connection and its context inbox, which send the retirement and receive its answers. An
 *    answer to a request sent before the end, a tail check's challenge among them, then changes
 *    nothing, and a reconnect recovers nothing.
 * 2. It sends the retirement of every context at once, through catch-up's context operation
 *    (`envoy.catchup.v1.retire.session.<sid>.<ctx>`), each sent before any answer is awaited. Each
 *    retirement is one change under a change id of its own. A retirement refused with a retry word
 *    (`unavailable`) is sent again, under the same request id and change id, after the interval
 *    the refusal names, on the context's injected clock.
 * 3. It reports each context's answers to the caller, every retried one included, each with the
 *    time its request was sent and the time its answer came. A retirement that fails (a refusal
 *    that is no retry, a Services error answer, no answer within R, no responder) is reported so,
 *    and the context stays registered until fan-out's absence retirement retires it. A refusal
 *    `retired` or `unknown` is reported as the retirement's last answer, with no tail check and no
 *    registration again: the end stopped the context's registration again with every other step
 *    (`retireContext`'s rule `report`).
 * 4. Then it closes each context's connection, and each context's `ended` resolves `ended`.
 */

/** One retirement request and what came of it, the times on the context's clock. */
export type RetirementAttempt =
  | {
      readonly type: "answer";
      readonly requestId: RandomId128;
      readonly sentAt: number;
      readonly answeredAt: number;
      readonly reply: ContextChangeReply<"retire">;
    }
  | {
      /** No answer within R, no responder to the request, or the inbox closed first. */
      readonly type: "lost" | "no_responders" | "closed";
      readonly requestId: RandomId128;
      readonly sentAt: number;
      /** When the wait for an answer ended. */
      readonly endedAt: number;
    };

/** What the end did for one context. */
export interface ContextRetirement {
  readonly context: string;
  /** Each request sent and what came of it, in order. Empty for a context that had already
   *  stopped (closed, or failed) when the end began: its connection was gone, so nothing went. */
  readonly attempts: readonly RetirementAttempt[];
  /** Whether the catch-up service holds the context retired: its last answer a result, or a
   *  `retired` refusal. Otherwise it stays registered. */
  readonly retired: boolean;
}

export interface NativeSessionEndReport {
  readonly session: string;
  /** One for each context the end was given, in that order. */
  readonly contexts: readonly ContextRetirement[];
}

/** The key of the method by which a context the library started hands itself to the end
 *  operation. The package's entry does not export it. */
export const NATIVE_CONTEXT_ENDING: unique symbol = Symbol("native context ending");

/** The key of the method by which a context hands its handler over to a change of scope or a
 *  return to the legacy path (`./scope`). The package's entry does not export it. */
export const NATIVE_CONTEXT_HANDOVER: unique symbol = Symbol("native context handover");

/** The key of the method by which a context hands one role mailbox over to a change of scope's
 *  new context (`./scope`). The package's entry does not export it. */
export const NATIVE_ROLE_HANDOVER: unique symbol = Symbol("native role handover");

/** A context the end operation holds: its background steps stopped, its connection and inbox
 *  kept. */
export interface NativeContextEnding {
  readonly context: string;
  readonly clock: NativeClock;
  newRequestId(): RandomId128;
  /** A new change id, one retirement's. */
  newChangeId(): RandomId128;
  /** Sends retirement `requestId` of change `change` and resolves with what became of it. */
  retire(requestId: RandomId128, change: RandomId128): Promise<ContextChangeOutcome<"retire">>;
  /** A retirement refused `retired` or `unknown` while the session runs on in another context:
   *  the tail check, and where it answers a challenge, or is refused `retired` or `unknown`, the
   *  host's report of it and then the registration again with the context's follow set and
   *  `acknowledges` set to its binding. True once the retirement may be sent again. */
  recheck(): Promise<boolean>;
  /** Closes the inbox and the connection, and resolves the context's `ended` as `ended`. */
  close(): Promise<void>;
  /** Closes the inbox and the connection with no retirement, and resolves the context's `ended`
   *  as `closed`: the context stays registered. */
  suspend(): Promise<void>;
}

/** A context as the library's own operations reach it: one `startNativeSession` or a change of
 *  scope made. */
export interface HeldContext extends NativeSession {
  /** Stops every background step now and returns the hold, or undefined for a context that had
   *  already stopped. A context a handover stopped gives its hold once, and its receipt queues
   *  stop then. */
  [NATIVE_CONTEXT_ENDING](): NativeContextEnding | undefined;
  /** Stops handing its host items, waits until the item its host holds is done and its last
   *  position durable, and then stops every background step but the receipt queues of the role
   *  mailboxes it hands over (`NATIVE_ROLE_HANDOVER`). Its hold is then `NATIVE_CONTEXT_ENDING`'s
   *  to take. */
  [NATIVE_CONTEXT_HANDOVER](): Promise<void>;
  /** Hands role mailbox `mailbox` over to a change of scope's new context: undefined when this
   *  context no longer works it, else settles once its handler has handed over and each receipt
   *  it owes for the mailbox is durable or ended. */
  [NATIVE_ROLE_HANDOVER](mailbox: string): Promise<void> | undefined;
}

/** Whether `context` is one the library started. */
function isHeldContext(context: NativeSession): context is HeldContext {
  return (
    NATIVE_CONTEXT_ENDING in context &&
    NATIVE_CONTEXT_HANDOVER in context &&
    NATIVE_ROLE_HANDOVER in context
  );
}

/**
 * `contexts` as `operation` takes them: every one a context the library started, all of one
 * session and each once. It throws a TypeError for any other list, before anything is stopped.
 */
export function sessionContexts(
  contexts: readonly [NativeSession, ...NativeSession[]],
  operation: string
): [HeldContext, ...HeldContext[]] {
  const [first, ...rest] = contexts;
  const seen = new Set<string>();
  const held = (context: NativeSession): HeldContext => {
    if (!isHeldContext(context)) {
      throw new TypeError(`${operation} takes only contexts the native library started`);
    }
    if (context.session !== first.session) {
      throw new TypeError(
        `context ${context.context} is of session ${context.session}, not ${first.session}`
      );
    }
    if (seen.has(context.context)) {
      throw new TypeError(`context ${context.context} is given twice`);
    }
    seen.add(context.context);
    return context;
  };
  return [held(first), ...rest.map(held)];
}

/** The retirement of context `context`, whose end sent nothing: it had stopped already, so its
 *  connection was gone. */
export function notRetired(context: string): ContextRetirement {
  return { context, attempts: [], retired: false };
}

/**
 * What a retirement does with a refusal `retired` or `unknown`. `report`: it is the retirement's
 * last answer, and nothing more is sent (the end of the session, which registers no context again
 * and reports no gap). `recheck`: the context's tail check first, then its challenge's report and
 * the registration again, and the retirement is sent again under its request id and change id (a
 * change of scope's retirement of the context it replaces, while the session runs on).
 */
export type RetirementRefusalRule = "report" | "recheck";

/** Retires one held context on its own connection, one change, sending the same request again
 *  after each retry refusal's interval on the context's clock, and after a refusal `retired` or
 *  `unknown` as `rule` says, and reports every answer. */
export async function retireContext(
  ending: NativeContextEnding,
  rule: RetirementRefusalRule
): Promise<ContextRetirement> {
  const { clock } = ending;
  const requestId = ending.newRequestId();
  const change = ending.newChangeId();
  const attempts: RetirementAttempt[] = [];
  for (;;) {
    const sentAt = clock.now();
    const outcome = await ending.retire(requestId, change);
    if (outcome.type !== "answer") {
      attempts.push({ type: outcome.type, requestId, sentAt, endedAt: clock.now() });
      return { context: ending.context, attempts, retired: false };
    }
    const reply = outcome.value;
    attempts.push({ type: "answer", requestId, sentAt, answeredAt: clock.now(), reply });
    if ("result" in reply) return { context: ending.context, attempts, retired: true };
    if ("serviceError" in reply) return { context: ending.context, attempts, retired: false };
    const { refusal } = reply;
    if (isRetryChangeRefusal(refusal)) {
      await after(clock, refusal.retry_after_ms);
    } else if (
      rule === "report" ||
      (refusal.refused !== "retired" && refusal.refused !== "unknown") ||
      !(await ending.recheck())
    ) {
      return { context: ending.context, attempts, retired: refusal.refused === "retired" };
    }
  }
}

/**
 * Ends the session whose contexts `contexts` are: every context it holds, each one the library
 * started, of one session and each once. It throws a TypeError for any other list, before it
 * stops anything.
 */
export async function endNativeSession(
  contexts: readonly [NativeSession, ...NativeSession[]]
): Promise<NativeSessionEndReport> {
  const [first] = contexts;
  const endings = sessionContexts(contexts, "the end operation").map((context) => ({
    context: context.context,
    ending: context[NATIVE_CONTEXT_ENDING](),
  }));
  // Each retirement is published as its `retire` is called, so every one is out before the first
  // answer is awaited.
  const retirements = await Promise.all(
    endings.map(({ context, ending }) =>
      ending === undefined ? notRetired(context) : retireContext(ending, "report")
    )
  );
  await Promise.all(endings.map(({ ending }) => ending?.close()));
  return { session: first.session, contexts: retirements };
}
