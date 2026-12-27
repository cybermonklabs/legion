import { tokenAnswerContextId } from "@legion/contracts/envoy-native";
import type { ConsumerDelivery } from "../consumer-delivery";
import type { DeliveryRequest } from "../transport";
import { NATIVE_TIMER_MAX_MS, type NativeClock } from "./clock";
import type { NativeHost } from "./host";
import type { RandomId128 } from "./ids";
import {
  type NativeSession,
  type NativeSessionOptions,
  type ScopedContext,
  startScopedContext,
} from "./session";
import {
  type ContextRetirement,
  HANDOVER_HEARTBEATS,
  type HeldContext,
  NATIVE_CONTEXT_ENDING,
  NATIVE_CONTEXT_HANDOVER,
  NATIVE_RECEIPTS_SETTLED,
  NATIVE_ROLE_HANDOVER,
  NATIVE_ROLE_HELD,
  NATIVE_SCOPE_CHANGING,
  notRetired,
  type RetirementProgress,
  retireContext,
  sessionContexts,
} from "./session-end";

/**
 * A session's change of scope, and its return to the legacy path, as the parent design's
 * "Context admission and eligibility" and "Cohorts and rollback" give them.
 *
 * A change of scope moves the session from context O to context N in these steps:
 * 1. Register N: N dials, reads its position (a new context's is empty, and it takes no earlier
 *    context's `source_seq`), subscribes and is registered. Fan-out appends N's registration marker
 *    to N's mailbox, which is N's activation point. O works on until then.
 * 2. Ask the host to claim its roles in N (`NativeHost.claimRoles`), and have every earlier context
 *    that still owes something hand over (`NATIVE_CONTEXT_HANDOVER`): each open host call answered,
 *    and each write and dead letter durable. A message the host answered `wait` is let go: nothing
 *    passes it, and N meets it again.
 * 3. N takes what those contexts left: the gap reports the host had not saved, which N tells before
 *    any mail until each is saved, and the session mail they accepted and had not finished, which
 *    the stream may no longer have. N reads its merged view, every mailbox of the session under its
 *    floors and N's scope, until it reaches its activation point; until then a live copy only
 *    starts a merged read. From there N takes live copies of its own subject by their predecessor
 *    and reads no other mailbox, and it gains no live permission to them.
 *    A role mailbox N holds, from its start options or `holdRole`, waits for no session mail: N
 *    reads and decides nothing of it until each earlier context that worked it settled the
 *    receipts it owes for it, and that holds up no other mailbox. Where N holds the role at a newer
 *    pair, an earlier context sends no more receipts of the role, and each one it owes ends.
 * 4. Retire O on O's connection, once it settled its role receipts and the host answered the claim
 *    call, then close it. Step 3 does not wait for this step, so a retirement that fails, and is
 *    sent again after each retry refusal's interval, blocks nothing. A retirement refused `retired`
 *    or `unknown` takes O's tail check first; where it answers a challenge, the host reports O's
 *    gap, O is registered again with its follow set and `acknowledges`, and the retirement is sent
 *    again under its change id (`retireContext`'s rule `recheck`). A session end before then
 *    retires O with every other context, as `endNativeSession` does, and this step sends nothing.
 *
 * A write, a dead letter, a receipt and the claim call hold a change up for at most
 * HANDOVER_HEARTBEATS heartbeats from its start, and an ended connection's for none: past that each
 * counts as not made, and may still land. That repeats at most a finished message, which the host
 * or the library's refusal answers again. An open call waits for the host alone, with no bound.
 *
 * A session can change again before a change ended. The later change takes over every context
 * before it, one between them that never registered among them, and an earlier change whose new
 * context took no mail yet rejects. A change back to the access of an earlier context is that
 * context again, since the access names it: the earlier run hands over before the later one reads
 * its position, which so has one writer, and is not retired; a retirement of it already sent is sent
 * again by the later run, before it registers. An earlier change to that context that is still
 * starting it ends there, and rejects.
 *
 * A return to the legacy path stops native delivery: each context hands over as in step 2, with
 * nothing taken over from it, and its connection closes with no retirement. The legacy relay then
 * registers with the resume of its own delivery alone: the library hands it no native position (no
 * `source_seq`, no mailbox sequence) as a skip hint, and filters no retained legacy mail by one,
 * since the move tool and the listener choose the retained-start replay, which may repeat mail the
 * native path handled and loses none.
 */

