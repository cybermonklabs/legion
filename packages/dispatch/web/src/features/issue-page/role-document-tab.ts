import type { ReactNode } from "react";

import type { Artifact } from "../../api/types";

export interface RoleDocumentTabProps {
  active?: boolean;
  artifact: Artifact | undefined;
  children?: ReactNode;
  documentHasWords?: boolean;
  issueKey: string;
  onOpenStep?: (stepId: string) => void;
}
