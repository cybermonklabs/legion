import { createContext, type ReactNode, useContext } from "react";

import { type AssembledTree, firstLineIn, type TreeRow } from "./assemble";
import { decisionsNotAbove } from "./views/tree-views";

export interface DecidedShape {
  readonly tree: AssembledTree;
  readonly hrefOf: (rowId: string) => string;
}

const DecidedContext = createContext<DecidedShape | null>(null);

export const DecidedProvider = DecidedContext.Provider;

/** Under a statement, one quiet line for each decision of it that the tree does not already draw
 *  it under; the line names the decision's question and opens its row. A statement with none draws
 *  nothing. */
export function TreeDecided({ row }: { readonly row: TreeRow }): ReactNode {
  const shape = useContext(DecidedContext);
  if (shape === null || row.kind !== "requirement") return null;
  const { tree, hrefOf } = shape;
  const lines = decisionsNotAbove(tree, row).flatMap((id) => {
    const decided = tree.rows.get(id);
    if (decided === undefined) return [];
    const question = decided.kind === "answer" ? tree.rows.get(decided.parent ?? "") : undefined;
    return [{ id, words: firstLineIn(tree, question ?? decided, Number.POSITIVE_INFINITY) }];
  });
  if (lines.length === 0) return null;
  return (
    <div
      className="col-span-full flex min-w-0 flex-col py-0.5 text-xs leading-prose text-page-quiet [overflow-wrap:anywhere]"
      data-tree-decided-by={row.id}
    >
      {lines.map(({ id, words }) => (
        <a
          className="dispatch-inline-link self-start underline decoration-page-hair"
          data-tree-decided={id}
          data-tree-select={id}
          href={hrefOf(id)}
          key={id}
        >
          {words}
        </a>
      ))}
    </div>
  );
}
