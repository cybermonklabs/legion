import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useLayoutEffect, useMemo, useState } from "react";

import { standingResultsQuery } from "../../api/queries";
import type { CheckBlock } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { EVENT_FRESH } from "../refs/reference-target";
import { type AssembledTree, assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { TreeRefreshLine } from "./TreeRefreshLine";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { TREE_WORDS } from "./tree-words";
import { useConversationTree } from "./useConversationTree";
import { TreeView, type TreeViewName, type TreeViewProps, type ViewPlan } from "./views/TreeView";
import { VerificationProvider, type ViewTarget } from "./views/verification-hands";
import { VIEW_WORDS } from "./views/view-words";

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
  readonly refreshFailed: boolean;
  readonly retrying: boolean;
  readonly onRetry: () => void;
  readonly checks: readonly CheckBlock[] | undefined;
  readonly resultsFailed: boolean;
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
  hrefOf,
  issueKey,
  maySettle,
  onOpen,
  onResultsRetry,
  onRetry,
  onVerify,
  plan,
  refreshFailed,
  resultsFailed,
  retrying,
  target,
  titles,
  tree,
  verifyHrefOf,
  view,
}: DrawnProps): ReactNode {
  const hands = useMemo(
    () => ({ checks, onVerify, target, unread: resultsFailed, verifyHrefOf }),
    [checks, onVerify, resultsFailed, target, verifyHrefOf]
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
          <TreeRefreshLine failed={refreshFailed} onRetry={onRetry} retrying={retrying} />
          {resultsFailed && view === "verification" ? (
            <div data-view-results-failed="">
              <QueryError message={VIEW_WORDS.resultsFailed} onRetry={onResultsRetry} />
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
    ...EVENT_FRESH,
    enabled: visible && readsResults,
  });
  const resultsAnswered = !readsResults || results.data !== undefined || results.isError;
  const [held, setHeld] = useState(read.nodes);
  if (visible && held !== read.nodes) setHeld(read.nodes);
  const nodes = visible ? read.nodes : held;
  const tree = assembledOnce(nodes);
  const titles = useTreeTitles(issueKey, nodes);
  const drawn = read.first !== undefined && resultsAnswered;
  useLayoutEffect(() => {
    if (drawn) onDrawn?.();
  }, [drawn, onDrawn]);
  if (read.error !== null && read.first === undefined) {
    return (
      <QueryError
        error={read.error}
        message={TREE_WORDS.failed}
        onRetry={read.retry}
        retrying={read.retrying}
      />
    );
  }
  if (read.first === undefined || !resultsAnswered) return null;
  return (
    <DrawnView
      checks={results.data?.checks ?? undefined}
      hrefOf={hrefOf}
      issueKey={issueKey}
      maySettle={!isClosed && read.first.may_settle === true}
      onOpen={onOpen}
      onResultsRetry={() => void results.refetch()}
      onRetry={read.retry}
      onVerify={onVerify}
      plan={plan}
      refreshFailed={read.refreshFailed}
      resultsFailed={readsResults && results.data === undefined}
      retrying={read.refreshFailed && read.retrying}
      target={target}
      titles={titles}
      tree={tree}
      verifyHrefOf={verifyHrefOf}
      view={view}
      visible={visible}
    />
  );
}
