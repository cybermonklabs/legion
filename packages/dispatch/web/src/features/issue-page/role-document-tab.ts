import type { ReactNode } from "react";

import type { Artifact } from "../../api/types";

export interface RoleDocumentTabProps {
  artifact: Artifact | undefined;
  children?: ReactNode;
  documentHasWords?: boolean;
  issueKey: string;
}
