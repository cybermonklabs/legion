import { Checkbox } from "@legion/design";
import type { ReactNode } from "react";
import { useIssuePageChoice } from "./choice";

/** Settings' Preview section: the one control that turns the new issue page on or off for the
 *  reader, in this browser. The issue page itself holds no such control. */
export function IssuePagePreference(): ReactNode {
  const [choice, choose] = useIssuePageChoice();
  return (
    <section aria-labelledby="issue-page-preview-heading">
      <h2 className="type-title text-text" id="issue-page-preview-heading">
        Preview
      </h2>
      <div className="mt-3">
        <Checkbox
          aria-describedby="issue-page-preview-note"
          checked={choice === "outline"}
          label="New issue page"
          onCheckedChange={(checked) => choose(checked ? "outline" : "tabs")}
        />
      </div>
      <p className="mt-1 pl-6 type-body text-text-muted" id="issue-page-preview-note">
        Shows an issue as the new page, which is not finished. Kept in this browser.
      </p>
    </section>
  );
}
