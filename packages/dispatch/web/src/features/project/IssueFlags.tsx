import { Chip } from "@legion/design/components/Chip";
import type { ControlSize } from "@legion/design/components/control-names";
import { textSecondaryOnCanvas } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { AGENT_LIST_REFILLING } from "../../api/client";
import { useIssueFilters } from "./issue-filters";

/** The flag chips both issue views share: Needs you and Unread, each toggling the URL-backed
 *  filter it names. The component reads `useIssueFilters` itself, so a view only places it, with
 *  its own size (`ControlSize`): the Board's comfortable, the List's compact. */
export function IssueFlagChips({ size = "comfortable" }: { size?: ControlSize }): ReactNode {
  const filters = useIssueFilters();
  return (
    <>
      <Chip
        onClick={() => filters.setNeedsYou(!filters.needsYou)}
        selected={filters.needsYou}
        size={size}
      >
        Needs you
      </Chip>
      <Chip
        onClick={() => filters.setUnread(!filters.unread)}
        selected={filters.unread}
        size={size}
      >
        Unread
      </Chip>
    </>
  );
}

/** Why the Unclaimed filter cannot tell which claims are takeable, said once for both views;
 *  nothing while `reason` is undefined - the list is current, loading, or the filter is off. */
export function UnclaimedUnchecked({
  reason,
}: {
  reason: "refilling" | "unreachable" | undefined;
}): ReactNode {
  if (reason === undefined) return null;
  return (
    <p
      className={`type-body ${textSecondaryOnCanvas}`}
      data-testid="unclaimed-unchecked"
      role="status"
    >
      Couldn't check which claims have lapsed, so every claim counts as held:{" "}
      {reason === "refilling" ? AGENT_LIST_REFILLING : "Envoy listener unreachable."}
    </p>
  );
}