/** A change of scope under way: the new context, and the old one's retirement. */
export interface NativeScopeChange {
  /** N, reading its merged view up to its activation point. */
  readonly context: NativeSession;
  /** The retirement of the context the change was from, on its own connection (step 4), with every
   *  answer it got; that context is closed once it settles. A retirement that failed leaves it
   *  registered, and one the session's return to its access dropped sent nothing more. */
  readonly retirement: Promise<ContextRetirement>;
}

/** One run of a context of the session, until it is closed and its mail taken over. */
interface Run {
  readonly context: HeldContext;
  /** The place of the change that started it among the session's, 0 for the first context. */
  readonly place: number;
  readonly retirement: RetirementProgress;
  /** Its registration was admitted. */
  registered: boolean;
  /** A later context took over its session mail. */
  taken: boolean;
  closed: boolean;
  /** Resolves once a later context registered. */
  readonly replaced: ReturnType<typeof Promise.withResolvers<void>>;
  /** Its end (step 4), once a later context registered. */
  end?: Promise<ContextRetirement>;
}

/** A change whose new context is not registered yet. */
interface PendingChange {
  readonly place: number;
  readonly ctx: string;
  readonly registered: ReturnType<typeof Promise.withResolvers<boolean>>;
  /** A later change starts `ctx` over: this one's start, where it is still under way, ends, since a
   *  position record has one writer. A context that is one of the line's runs hands over instead. */
  readonly startOver: () => Promise<void>;
  /** The change id of a retirement of `ctx` that got no final answer, which this change sends
   *  again. */
  retirement?: RandomId128;
}

/** The contexts of one session, from the first one a change replaced on. */
interface Line {
  /** Each run not yet closed and taken over, oldest first. */
  runs: Run[];
  /** The last run whose registration was admitted. */
  last: Run;
  places: number;
  pending: PendingChange[];
  /** The host's answer to the last claim call, or its bound. */
  claimed: Promise<void>;
  /** The change id of each retirement that was sent and got no final answer, by its context. */
  readonly unanswered: Map<string, RandomId128>;
}

const lines = new WeakMap<NativeSession, Line>();

function newRun(context: HeldContext, place: number): Run {
  return {
    context,
    place,
    retirement: { dropped: false },
    registered: false,
    taken: false,
    closed: false,
    replaced: Promise.withResolvers<void>(),
  };
}

function lineOf(context: HeldContext): Line {
  const known = lines.get(context);
  if (known !== undefined) return known;
  const first = newRun(context, 0);
  first.registered = true;
  const line: Line = {
    runs: [first],
    last: first,
    places: 0,
    pending: [],
    claimed: Promise.resolve(),
    unanswered: new Map(),
  };
  lines.set(context, line);
  return line;
}

/** Drops each run of `line` that is closed and whose mail a later context took. */
function dropEnded(line: Line): void {
  line.runs = line.runs.filter((run) => !run.closed || !run.taken);
}

/** The bound of a change, `ms` of `clock` from now. */
function armLimit(clock: NativeClock, ms: number) {
  const { promise, resolve } = Promise.withResolvers<void>();
  return { passed: promise, cancel: clock.setTimer(Math.min(ms, NATIVE_TIMER_MAX_MS), resolve) };
}

/** The handover of role mailbox `mailbox` by every run of `line` before place `place`: undefined
 *  when none of them works it. */
