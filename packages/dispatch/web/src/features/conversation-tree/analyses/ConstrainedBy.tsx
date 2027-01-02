import type { ReactNode } from "react";
import { type AssembledTree, firstLineIn, type TreeRow } from "../assemble";
import { INLINE_LINK, OpenLink, useView } from "../views/view-parts";
import { VIEW_WORDS } from "../views/view-words";
import { ANALYSIS_WORDS } from "./analysis-words";

export function bindingConstraint(tree: AssembledTree, row: TreeRow): TreeRow | undefined {
  const parent = row.parent === null ? undefined : tree.rows.get(row.parent);
  return parent?.kind === "constraint" ? parent : undefined;
}

export function ConstrainedBy({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const constraint = bindingConstraint(tree, row);
  if (constraint === undefined) return null;
  const words = firstLineIn(tree, constraint, 120);
  return (
    <div className="truncate text-xs text-page-quiet" data-view-constrained-by={constraint.id}>
      {`${ANALYSIS_WORDS.constrainedBy} `}
      <OpenLink className={INLINE_LINK} id={constraint.id} label={VIEW_WORDS.open(words)}>
        {words}
      </OpenLink>
    </div>
  );
}
