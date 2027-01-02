import { type ReactNode, useState } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { IssueFootReferences } from "../../refs/IssueReferencedBy";
import { referencedByWindow } from "../../refs/referenced-by-pages";
import { LIST_MORE_WORDS } from "../details-leaves";
import { drawnPreset } from "../IssuePresets";
import { issueAddress } from "../issue-address";
import type { SlotProps } from "../slot-props";
import { VIEW_COLUMNS } from "../view-columns";

export function ReferencesSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const { preset } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const [pages] = useState(() => ({ window: referencedByWindow(), words: LIST_MORE_WORDS }));
  return (
    <div className={VIEW_COLUMNS[preset]}>
      <IssueFootReferences
        handTo={drawnPreset}
        issueKey={issue.key}
        pages={pages}
        shown={preset !== "threads"}
      />
    </div>
  );
}
