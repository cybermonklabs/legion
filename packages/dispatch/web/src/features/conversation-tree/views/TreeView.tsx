import { type ReactNode, useMemo } from "react";

import type { AssembledTree } from "../assemble";
import { READING_PAPER } from "../TreeRow";
import { DecisionsView } from "./DecisionsView";
import { SpecView } from "./SpecView";
import { VerificationView } from "./VerificationView";
import { ViewProvider } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

export type TreeViewName = "spec" | "verification" | "decisions";

export interface TreeViewProps {
  readonly view: TreeViewName;
  readonly tree: AssembledTree;
  readonly issueKey: string;
  /** The reader may accept a proposal: a waiting one reads "waits for you", else "proposed". */
  readonly maySettle: boolean;
  /** Moves to a row's place in the conversation; the id is a key of tree.rows. */
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf?: (rowId: string) => string;
}

const VIEWS: Record<TreeViewName, () => ReactNode> = {
  decisions: DecisionsView,
  spec: SpecView,
  verification: VerificationView,
};

/** The Spec, Verification and Decisions of a conversation tree: queries on the tree, each laid out for what it shows. */
export function TreeView({
  view,
  tree,
  issueKey,
  maySettle,
  onOpen,
  hrefOf,
}: TreeViewProps): ReactNode {
  const hands = useMemo(
    () => ({ hrefOf, issueKey, maySettle, onOpen, tree }),
    [hrefOf, issueKey, maySettle, onOpen, tree]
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
        <Drawn />
      </section>
    </ViewProvider>
  );
}

export default TreeView;
