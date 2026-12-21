import { apiErrorMessage } from "../../api/client";
import { stoppedWriteNote } from "../writes/keyed-write";

/** What the line of a write the reader stopped says on a closed issue, whose row draws no Retry
 *  and no control that would save `field` again, since Dispatch refuses that field of a closed
 *  issue (`ISSUE_CLOSED`); `undefined` where the issue is open or the write was not stopped, so
 *  the line says its own words instead. `what` is what Dispatch has not confirmed. Both issue
 *  pages' rows say it: the sidebar's and the new page's Details (`IssueMargin`). */
export function closedStoppedNote(
  write: { readonly isClosed: boolean; readonly stopped: boolean },
  what: string,
  field: string
): string | undefined {
  return write.isClosed && write.stopped
    ? stoppedWriteNote(what, "saved", {
        anew: `The issue is closed, so the ${field} cannot be saved again.`,
      })
    : undefined;
}

/** What the Route row's failure line says: on a closed issue whose route write the reader
 *  stopped, that it cannot be saved again; for another stopped write, that Retry sends what the
 *  field holds now; else Dispatch's own reason. */
export function routeFailureNote(
  error: unknown,
  write: { readonly isClosed: boolean; readonly stopped: boolean }
): string {
  return (
    closedStoppedNote(write, "this change to the issue", "route") ??
    (write.stopped
      ? stoppedWriteNote("this change to the issue", "saved", {
          anew: "Retry sends what the field holds now as a new write.",
        })
      : apiErrorMessage(error, "Could not update this issue."))
  );
}
