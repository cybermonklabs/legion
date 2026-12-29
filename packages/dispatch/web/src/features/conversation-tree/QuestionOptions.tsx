import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueAsksQuery } from "../../api/queries";

export const OPTION_PICK = "data-tree-pick";

export function QuestionOptions({
  askId,
  issueKey,
  pickable,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly pickable: boolean;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  const options = ask?.options ?? [];
  if (ask === undefined || options.length === 0) return null;
  const chosen = new Set(ask.answer?.selected ?? []);
  return (
    <ul className="mt-1 text-sm text-page-muted" data-tree-options={askId}>
      {options.map((option) => {
        const picked = chosen.has(option.label);
        return (
          <li
            className={`${picked ? "font-semibold text-page-decision" : ""} ${pickable ? "cursor-pointer hover:text-page-ink" : ""}`}
            data-tree-option={picked ? "chosen" : ""}
            key={option.label}
            {...(pickable ? { [OPTION_PICK]: option.label } : {})}
          >
            <span
              aria-hidden
              className={`mr-2 ${picked ? "text-page-decision" : "text-page-quiet"}`}
            >
              {picked ? "●" : "○"}
            </span>
            {option.label}
          </li>
        );
      })}
    </ul>
  );
}
