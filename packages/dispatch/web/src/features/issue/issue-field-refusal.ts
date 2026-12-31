import { createContext, useContext, useEffect } from "react";

export type ReportRefusal = (refusal: string | null) => void;

export const IssueFieldRefusal = createContext<ReportRefusal | null>(null);

export function useIssueFieldRefusal(refusal: string | null): void {
  const report = useContext(IssueFieldRefusal);
  useEffect(() => {
    report?.(refusal);
  }, [report, refusal]);
}
