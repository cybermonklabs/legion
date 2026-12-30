import { Checkbox } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useIssuePageChoice } from "./choice";

export function IssuePagePreference(): ReactNode {
  const [choice, choose] = useIssuePageChoice();
  return (
    <div className="mt-2 flex flex-col items-start touch-floor:mt-3">
      <Checkbox
        aria-describedby="issue-page-preview-note"
        checked={choice === "outline"}
        label="New issue page"
        onCheckedChange={(checked) => choose(checked ? "outline" : "tabs")}
        weight="medium"
      />
      <p
        className={`pl-6 text-sm touch-floor:mt-1 ${textSecondaryOnCanvas}`}
        id="issue-page-preview-note"
      >
        Shows an issue as the new page, which is not finished. Kept in this browser.
      </p>
    </div>
  );
}
