import { type CanonicalScope, tokenAnswerContextId } from "@legion/contracts/envoy-native";
import type { Handovers } from "./handovers";
import type { Ledger } from "./ledger";
import { presenceOf } from "./presence";

const PROGRAM = "program-before";

/** @internal How a session stands when another one names it. `live`: its program runs on. `suspended`: it has had its last heartbeat now.
 * `gone`: its program has stopped without an end. `ended`: its host has ended it. `unknown`: another person stands behind it. */
export type Situation =
  | "live"
  | "suspended"
  | "gone"
  | "ended"
  | "unknown"
  | { readonly heldBy: string };

function listFor(
  ledger: Ledger,
  handovers: Handovers,
  session: string,
  rights: CanonicalScope
): void {
  const list = {
    log_id: ledger.state.log.id,
    list_seq: 1n,
    write: "",
    list_id: `list-${++ledger.state.serial}`,
    topics: [],
    taken_off: new Map<string, readonly string[]>(),
    leaves_out: [],
  };
  const prior = {
    context: tokenAnswerContextId(rights, session),
    scope: rights,
    waiting: new Map<string, number>(),
  };
  if (!ledger.settle(session) || handovers.signIn(session, list, prior) === undefined)
    throw new Error("the log takes no list now");
  ledger.record(session).context = prior.context;
}

export function situate(
  ledger: Ledger,
  handovers: Handovers,
  {
    session,
    situation,
    rights,
  }: { readonly session: string; readonly situation: Situation; readonly rights: CanonicalScope }
): void {
  const now = ledger.clock.now();
  const isStranger = situation === "unknown";
  const isRunning = situation === "live" || situation === "suspended";
  const scope = isStranger ? { ...rights, on_behalf_of: "person:another" } : rights;
  const before = ledger.current(session);
  if (
    before === undefined ||
    isStranger ||
    (isRunning && (before.ended || before.handover !== undefined))
  )
    listFor(ledger, handovers, session, scope);
  const presences = ledger.presences(session);
  presences.clear();
  if (isRunning) {
    const at = situation === "live" ? Number.POSITIVE_INFINITY : now;
    presences.set(PROGRAM, { presence: presenceOf(session, PROGRAM), at });
    return;
  }
  handovers.leave(session);
  const current = ledger.current(session);
  if (situation === "ended" && current !== undefined && current.handover === undefined)
    ledger.write(session, { ...current.list, topics: [] }, current, true);
  if (typeof situation === "object") {
    if (ledger.current(situation.heldBy) === undefined)
      listFor(ledger, handovers, situation.heldBy, scope);
    handovers.name(situation.heldBy, [session]);
    if (!ledger.handOver(session, situation.heldBy))
      throw new Error("the log takes no handover now");
  }
}
