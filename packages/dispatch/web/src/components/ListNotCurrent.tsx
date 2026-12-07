import type { ReactNode } from "react";

import { inlineWarningText } from "../theme/classes";

/** What the line says. */
export const LIST_NOT_CURRENT =
  "This list is not current: Dispatch could not send its changes. It shows the last answer it read.";

/**
 * The line a list draws with its rows while its read is in error and still holds them: a process
 * refused the list's view, say, and the rows are the route's, which nothing keeps current until
 * the view's next frame. INFRA-6727's R1 asks that rows a refused source keeps are marked as not
 * current, never shown as current; a list whose read never answered says its own failure instead,
 * with no rows to mark. One mark on every list, `data-list-current="false"`, so a browser test
 * finds it the same way on each.
 */
export function ListNotCurrent(): ReactNode {
  return (
    <p className={`text-sm ${inlineWarningText}`} data-list-current="false" role="status">
      {LIST_NOT_CURRENT}
    </p>
  );
}
