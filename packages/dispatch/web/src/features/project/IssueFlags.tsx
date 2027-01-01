import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { type BarSize, Chip } from "@legion/design/ui";
import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import { CONTROL } from "../../components/control-names";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useIssueFilters } from "./issue-filters";

export function IssueFlagChips({ size = "comfortable" }: { size?: BarSize }): ReactNode {
  const filters = useIssueFilters();
  return (
    <>
      <Chip
        data-control={CONTROL.chip}
        label={DISPATCH_NAMES.open_asks}
        onClick={() => filters.setNeedsYou(!filters.needsYou)}
        selected={filters.needsYou}
        size={size}
      />
      <Chip
        data-control={CONTROL.chip}
        label="Unread"
        onClick={() => filters.setUnread(!filters.unread)}
        selected={filters.unread}
        size={size}
      />
    </>
  );
}

export function UnclaimedUnchecked({
  reason,
}: {
  reason: "refilling" | "unreachable" | undefined;
}): ReactNode {
  if (reason === undefined) return null;
  return (
    <p
      className={`text-sm ${textSecondaryOnCanvas}`}
      data-testid="unclaimed-unchecked"
      role="status"
    >
      Couldn't check which claims have lapsed, so every claim counts as held:{" "}
      {reason === "refilling" ? AGENT_LIST_REFILLING : "Envoy listener unreachable."}
    </p>
  );
}
