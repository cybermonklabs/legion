import type { ReactNode } from "react";

import type { Artifact } from "../../api/types";

/** What today's page hands the Plan and Verification tabs from its role panel
 *  (`RoleDocumentPanel`, `features/issue/IssuePage.tsx`): the role's document, if the issue has
 *  one; the document itself as `children`, which the page renders; and whether the document holds
 *  words, once its editor says (`onFirstText`), so a tab whose document has none marks its own
 *  empty rows as the first screen (`lib/first-load.ts`). */
export interface RoleDocumentTabProps {
  active?: boolean;
  artifact: Artifact | undefined;
  children?: ReactNode;
  documentHasWords?: boolean;
  isClosed?: boolean;
  issueKey: string;
}
