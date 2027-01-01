import type { Artifact } from "@legion/contracts";
import type { ReactNode } from "react";

export interface RoleDocumentTabProps {
  active?: boolean;
  artifact: Artifact | undefined;
  children?: ReactNode;
  documentHasWords?: boolean;
  issueKey: string;
  onOpenStep?: (stepId: string) => void;
}
