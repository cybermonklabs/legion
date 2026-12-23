import type { IssueClaim, IssueClaimHolderState, IssueDetails } from "./dispatch-api";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "./dispatch-api-constants";

export type ClaimHolding = "holds" | "unresponsive" | "lapsed" | "unknown";

export type ClaimHolderLiveness = Partial<
  Pick<IssueDetails, "holder_state" | "last_seen" | "takeable_at">
>;

const HOLDING_OF: Record<IssueClaimHolderState, ClaimHolding> = {
  gone: "lapsed",
  live: "holds",
  suspended: "holds",
  unknown: "unknown",
  unresponsive: "unresponsive",
};

function isHolderState(state: string): state is IssueClaimHolderState {
  return Object.hasOwn(HOLDING_OF, state);
}

export function claimHolds(
  claim: IssueClaim,
  titles: ReadonlyMap<string, string> | undefined,
  liveness: ClaimHolderLiveness = {}
): ClaimHolding {
  if (claim.actor.kind !== "session") {
    return "holds";
  }
  const state = liveness.holder_state;
  if (state != null && isHolderState(state)) {
    return HOLDING_OF[state];
  }
  if (titles === undefined) {
    return "unknown";
  }
  return titles.has(claim.actor.id) ? "holds" : "lapsed";
}

export function claimTakeableAt(
  liveness: ClaimHolderLiveness,
  lastSeen: number | undefined = undefined
): string | null {
  if (liveness.takeable_at != null) {
    return liveness.takeable_at;
  }
  if (liveness.holder_state !== "unresponsive") {
    return null;
  }
  const seen = liveness.last_seen == null ? lastSeen : Date.parse(liveness.last_seen);
  if (seen === undefined || !Number.isFinite(seen) || seen <= 0) {
    return null;
  }
  return new Date(seen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS).toISOString();
}

export function claimTakeableNow(
  liveness: ClaimHolderLiveness,
  lastSeen: number | undefined = undefined,
  now: number = Date.now()
): boolean {
  const takeableAt = claimTakeableAt(liveness, lastSeen);
  return takeableAt !== null && Date.parse(takeableAt) < now;
}
