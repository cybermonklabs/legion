import { type RefObject, useMemo } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import type { ViewTarget } from "../conversation-tree/views/verification-hands";
import { type IssueTab, statementOf, verificationStatementPath } from "../refs/page-routes";

export interface VerificationLanding {
  readonly verifyHrefOf: (statementId: string) => string;
  readonly onVerify: (statementId: string) => void;
  readonly target: ViewTarget | undefined;
}

export function useVerificationLanding(
  issueKey: string,
  panelScroll: RefObject<Partial<Record<IssueTab, number>>>,
  readerAt: () => number
): VerificationLanding {
  const { key, search } = useLocation();
  const navigate = useNavigate();
  const statement = statementOf(search);
  const target = useMemo(
    () => (statement === null ? undefined : { key, statement }),
    [key, statement]
  );
  const verifyHrefOf = (statementId: string) =>
    verificationStatementPath(issueKey, statementId, search);
  const onVerify = (statementId: string) => {
    panelScroll.current.spec = readerAt();
    delete panelScroll.current.verification;
    navigate(verifyHrefOf(statementId));
  };
  return { onVerify, target, verifyHrefOf };
}
