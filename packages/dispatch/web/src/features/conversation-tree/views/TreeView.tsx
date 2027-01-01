import { type FocusEvent, type ReactNode, useMemo, useRef } from "react";

import { KeptSelection } from "../../../components/KeptSelection";
import type { AssembledTree } from "../assemble";
import { focusedRowOf, type OnRowFocus } from "../focused-row";
import { READING_PAPER } from "../TreeRow";
import { DecisionsView } from "./DecisionsView";
import { PlanView } from "./PlanView";
import { SpecView } from "./SpecView";
import { planEntries } from "./tree-views";
import { VerificationView } from "./VerificationView";
import { type PlanHands, VIEW_ROW, ViewProvider, type ViewStep } from "./view-parts";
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
  readonly onRowFocus?: OnRowFocus | undefined;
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
  onRowFocus,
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
  const told = useRef<string | undefined>(undefined);
  if (view === "plan" && entries.length === 0) return null;
  const onFocus = (event: FocusEvent<HTMLElement>) => {
    const id = event.target.closest(`[${VIEW_ROW}]`)?.getAttribute(VIEW_ROW) ?? undefined;
    if (id === told.current) return;
    told.current = id;
    const row = id === undefined ? undefined : tree.rows.get(id);
    onRowFocus?.(row === undefined ? undefined : focusedRowOf(issueKey, tree, row), event.target);
  };
  const onBlur = (event: FocusEvent<HTMLElement>) => {
    const next = event.relatedTarget;
    if (next instanceof Node && event.currentTarget.contains(next)) return;
    told.current = undefined;
    onRowFocus?.(undefined, next);
  };
  const Drawn = VIEWS[view];
  return (
    <ViewProvider value={hands}>
      <section
        aria-label={VIEW_WORDS.labels[view]}
        className={`@container/view w-full min-w-0 px-2 py-3 @min-[600px]/view:px-4 ${READING_PAPER}`}
        data-conversation-tree=""
        data-tree-view={view}
        onBlur={onRowFocus === undefined ? undefined : onBlur}
        onFocus={onRowFocus === undefined ? undefined : onFocus}
      >
        {children}
        <KeptSelection within="[data-tree-view]">
          <div>
            <Drawn />
          </div>
        </KeptSelection>
      </section>
    </ViewProvider>
  );
}

export default TreeView;
