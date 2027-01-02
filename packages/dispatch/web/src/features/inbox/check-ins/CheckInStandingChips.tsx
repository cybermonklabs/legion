import { ChipText } from "@legion/design/ui";
import { type ReactNode, type Ref, Suspense, useContext } from "react";

import { CheckInStandingSlot } from "./check-in-chart-slots";

/** The words of a check-in row's standing chips. */
export const CHECK_IN_STANDING_WORDS = {
  blocked: "Blocked",
  late: "Late",
  likely_late: "Likely late",
  waiting_on_you: "Waiting on you",
} as const;

/** A check-in's Late chip once a milestone's due day is over, and its Likely late chip before
 *  then, while a milestone's date is on or after its due day; both red. */
export function LatenessChip({
  lateness,
}: {
  lateness: "late" | "likely_late" | undefined;
}): ReactNode {
  if (lateness === undefined) return null;
  return (
    <span
      className="flex max-w-full shrink-0"
      data-check-in-standing={lateness === "late" ? "late" : "likely-late"}
    >
      <ChipText label={CHECK_IN_STANDING_WORDS[lateness]} tone="refused" />
    </span>
  );
}

/**
 * A standing chip's height and baseline at no width, always first on a check-in row's second line:
 * the line has the height its chips give it before the issue's reads come, so the row keeps its
 * place when the chips come. Its right margin takes back the line's gap.
 */
export function ChipRoom({ ref }: { ref?: Ref<HTMLSpanElement> | undefined }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className="invisible -mr-2 flex w-0 overflow-hidden"
      data-check-in-standing-room=""
      ref={ref}
    >
      <ChipText label={CHECK_IN_STANDING_WORDS.late} />
    </span>
  );
}

/** A check-in row's standing chips, from the slot that app.tsx fills; the chip room holds the
 *  line's height while their code loads. A closed issue has none and reads nothing. */
export function CheckInStandingChips({
  closed,
  fromYou,
  issueKey,
  threadId,
}: {
  closed: boolean;
  fromYou: boolean;
  issueKey: string;
  threadId: string;
}): ReactNode {
  const Standing = useContext(CheckInStandingSlot);
  if (closed) return <ChipRoom />;
  return Standing === undefined ? null : (
    <Suspense fallback={<ChipRoom />}>
      <Standing fromYou={fromYou} issueKey={issueKey} threadId={threadId} />
    </Suspense>
  );
}
