import type { IssueDetails } from "@legion/contracts";
import { useLayoutEffect, useMemo, useRef } from "react";
import { primarySpec } from "../../api/issue-cache";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { issueAddress } from "./issue-address";
import { type MarginDrawerPage, useMarginDrawer } from "./margin-slot";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

function drawsDocument({ kind }: IssueRoute): boolean {
  return kind === "artifact" || kind === "issue" || kind === "spec";
}

export function useDrawerPage(
  issue: IssueDetails | undefined,
  dock: HTMLElement | null = null
): void {
  const setPage = useMarginDrawer()?.setPage;
  const specSlug = primarySpec(issue)?.slug;
  const leaveFocus = useRef(false);
  const page = useMemo<MarginDrawerPage>(
    () => ({
      chrome: pageChrome,
      dock,
      leaveFocusOnNextOpen: () => {
        leaveFocus.current = true;
      },
      routeItem: ({ hash, pathname, search }) => {
        const route = parseIssuePath(pathname, search);
        if (route === undefined) return undefined;
        const address = issueAddress(route, search, hash, specSlug);
        return address.target?.kind === "item"
          ? { besideDocument: drawsDocument(route), id: address.target.id }
          : undefined;
      },
      takesLeaveFocus: () => {
        const asked = leaveFocus.current;
        leaveFocus.current = false;
        return asked;
      },
      words: { close: CONTROL_LABELS.close, details: CONTROL_LABELS.details },
    }),
    [dock, specSlug]
  );
  useLayoutEffect(() => {
    if (setPage === undefined) return;
    setPage(page);
    return () => setPage(undefined);
  }, [page, setPage]);
}
