import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { CONTROL_TARGET } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../../theme/classes";
import { focusVisibleRing, textSecondaryOnSurface } from "../../../theme/shell-classes";
import type { MilestoneStanding } from "./milestone-standing";
import { TIMELINE_WORDS } from "./timeline-words";

export type MilestoneAsk = MilestoneRead["ask_details"][number];

export function waitedAsks(milestone: MilestoneRead): readonly MilestoneAsk[] {
  const read: Partial<MilestoneRead> = milestone;
  const waits: Partial<MilestoneRead["waits_for"]> | undefined = read.waits_for;
  const byId = new Map((read.ask_details ?? []).map((ask) => [ask.id, ask]));
  return (waits?.asks ?? []).flatMap((id) => byId.get(id) ?? []);
}

export function asksForReader(
  milestone: MilestoneRead,
  standing: MilestoneStanding,
  reader: string | undefined
): readonly MilestoneAsk[] {
  const kind = standing.state.kind;
  if (reader === undefined || (kind !== "open" && kind !== "empty")) return [];
  return waitedAsks(milestone).filter((ask) => ask.state === "open" && ask.recipient === reader);
}

export function useReader(): string | undefined {
  return useQuery({ ...whoAmIQuery(), enabled: false }).data?.login;
}

export function NeedsYouLink({
  asks,
  to,
}: {
  readonly asks: readonly MilestoneAsk[];
  readonly to: (ask: MilestoneAsk) => string;
}) {
  const first = asks[0];
  if (first === undefined) return null;
  return (
    <>
      <Link
        aria-label={TIMELINE_WORDS.needs_you_title(first.title)}
        className={`inline-flex min-h-6 items-center rounded-full px-2 text-xs font-medium ${CONTROL_TARGET} ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`}
        data-timeline-milestone-needs-you={first.id}
        tabIndex={-1}
        to={to(first)}
      >
        {TIMELINE_WORDS.needs_you}
      </Link>
      {asks.length > 1 ? TIMELINE_WORDS.needs_you_more(asks.length - 1) : null}
    </>
  );
}
