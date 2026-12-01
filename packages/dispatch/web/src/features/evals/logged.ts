// Which evals the Logged section draws (plan D7), apart from the sections' own code: the tab reads
// its views through `keepLogged` as it opens, before the code that draws the section has loaded
// (`EvalsTab`, `LaterSection`). They read what the evals view's item and the layout view's both
// state of a definition (`source`, `kind`), so the same rule keeps the evals of either.

/** What the rule reads of an eval: its definition's source and kind. */
interface Definitive {
  readonly definition: { readonly kind: string; readonly source: string };
}

/** Whether an eval's values are readings an agent or a job logs, rather than numbers Dispatch
 *  computes (its source is `logged`, the one source a register write gives). */
export function isLogged(item: { readonly definition: { readonly source: string } }): boolean {
  return item.definition.source === "logged";
}

/** What the Logged section keeps of each page of a view (plan D7): every logged eval, whatever
 *  its kind (a register write may give one kind `ci`, `legion` or `delivery`), and every eval of
 *  kind `experiment`, which no other section draws. The page of an evals view or of a layout view,
 *  whichever it is given. */
export function keepLogged<Page extends { readonly items: readonly Definitive[] | null }>(
  answer: Page
): Page {
  return {
    ...answer,
    items: (answer.items ?? []).filter(
      (item) => isLogged(item) || item.definition.kind === "experiment"
    ),
  };
}
