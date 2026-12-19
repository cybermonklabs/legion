import type { ClaimHolderLiveness, ClaimHolding } from "@legion/contracts";
import { claimHolds, claimTakeableNow } from "@legion/contracts/claim-holds";

import type { IssueClaim } from "../../api/types";
import type { AgentRegistry } from "../refs/agent-registry";

/**
 * What the registry says about a claim's holder, as `claimHolds` judges it. The registry lists
 * the unresponsive sessions beside the live ones and marks each row's state, so membership is
 * no longer the whole answer: a holder that has missed its heartbeats without ending still
 * holds the issue (`unresponsive`), and only a session the latest successful read does not list
 * at all has lapsed, which is exactly when the server lets any agent take the issue. A human's
 * claim never lapses - there is no session to end, and only a human releases or forces it.
 *
 * The current test is the whole point. A chip paints the stamped title before the registry
 * answers, so "the registry has not arrived" and "the holder is gone" look identical to a bare
 * lookup; the registry's `unknown` state (no successful read yet, or the latest read failed) is
 * never lapsed, or every claim on the page would read free for a moment, and free for good
 * whenever the listener is unreachable or refilling. So `claimHolds` gets the registry's titles
 * only once a read has landed and the latest one succeeded.
 */
export function claimHolding(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "state" | "titles">
): ClaimHolding {
  const state = registry.state(claim.actor.id);
  return claimHolds(claim, state === "unknown" ? undefined : registry.titles, {
    holder_state:
      state === "unresponsive" ? "unresponsive" : state === "not-running" ? "gone" : null,
  });
}

/**
 * The same judgement made against an issue read: the read's own verdict on the holder where it
 * gave one, and the live registry otherwise. One function, so the chip on the issue and the
 * bar's offer of that issue's agent never disagree about who is on it.
 */
export function claimHoldingFromRead(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "state" | "titles">,
  liveness: ClaimHolderLiveness | undefined
): ClaimHolding {
  return liveness?.holder_state == null
    ? claimHolding(claim, registry)
    : claimHolds(claim, registry.titles, liveness);
}
/**
 * Whether another agent may take this claim now, the question the Unclaimed filter asks and the
 * chip's tone answers. It is the server's own rule (`claimBlockedBy` in
 * `internal/dispatch/api/issue_claim.go`): a holder the latest successful read does not list has
 * gone, so the claim is free; one that has only missed its heartbeats keeps the issue until
 * `claimTakeableAt` - its last registration plus the shared grace - which the server refuses a
 * take until, and grants one after, the strict comparison `claimTakeableNow` makes for both
 * callers of this rule. An unresponsive holder whose last registration nothing dates keeps the
 * claim, because the server refuses that take too.
 *
 * Takeable is not gone. Such a holder still reads "unresponsive" on the chip, still holds its
 * roles, and is still delivered to; this says only that a second agent asking for the issue now
 * would be given it, so the filter that lists pickable work must list it.
 */
export function claimIsTakeable(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "lastSeen" | "state" | "titles">,
  now: number = Date.now()
): boolean {
  const holding = claimHolding(claim, registry);
  if (holding !== "unresponsive") {
    return holding === "lapsed";
  }
  return claimTakeableNow({ holder_state: "unresponsive" }, registry.lastSeen(claim.actor.id), now);
}
