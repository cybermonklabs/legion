import type { ComponentProps, ReactNode } from "react";

import { KeptSelection } from "../../components/KeptSelection";
import { ROW_ATTRIBUTE } from "./row-name";

interface TreeListProps
  extends Pick<
    ComponentProps<"div">,
    "children" | "onBlur" | "onClick" | "onFocus" | "onPointerDown" | "ref"
  > {
  readonly label: string;
}

export function TreeList({ children, label, ...hands }: TreeListProps): ReactNode {
  return (
    <div {...hands} aria-label={label} className="[overflow-anchor:none]" role="tree">
      <KeptSelection within={`[${ROW_ATTRIBUTE}]`}>{children}</KeptSelection>
    </div>
  );
}
