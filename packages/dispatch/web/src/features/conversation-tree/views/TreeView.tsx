import { type ReactNode, useMemo } from "react";

import type { AssembledTree } from "../assemble";
import { READING_PAPER } from "../TreeRow";
import { DecisionsView } from "./DecisionsView";
import { SpecView } from "./SpecView";
import { treeInForce } from "./tree-views";
import { VerificationView } from "./VerificationView";
import { type ViewActs, ViewProvider } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

export type TreeViewName = "spec" | "verification" | "decisions";

export interface TreeViewProps extends ViewActs {
  readonly view: TreeViewName;
  readonly tree: AssembledTree;
  readonly issueKey: string;
  readonly maySettle: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf?: (rowId: string) => string;
  readonly children?: ReactNode;
}

const VIEWS: Record<TreeViewName, () => ReactNode> = {
  decisions: DecisionsView,
  spec: SpecView,
  verification: VerificationView,
};

export function TreeView({
  view,
  tree,
  issueKey,
  maySettle,
  onOpen,
  hrefOf,
  accept,
  reject,
  notes,
  children,
}: TreeViewProps): ReactNode {
  const inForce = useMemo(() => treeInForce(tree), [tree]);
  const hands = useMemo(
    () => ({
      accept,
      hrefOf,
      issueKey,
      maySettle,
      newest: tree,
      notes,
      onOpen,
      reject,
      tree: inForce,
    }),
    [accept, hrefOf, inForce, issueKey, maySettle, notes, onOpen, reject, tree]
  );
  const Drawn = VIEWS[view];
  return (
    <ViewProvider value={hands}>
      <section
        aria-label={VIEW_WORDS.labels[view]}
        className={`@container/view w-full min-w-0 px-2 py-3 @min-[600px]/view:px-4 ${READING_PAPER}`}
        data-conversation-tree=""
        data-tree-view={view}
      >
        {children}
        <div>
          <Drawn />
        </div>
      </section>
    </ViewProvider>
  );
}

export default TreeView;
