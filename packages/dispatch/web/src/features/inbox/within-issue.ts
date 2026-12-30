import { createContext, useContext } from "react";

export const WithinIssueContext = createContext<string | undefined>(undefined);

export function useWithinIssue(key: string | undefined): boolean {
  const within = useContext(WithinIssueContext);
  return within !== undefined && key === within;
}
