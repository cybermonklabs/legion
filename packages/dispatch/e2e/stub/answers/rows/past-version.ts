/** The entry list of a markdown family's past-version row (`inventory/past-version.ts`).
 *
 *  The row opens one issue's spec at `?v=1` and sends no write: the Spec tab's read mark waits for
 *  the latest version (`spec-marks.ts`), and the issue's read mark is drawn only with no document
 *  open (`slots/foot.tsx`). The shell's reads, the project list and the issue's empty comments,
 *  asks and subscribers are entries that name no id of a state; the rest are the family's own. */
import type { RowSpec } from "../types";

export function pastVersionRow(def: {
  readonly file: string;
  readonly title: string;
  /** The family, which is the row's state and starts each of its own entries' ids. */
  readonly family: string;
}): RowSpec {
  return {
    file: def.file,
    title: def.title,
    state: def.family,
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-priorities-summary",
      "smoke-agents",
      "smoke-me-state",
      "layout-projects",
      "theme-architecture-sources",
      "theme-issue-subscribers",
      "polish-issue-comments",
      "strikethrough-issue-asks",
      `${def.family}-issue`,
      `${def.family}-issue-coverage`,
      `${def.family}-artifact`,
      `${def.family}-artifact-text`,
      `${def.family}-artifact-version`,
      `${def.family}-agent-states`,
    ],
  };
}
