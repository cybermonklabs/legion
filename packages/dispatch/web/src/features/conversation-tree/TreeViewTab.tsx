import type { CheckBlock } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { canReadAgain } from "../../api/client";
import { standingResultsQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { type AssembledTree, assembleTree } from "./assemble";
import { useChildStanding } from "./child-standing";
import type { ConversationNode } from "./conversation-wire";
import { TreeRefreshLine } from "./TreeRefreshLine";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { TREE_WORDS } from "./tree-words";
import { treeReadError, useConversationTree } from "./useConversationTree";
import { TreeView, type TreeViewName, type TreeViewProps, type ViewPlan } from "./views/TreeView";
import type { ChildChecks } from "./views/tree-views";
import { VerificationProvider, type ViewTarget } from "./views/verification-hands";
import { VIEW_WORDS } from "./views/view-words";

export type { ViewTarget };

const ASSEMBLED = new WeakMap<readonly ConversationNode[], AssembledTree>();

function assembledOnce(nodes: readonly ConversationNode[]): AssembledTree {
  const known = ASSEMBLED.get(nodes);
  if (known !== undefined) return known;
  const tree = assembleTree(nodes);
  ASSEMBLED.set(nodes, tree);
  return tree;
}

interface DrawnProps extends Omit<TreeViewProps, "children"> {
  readonly titles: ReadonlyMap<string, string>;
  readonly visible: boolean;
  readonly refreshError: Error | undefined;
  readonly retrying: boolean;
  readonly onRetry: () => void;
  readonly checks: readonly CheckBlock[] | undefined;
  readonly childChecks: ChildChecks | undefined;
  readonly loading: boolean;
  readonly unread: boolean;
  readonly resultsError: Error | undefined;
  readonly onResultsRetry: () => void;
  readonly target: ViewTarget | undefined;
  readonly verifyHrefOf: ((statementId: string) => string) | undefined;
  readonly onVerify: ((statementId: string) => void) | undefined;
}

function drawnAlready(before: DrawnProps, after: DrawnProps): boolean {
  if (!after.visible) return true;
  const names = Object.keys(after) as (keyof DrawnProps)[];
  return names.every((name) => Object.is(before[name], after[name]));
}

const DrawnView = memo(function DrawnView({
  checks,
  childChecks,
  hrefOf,
  issueKey,
  loading,
  maySettle,
  onOpen,
  onResultsRetry,
  onRetry,
  onVerify,
  plan,
  refreshError,
  resultsError,
  retrying,
  target,
  titles,
  tree,
  unread,
  verifyHrefOf,
  view,
}: DrawnProps): ReactNode {
  const hands = useMemo(
    () => ({ checks, childChecks, loading, onVerify, target, unread, verifyHrefOf }),
    [checks, childChecks, loading, onVerify, unread, target, verifyHrefOf]
  );
  return (
    <TreeTitlesProvider titles={titles}>
      <VerificationProvider value={hands}>
        <TreeView
          hrefOf={hrefOf}
          issueKey={issueKey}
          maySettle={maySettle}
          onOpen={onOpen}
          plan={plan}
          tree={tree}
          view={view}
        >
          <TreeRefreshLine error={refreshError} onRetry={onRetry} retrying={retrying} />
          {resultsError !== undefined ? (
            <div data-view-results-failed="">
              <QueryError
                error={resultsError}
                message={VIEW_WORDS.resultsFailed}
                onRetry={onResultsRetry}
              />
            </div>
          ) : null}
        </TreeView>
      </VerificationProvider>
    </TreeTitlesProvider>
  );
}, drawnAlready);

export default function TreeViewTab({
  view,
  issueKey,
  isClosed,
  visible,
  onOpen,
  hrefOf,
  onDrawn,
  plan,
  target,
  verifyHrefOf,
  onVerify,
}: {
  readonly view: TreeViewName;
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf: (rowId: string) => string;
  readonly onDrawn?: (() => void) | undefined;
  readonly plan?: ViewPlan;
  readonly target?: ViewTarget | undefined;
  readonly verifyHrefOf?: ((statementId: string) => string) | undefined;
  readonly onVerify?: ((statementId: string) => void) | undefined;
}): ReactNode {
  const read = useConversationTree(issueKey, visible);
  const readsResults = view === "verification" || view === "spec";
  const results = useQuery({
    ...standingResultsQuery(issueKey, true),
    enabled: visible && readsResults,
  });
  const [held, setHeld] = useState(read.nodes);
  if (visible && held !== read.nodes) setHeld(read.nodes);
  const nodes = visible ? read.nodes : held;
  const tree = assembledOnce(nodes);
  const children = useChildStanding(tree, issueKey, readsResults, visible && readsResults);
  const ownError = readsResults && results.isError ? (results.error ?? undefined) : undefined;
  const failures = ownError === undefined ? children.errors : [ownError, ...children.errors];
  const resultsError = failures.find(canReadAgain) ?? failures[0];
  const ownWaits = readsResults && results.data === undefined && ownError === undefined;
  const [childrenRead, setChildrenRead] = useState<string>();
  if (!ownWaits && !children.pending && childrenRead !== issueKey) setChildrenRead(issueKey);
  const resultsAnswered =
    view !== "verification" || (!ownWaits && (!children.pending || childrenRead === issueKey));
  const titles = useTreeTitles(issueKey, nodes);
  const drawn = read.first !== undefined && resultsAnswered;
  useLayoutEffect(() => {
    if (drawn) onDrawn?.();
  }, [drawn, onDrawn]);
  if (read.error !== null && read.first === undefined) {
    return (
      <QueryError
        error={treeReadError(read.error)}
        message={TREE_WORDS.failed}
        onRetry={read.retry}
        retrying={read.retrying}
      />
    );
  }
  if (read.first === undefined || !resultsAnswered) return null;
  return (
    <DrawnView
      checks={ownError === undefined ? (results.data?.checks ?? undefined) : undefined}
      childChecks={children.checks}
      hrefOf={hrefOf}
      issueKey={issueKey}
      loading={ownWaits}
      maySettle={!isClosed && read.first.may_settle === true}
      onOpen={onOpen}
      onResultsRetry={() => {
        if (ownError !== undefined && canReadAgain(ownError)) void results.refetch();
        children.retry();
      }}
      onRetry={read.retry}
      onVerify={onVerify}
      plan={plan}
      refreshError={read.refreshError}
      resultsError={resultsError}
      retrying={read.refreshError !== undefined && read.retrying}
      target={target}
      titles={titles}
      tree={tree}
      unread={ownError !== undefined}
      verifyHrefOf={verifyHrefOf}
      view={view}
      visible={visible}
    />
  );
}
