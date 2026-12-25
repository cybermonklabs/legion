import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback } from "react";

import { whoAmIQuery } from "../../api/queries";
import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useUserPreference } from "../shell/userPreference";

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

export function AnswerCardPreference(): ReactNode {
  const [shown, choose] = useAnswerCardPreview();
  return (
    <label className={`mt-3 flex items-center gap-2 text-sm font-medium ${textPrimaryOnCanvas}`}>
      <input
        checked={shown}
        className={`size-4 shrink-0 rounded ${checkboxAccent}`}
        onChange={(event) => choose(event.target.checked)}
        type="checkbox"
      />
      Answer card in the search bar
    </label>
  );
}
