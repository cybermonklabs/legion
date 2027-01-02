import { type ReactNode, useMemo } from "react";

import { KeptSelection } from "../../../components/KeptSelection";
import { REF_PICKER_TEXT_MAX } from "../../refs/ref-picker";
import { TreeRowWordsHeld } from "../../refs/tree-row-words";
import type { AssembledTree } from "../assemble";
import { READING_PAPER } from "../TreeRow";
import { DecisionsView } from "./DecisionsView";
import { PlanView } from "./PlanView";
import { SpecView } from "./SpecView";
import { planEntries, rowWordsOf } from "./tree-views";
import { VerificationView } from "./VerificationView";
import { type PlanHands, ViewProvider, type ViewStep } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

export type TreeViewName = "spec" | "verification" | "plan" | "decisions";

export interface ViewPlan extends PlanHands {
  readonly steps: readonly ViewStep[];
}

const NO_STEPS: readonly ViewStep[] = [];

export interface TreeViewProps {
  readonly view: TreeViewName;
  readonly tree: AssembledTree;
  readonly issueKey: string;
  readonly maySettle: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf?: (rowId: string) => string;
  readonly children?: ReactNode;
  readonly plan?: ViewPlan;
}

const VIEWS: Record<TreeViewName, () => ReactNode> = {
  decisions: DecisionsView,
  plan: PlanView,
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
  children,
  plan,
}: TreeViewProps): ReactNode {
  const steps = view === "plan" ? (plan?.steps ?? NO_STEPS) : NO_STEPS;
  const entries = useMemo(
    () => (steps.length === 0 ? [] : planEntries(tree, steps)),
    [steps, tree]
  );
  const hands = useMemo(
    () => ({ hrefOf, issueKey, maySettle, onOpen, plan, planEntries: entries, tree }),
    [entries, hrefOf, issueKey, maySettle, onOpen, plan, tree]
  );
  const words = useMemo(() => rowWordsOf(tree, REF_PICKER_TEXT_MAX), [tree]);
  if (view === "plan" && entries.length === 0) return null;
  const Drawn = VIEWS[view];
  return (
    <ViewProvider value={hands}>
      <TreeRowWordsHeld words={words}>
        <section
          aria-label={VIEW_WORDS.labels[view]}
          className={`@container/view w-full min-w-0 px-2 py-3 @min-[600px]/view:px-4 ${READING_PAPER}`}
          data-conversation-tree=""
          data-tree-view={view}
        >
          {children}
          <KeptSelection within="[data-tree-view]">
            <div>
              <Drawn />
            </div>
          </KeptSelection>
        </section>
      </TreeRowWordsHeld>
    </ViewProvider>
  );
}

export default TreeView;
