import { tokenAnswerContextId } from "@legion/contracts/envoy-native";
import type { ConsumerDelivery } from "../consumer-delivery";
import type { DeliveryRequest } from "../transport";
import { type NativeSession, type NativeSessionOptions, startScopedContext } from "./session";
import {
  type ContextRetirement,
  NATIVE_CONTEXT_ENDING,
  NATIVE_CONTEXT_HANDOVER,
  NATIVE_ROLE_HANDOVER,
  notRetired,
  retireContext,
  sessionContexts,
} from "./session-end";

/**
 * A session's change of scope, and its return to the legacy path, as the parent design's
 * "Context admission and eligibility" and "Cohorts and rollback" give them.
 *
 * A change of scope moves the session from context O to context N in four steps:
 * 1. Register N: N dials, reads its position (a new context's is empty, and it takes no earlier
 *    context's `source_seq`), subscribes and is registered. Fan-out appends N's registration marker
 *    to N's mailbox, which is N's activation point.
 * 2. Stop O's handler and wait until O's last receipt is durable.
 * 3. N reads its merged view, every mailbox of the session under its floors and N's scope, until
 *    it reaches its activation point; until then a live copy only starts a merged read, and N
 *    handles no copy outside one. From there N takes live copies of its own subject by their
 *    predecessor and reads no other mailbox, and it gains no live permission to them.
 *    A role mailbox N holds, from its start options or `holdRole`, while O still holds it, N holds
 *    at once but reads and decides nothing of until O hands it over: O's receipt queue of that
 *    mailbox runs on past step 2 until each receipt O owes for it is durable or ended. Only that
 *    mailbox waits; N's session mailbox and its other role mailboxes go on.
 * 4. Retire O on O's connection, once O has handed over each role mailbox N holds, then close it.
 *    Step 3 does not wait for this step, so a retirement that fails, and is sent again after each
 *    retry refusal's interval, blocks nothing. A retirement refused `retired` or `unknown` takes
 *    O's tail check first; where it answers a challenge, the host reports O's gap, O is
 *    registered again with its follow set and `acknowledges`, and the retirement is sent again
 *    under its change id (`retireContext`'s rule `recheck`). A session end before then retires O
 *    with every other context, as `endNativeSession` does, and this step sends nothing.
 *
 * A return to the legacy path stops native delivery: each context's handler stops and its last
 * receipt is durable, and its connection closes with no retirement. The legacy relay then
 * registers with the resume of its own delivery alone: the library hands it no native position
 * (no `source_seq`, no mailbox sequence) as a skip hint, and filters no retained legacy mail by
 * one, since the move tool and the listener choose the retained-start replay, which may repeat
 * mail the native path handled and loses none.
 */

/** A change of scope under way: the new context, and the old one's retirement. */
export interface NativeScopeChange {
  /** N, reading its merged view up to its activation point. */
  readonly context: NativeSession;
  /** O's retirement on O's connection (step 4), with every answer it got; O is closed once it
   *  settles. A retirement that failed leaves O registered. */
  readonly retirement: Promise<ContextRetirement>;
}

/**
 * Moves the session of `from` to the context `to` names, in the four steps above. It resolves once
 * N reads (step 3) and O's retirement is under way. It throws a TypeError, before anything is
 * started, when `from` is no context the library started, `to` names another session, or `to`'s
 * token answer gives the context `from` already is; and it rejects, leaving `from` as it was,
 * when N's start or its registration fails.
 */
export async function changeNativeScope(
  from: NativeSession,
  to: NativeSessionOptions
): Promise<NativeScopeChange> {
  const [old] = sessionContexts([from], "a change of scope");
  if (to.session !== old.session) {
    throw new TypeError(`the new context is of session ${to.session}, not ${old.session}`);
  }
  if (tokenAnswerContextId(to.tokenAnswer, to.session) === old.context) {
    throw new TypeError(`the new scope gives context ${old.context}, the one it would replace`);
  }
  const handOver = Promise.withResolvers<void>();
  const roleHandovers: Promise<void>[] = [];
  const started = await startScopedContext(to, {
    handOver: handOver.promise,
    roleHandOver: (mailbox) => {
      const handover = old[NATIVE_ROLE_HANDOVER](mailbox);
      if (handover !== undefined) roleHandovers.push(handover);
      return handover;
    },
  });
  try {
    await started.registered;
  } catch (error) {
    await started.context.close();
    throw error;
  }
  await old[NATIVE_CONTEXT_HANDOVER]();
  handOver.resolve();
  // O's handover took every role handover it will give: a later hold of N finds O stopped.
  const retirement = Promise.all(roleHandovers).then(() => {
    const ending = old[NATIVE_CONTEXT_ENDING]();
    if (ending === undefined) return notRetired(old.context);
    return retireContext(ending, "recheck").then(async (retired) => {
      await ending.close();
      return retired;
    });
  });
  return { context: started.context, retirement };
}

/**
 * Returns the session whose native contexts `contexts` are to the legacy path: each stops its
 * handler, its last receipt becomes durable and its connection closes with no retirement, and
 * then the legacy relay's registration request is built from `legacy`, the session's relay
 * delivery, alone. It throws a TypeError for a list `endNativeSession` would refuse.
 */
export async function returnToLegacy(
  contexts: readonly [NativeSession, ...NativeSession[]],
  legacy: ConsumerDelivery
): Promise<DeliveryRequest> {
  const held = sessionContexts(contexts, "a return to the legacy path");
  await Promise.all(held.map((context) => context[NATIVE_CONTEXT_HANDOVER]()));
  await Promise.all(held.map((context) => context[NATIVE_CONTEXT_ENDING]()?.suspend()));
  return legacy.registration();
}
