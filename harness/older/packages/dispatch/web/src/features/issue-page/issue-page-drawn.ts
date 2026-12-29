import { useInsertionEffect } from "react";

export const ISSUE_PAGE_DRAWN_ATTRIBUTE = "data-issue-page-drawn";

export function useIssuePageDrawn(): void {
  useInsertionEffect(() => {
    document.documentElement.setAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE, "");
    return () => {
      document.documentElement.removeAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE);
    };
  }, []);
}
