import type { CheckInRowMark, CheckInMark as Mark } from "@legion/contracts/dispatch-api-v2";
import type { ReactNode } from "react";

import { useTickedReading } from "../../../components/list/age";
import { compactAgeWords } from "../../../components/list/relative-time";
import { inlineWarningText } from "../../../theme/classes";
import { textMutedOnSurfaceMuted } from "../../../theme/shell-classes";

const NOT_REMINDED_AFTER_MS = 10 * 60_000;

export function checkInMarkWords(mark: Mark, now: number): string | undefined {
  switch (mark.kind) {
    case "":
      return undefined;
    case "paused":
      return "Paused";
    case "silent":
      return mark.since === null ? undefined : `Silent ${compactAgeWords(mark.since, now)}`;
    case "not_reminded":
      return mark.since === null ? undefined : `Not reminded ${compactAgeWords(mark.since, now)}`;
  }
}

export function CheckInMark({ checkIn }: { checkIn: CheckInRowMark | undefined }): ReactNode {
  const due = checkIn?.state === "active" ? checkIn.next_due_at : null;
  const notReminded = useTickedReading(
    (now) => due !== null && now - Date.parse(due) > NOT_REMINDED_AFTER_MS,
    due !== null
  );
  const mark: Mark | undefined = notReminded ? { kind: "not_reminded", since: due } : checkIn?.mark;
  const words = useTickedReading(
    (now) => (mark === undefined ? undefined : checkInMarkWords(mark, now)),
    mark?.since != null
  );
  if (mark === undefined || words === undefined) return null;
  return (
    <span
      className={`inline-flex shrink-0 items-center text-xs font-semibold whitespace-nowrap ${
        mark.kind === "paused" ? textMutedOnSurfaceMuted : inlineWarningText
      }`}
      data-check-in-mark={mark.kind}
    >
      {words}
    </span>
  );
}
