import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import type { ActivityClaim } from "./activity-claims";

export const NOT_KNOWN_MARK = "data-activity-figure";

export function ClaimNote<T>({
  children,
  claim,
  notKnown,
}: {
  readonly children: (known: T) => ReactNode;
  readonly claim: ActivityClaim<T>;
  readonly notKnown: string;
}): ReactNode {
  const known = claim.known;
  return (
    <span className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
      <span {...{ [NOT_KNOWN_MARK]: known === null ? "not-known" : "known" }}>
        {known === null ? notKnown : children(known)}
      </span>
      {claim.unknown === null ? null : (
        <span className={`text-xs ${textMutedOnCanvas}`}>{claim.unknown.detail}</span>
      )}
    </span>
  );
}