function roleHandOver(line: Line, place: number, mailbox: string): Promise<void> | undefined {
  const handovers = line.runs
    .filter((run) => run.place < place)
    .flatMap((run) => run.context[NATIVE_ROLE_HANDOVER](mailbox) ?? []);
  return handovers.length === 0 ? undefined : Promise.all(handovers).then(() => {});
}

/** The host's answer to the claim call for `context`, a failure counted as one. */
async function claimRoles(host: NativeHost, context: NativeSession): Promise<void> {
  try {
    await host.claimRoles(context);
  } catch {
    // The host claims the roles once it holds the change's result.
  }
}

/**
 * Ends `run`, which a later context replaced: its handover, its role receipts and the host's claims
 * within `limit`, and then its retirement and its close (step 4). A run whose context the session
 * went back to closes with no retirement, or with nothing more sent of one: where that change then
 * fails, the context stays registered until fan-out's absence retirement.
 */
async function endRun(line: Line, run: Run, limit: Promise<void>): Promise<ContextRetirement> {
  const { context, retirement } = run;
  await context[NATIVE_CONTEXT_HANDOVER](limit);
  await context[NATIVE_RECEIPTS_SETTLED]();
  for (let claimed: Promise<void> | undefined; claimed !== line.claimed; ) {
    claimed = line.claimed;
    await claimed;
  }
  const ending = context[NATIVE_CONTEXT_ENDING]();
  let report = notRetired(context.context);
  if (ending !== undefined) {
    report = await retireContext(ending, run.registered ? "recheck" : "report", retirement);
    await (retirement.dropped ? ending.suspend() : ending.close());
  }
  if (retirement.unanswered !== undefined && !retirement.dropped) {
    line.unanswered.set(context.context, retirement.unanswered);
  }
  run.closed = true;
  dropEnded(line);
  return report;
}

/**
 * Moves the session of `from` to the context `to` names, in the steps above. It resolves once N
 * reads (step 3) and O's retirement is under way. It throws a TypeError, before anything is
 * started, when `from` is no context the library started, `to` names another session, or `to`'s
 * token answer gives the context the session already is in; it rejects, leaving `from` as it was,
 * when N's start or its registration fails; and it rejects when a later change of the session
 * registered its context before N took the session's mail.
 */
