import { createContext, useContext } from "react";

import { pageIssueQuery } from "../api/queries";

/**
 * True inside the new issue page, whose head, Details and body share one read of the issue with
 * all its files and versions. Elsewhere a part of the page reads the issue's documents alone.
 */
export const WholeIssueRead = createContext(false);

/** {@link pageIssueQuery} for the page this part is drawn in. */
export function usePageIssueQuery(key: string | undefined) {
  return pageIssueQuery(key, useContext(WholeIssueRead));
}
