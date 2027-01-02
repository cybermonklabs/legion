import { useQuery } from "@tanstack/react-query";
import { useCallback } from "react";
import { useLocation } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { useUserPreference } from "../../hooks/userPreference";
import { newPageIssue } from "./new-page-parameter";
import type { IssuePageChoice } from "./stored-choice";

function writeChoice(choice: IssuePageChoice): string {
  return choice;
}

export function useIssuePageChoice(): [IssuePageChoice, (next: IssuePageChoice) => void] {
  const login = useQuery(whoAmIQuery()).data?.login;
  const { pathname, search } = useLocation();
  const [choice, store] = useUserPreference<IssuePageChoice>(
    "issue.page",
    (stored) => (stored === "tabs" ? "tabs" : "outline"),
    writeChoice
  );
  const choose = useCallback(
    (next: IssuePageChoice) => {
      if (login === undefined) return;
      try {
        store(next);
      } catch {}
    },
    [login, store]
  );
  if (login === undefined) return ["tabs", choose];
  return [newPageIssue(pathname, search) === undefined ? choice : "outline", choose];
}
