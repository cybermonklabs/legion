import { Checkbox } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback } from "react";

import { whoAmIQuery } from "../../api/queries";
import { useUserPreference } from "../shell/userPreference";

const ON = "on";

export function useIssuesAcrossPreview(): [boolean, (next: boolean) => void] {
  const login = useQuery(whoAmIQuery()).data?.login;
  const [shown, store] = useUserPreference<boolean>(
    "issues.across",
    (stored) => stored === ON,
    (next) => (next ? ON : "off")
  );
  const choose = useCallback(
    (next: boolean) => {
      if (login === undefined) return;
      try {
        store(next);
      } catch {}
    },
    [login, store]
  );
  return [shown, choose];
}

export function IssuesAcrossPreference(): ReactNode {
  const [shown, choose] = useIssuesAcrossPreview();
  return (
    <div className="mt-3">
      <Checkbox checked={shown} label="Issues across projects" onCheckedChange={choose} />
    </div>
  );
}
