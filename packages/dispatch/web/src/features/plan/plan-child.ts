import { shortCommit } from "../../lib/commits";

type CloseCheck = {
  check: string;
  merge_commit: string;
  pull_request?: number;
  repository: string;
};

type CloseBlocker = {
  checks?: readonly CloseCheck[];
  count: number;
  keys: readonly string[];
  rule: string;
};

export type ChildClose = {
  blockers: readonly CloseBlocker[];
  disposition: "cancelled" | "ordinary" | "verified" | null;
  state: "closed" | "open";
};

export type ChildState = { label: string; state: string };

const WAITS: Readonly<Record<string, string>> = {
  CLOSE_ASK_OPEN: "Open asks",
  CLOSE_CHECK_FAILED: "Failed verification",
  CLOSE_CHECK_PENDING: "Pending verification",
  CLOSE_CHILD_OPEN: "Open child issues",
  CLOSE_DEFECT_OPEN: "Open defects",
  CLOSE_DELIVERY_MISSING: "Not delivered",
  CLOSE_PULL_REQUEST_OPEN: "Open pull requests",
};

export function childState(close: ChildClose): ChildState {
  if (close.state === "closed") {
    switch (close.disposition) {
      case "verified":
        return { label: "Delivered and verified", state: "verified" };
      case "cancelled":
        return { label: "Cancelled", state: "cancelled" };
      default:
        return { label: "Closed", state: "closed" };
    }
  }
  const rules = new Set(close.blockers.map((blocker) => blocker.rule));
  if (rules.has("CLOSE_PULL_REQUEST_OPEN") || rules.has("CLOSE_DELIVERY_MISSING")) {
    return { label: "Not delivered", state: "not-delivered" };
  }
  if (rules.has("CLOSE_CHECK_FAILED")) {
    return { label: "Delivered, verification failed", state: "verification-failed" };
  }
  if (rules.has("CLOSE_CHECK_PENDING")) {
    return { label: "Delivered, pending verification", state: "pending-verification" };
  }
  return { label: "Delivered and verified, not closed yet", state: "verified-open" };
}

function checkLine({ check, merge_commit, pull_request, repository }: CloseCheck): string {
  const pull = pull_request === undefined ? repository : `${repository}#${pull_request}`;
  return `${check} (${pull} at ${shortCommit(merge_commit)})`;
}

export function childWaits(close: ChildClose): string[] {
  if (close.state === "closed") return [];
  return close.blockers.map((blocker) => {
    const named =
      blocker.checks === undefined || blocker.checks.length === 0
        ? [...blocker.keys]
        : blocker.checks.map(checkLine);
    const more = blocker.count - named.length;
    const list = more > 0 ? [...named, `${more} more`] : named;
    return `${WAITS[blocker.rule] ?? blocker.rule}: ${list.join(", ")}`;
  });
}
