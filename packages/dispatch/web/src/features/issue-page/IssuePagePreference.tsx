import type { ReactNode } from "react";

import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useIssuePageChoice } from "./choice";

export function IssuePagePreference(): ReactNode {
  const [choice, choose] = useIssuePageChoice();
  return (
    <>
      <label
        className={`mt-3 flex min-h-11 items-center gap-2 text-sm font-medium ${textPrimaryOnCanvas}`}
      >
        <input
          aria-describedby="issue-page-preview-note"
          checked={choice === "outline"}
          className={`size-4 shrink-0 rounded ${checkboxAccent}`}
          onChange={(event) => choose(event.target.checked ? "outline" : "tabs")}
          type="checkbox"
        />
        New issue page
      </label>
      <p className={`mt-1 pl-6 text-sm ${textSecondaryOnCanvas}`} id="issue-page-preview-note">
        Shows an issue as the new page, which is not finished. Kept in this browser.
      </p>
    </>
  );
}
