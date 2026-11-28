// Which evals the Logged section draws (plan D7), apart from the sections' own code: the tab reads
// its views through `keepLogged` as it opens, before the code that draws the section has loaded
// (`EvalsTab`, `LaterSection`).
import type { EvalListItem, EvalListResponse } from "../../api/types";

/** Whether an eval's values are readings an agent or a job logs, rather than numbers Dispatch
 *  computes (its source is `logged`, the one source a register write gives). */
export function isLogged(item: EvalListItem): boolean {
  return item.definition.source === "logged";
}

/** What the Logged section keeps of each page of a view (plan D7): every logged eval, whatever
 *  its kind (a register write may give one kind `ci`, `legion` or `delivery`), and every eval of
 *  kind `experiment`, which no other section draws. */
export function keepLogged(answer: EvalListResponse): EvalListResponse {
  return {
    ...answer,
    items: (answer.items ?? []).filter(
      (item) => isLogged(item) || item.definition.kind === "experiment"
    ),
  };
}
