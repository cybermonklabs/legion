import { useQuery } from "@tanstack/react-query";
import { useCallback } from "react";

import { whoAmIQuery } from "../../api/queries";
import { useUserPreference } from "../../hooks/userPreference";

const ON = "on";

export function useAnswerCardPreview(): [boolean, (next: boolean) => void] {
  const login = useQuery(whoAmIQuery()).data?.login;
  const [shown, store] = useUserPreference<boolean>(
    "search.answer-card",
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