export async function changeNativeScope(
  from: NativeSession,
  to: NativeSessionOptions
): Promise<NativeScopeChange> {
  const [old] = sessionContexts([from], "a change of scope");
  if (to.session !== old.session) {
    throw new TypeError(`the new context is of session ${to.session}, not ${old.session}`);
  }
  const ctx = tokenAnswerContextId(to.tokenAnswer, to.session);
  const line = lineOf(old);
  if (ctx === line.last.context.context && line.pending.length === 0) {
    throw new TypeError(`the new scope gives context ${ctx}, the one it would replace`);
  }
  line.places += 1;
  let starting: HeldContext | undefined;
  let startedOver = false;
  const change: PendingChange = {
    place: line.places,
    ctx,
    registered: Promise.withResolvers<boolean>(),
    startOver: async () => {
      startedOver = true;
      await starting?.close();
    },
  };
  const { place } = change;
  const earlierStarts = line.pending.filter((each) => each.ctx === ctx);
  line.pending.push(change);
  const limit = armLimit(to.clock, HANDOVER_HEARTBEATS * to.periods.heartbeatMs);
  const settle = (registered: boolean) => {
    line.pending = line.pending.filter((each) => each !== change);
    change.registered.resolve(registered);
  };
  const replaced = () =>
    new Error(`the change of session ${to.session} to context ${ctx} was replaced by a later one`);

  const before = [...line.runs];
  for (const each of before) each.context[NATIVE_SCOPE_CHANGING](true);
  let same: Run[] = [];
  let run: Run | undefined;
  let started: ScopedContext;
  let retirement: RandomId128 | undefined;
  try {
    for (const earlier of earlierStarts) await earlier.startOver();
    same = line.runs.filter((each) => each.place < place && each.context.context === ctx);
    for (const earlier of same) {
      earlier.retirement.dropped = true;
      await earlier.context[NATIVE_CONTEXT_HANDOVER](limit.passed);
    }
    retirement =
      same.find((earlier) => earlier.retirement.unanswered !== undefined)?.retirement.unanswered ??
      earlierStarts.find((earlier) => earlier.retirement !== undefined)?.retirement ??
      line.unanswered.get(ctx);
    change.retirement = retirement;
    if (startedOver) throw replaced();
    started = startScopedContext(to, {
      roleHandOver: (mailbox) => roleHandOver(line, place, mailbox),
      roleHeld: (role, pair) => {
        for (const each of line.runs) {
          if (each.place < place) each.context[NATIVE_ROLE_HELD](role, pair);
        }
      },
      ...(retirement === undefined ? {} : { retirement }),
    });
    starting = started.context;
    await started.ready;
    if (startedOver) throw replaced();
    starting = undefined;
    run = newRun(started.context, place);
    lines.set(started.context, line);
    line.runs.push(run);
    if (line.last.place > place) throw replaced();
    await started.registered;
  } catch (error) {
    settle(false);
    // The later change took the retirement over (`change.retirement`), and may have settled it.
    if (retirement !== undefined && !startedOver) line.unanswered.set(ctx, retirement);
    for (const each of before) each.context[NATIVE_SCOPE_CHANGING](false);
    void Promise.allSettled(
      same.map((earlier) =>
        earlier.context[NATIVE_CONTEXT_HANDOVER](limit.passed).then(() =>
          earlier.context[NATIVE_RECEIPTS_SETTLED]()
        )
      )
    ).then(limit.cancel);
    if (run?.end !== undefined) throw replaced();
    if (run !== undefined) {
      line.runs = line.runs.filter((each) => each !== run);
      // A run that handed over to a later return stopped there, and closes by its hold alone.
      const ending = run.context[NATIVE_CONTEXT_ENDING]();
      await (ending === undefined ? run.context.close() : ending.suspend());
    }
    if (startedOver) throw replaced();
    throw error;
  }
  const current = run;
  if (current.end === undefined) {
    current.registered = true;
    line.last = current;
    line.unanswered.delete(ctx);
    change.retirement = undefined;
    line.claimed = Promise.race([claimRoles(to.host, current.context), limit.passed]);
  }
  settle(true);
  const earlier = line.runs.filter((each) => each.place < place);
  for (const each of earlier) {
    each.end ??= endRun(line, each, limit.passed);
    each.replaced.resolve();
  }
  void Promise.allSettled([line.claimed, ...earlier.map((each) => each.end)]).then(limit.cancel);

  const untaken = earlier.filter((each) => !each.taken);
  const left = await Promise.race([
    Promise.all(untaken.map((each) => each.context[NATIVE_CONTEXT_HANDOVER](limit.passed))),
    current.replaced.promise.then(() => []),
  ]);
  // A later change that registers takes the mail itself, and one that fails leaves it to this one.
  while (current.end === undefined) {
    const later = line.pending.find((each) => each.place > place);
    if (later === undefined) break;
    await later.registered.promise;
  }
  if (current.end !== undefined) throw replaced();
  for (const each of untaken) each.taken = true;
  dropEnded(line);
  started.takeOver(left);
  return {
    context: current.context,
    retirement:
      earlier.find((each) => each.context === old)?.end ?? Promise.resolve(notRetired(old.context)),
  };
}

/**
 * Returns the session whose native contexts `contexts` are to the legacy path: each hands over and
 * its connection closes with no retirement, and then the legacy relay's registration request is
 * built from `legacy`, the session's relay delivery, alone. It throws a TypeError for a list
 * `endNativeSession` would refuse.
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
