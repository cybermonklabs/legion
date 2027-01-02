import { createContext, useContext } from "react";

import { pageIssueQuery } from "../api/queries";

export const WholeIssueRead = createContext(false);

export function usePageIssueQuery(key: string | undefined) {
  return pageIssueQuery(key, useContext(WholeIssueRead));
}
