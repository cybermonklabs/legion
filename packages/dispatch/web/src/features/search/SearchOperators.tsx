import {
  SEARCH_OPERATOR_EXCLUDE,
  SEARCH_OPERATOR_OR,
  SEARCH_OPERATOR_PHRASE,
} from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { SearchOperator } from "../../api/types";
import { badgeLow } from "../../theme/classes";
import { surfaceMutedBg, textMutedOnSurface } from "../../theme/shell-classes";

const operatorForms: readonly { form: string; name: SearchOperator; what: string }[] = [
  { form: '"two words"', name: SEARCH_OPERATOR_PHRASE, what: "the phrase, in that order" },
  { form: "this OR that", name: SEARCH_OPERATOR_OR, what: "either word" },
  { form: "-word", name: SEARCH_OPERATOR_EXCLUDE, what: "hits without that word" },
];

export function SearchOperators({ inUse }: { inUse: readonly SearchOperator[] }): ReactNode {
  return (
    <ul
      aria-label="What the words can do"
      className={`flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 px-3 py-2 text-xs ${textMutedOnSurface}`}
      data-testid="search-operators"
    >
      {operatorForms.map(({ form, name, what }) => {
        const used = inUse.includes(name);
        return (
          <li
            className="inline-flex items-center gap-1"
            data-in-use={used}
            data-operator={name}
            key={name}
          >
            <code className={`inline-flex min-h-5 items-center rounded-md px-1 ${surfaceMutedBg}`}>
              {form}
            </code>
            <span>{what}</span>
            {used ? (
              <span
                className={`inline-flex min-h-5 items-center rounded-full px-2 font-medium ${badgeLow.bg} ${badgeLow.text}`}
                data-testid={`search-operator-in-use-${name}`}
              >
                in use
              </span>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}
