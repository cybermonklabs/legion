import { memo, type ReactNode, useLayoutEffect, useState } from "react";

import { QueryError } from "../../components/QueryError";
import { type AssembledTree, assembleTree } from "./assemble";
import { TreeRefreshLine } from "./TreeRefreshLine";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { TREE_WORDS } from "./tree-words";
import {
  type ConversationTreeRead,
  treeReadError,
  useConversationTree,
} from "./useConversationTree";
import { TreeView, type TreeViewName, type TreeViewProps, type ViewPlan } from "./views/TreeView";

type TreeRead = Pick<ConversationTreeRead, "issueLenses" | "nodes">;

interface Assembled {
  readonly issueLenses: TreeRead["issueLenses"];
  readonly tree: AssembledTree;
}

const ASSEMBLED = new WeakMap<TreeRead["nodes"], Assembled>();

function assembledOnce({ issueLenses, nodes }: TreeRead): AssembledTree {
  const known = ASSEMBLED.get(nodes);
  if (known !== undefined && known.issueLenses === issueLenses) return known.tree;
  const tree = assembleTree(nodes, issueLenses);
  ASSEMBLED.set(nodes, { issueLenses, tree });
  return tree;
}

interface DrawnProps extends Omit<TreeViewProps, "children"> {
  readonly titles: ReadonlyMap<string, string>;
  readonly visible: boolean;
  readonly refreshError: Error | undefined;
  readonly retrying: boolean;
  readonly onRetry: () => void;
}

function drawnAlready(before: DrawnProps, after: DrawnProps): boolean {
  if (!after.visible) return true;
  const names = Object.keys(after) as (keyof DrawnProps)[];
  return names.every((name) => Object.is(before[name], after[name]));
}

const DrawnView = memo(function DrawnView({
  hrefOf,
  issueKey,
  maySettle,
  onOpen,
  onRetry,
  plan,
  refreshError,
  retrying,
  titles,
  tree,
  view,
}: DrawnProps): ReactNode {
  return (
    <TreeTitlesProvider titles={titles}>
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
      </TreeView>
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
}: {
  readonly view: TreeViewName;
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf: (rowId: string) => string;
  readonly onDrawn?: (() => void) | undefined;
  readonly plan?: ViewPlan;
}): ReactNode {
  const read = useConversationTree(issueKey, visible);
  const [held, setHeld] = useState<TreeRead>(() => ({
    issueLenses: read.issueLenses,
    nodes: read.nodes,
  }));
  if (visible && (held.nodes !== read.nodes || held.issueLenses !== read.issueLenses)) {
    setHeld({ issueLenses: read.issueLenses, nodes: read.nodes });
  }
  const shown = visible ? read : held;
  const { nodes } = shown;
  const tree = assembledOnce(shown);
  const titles = useTreeTitles(issueKey, nodes);
  const drawn = read.first !== undefined;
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
  if (read.first === undefined) return null;
  return (
    <DrawnView
      hrefOf={hrefOf}
      issueKey={issueKey}
      maySettle={!isClosed && read.first.may_settle === true}
      onOpen={onOpen}
      onRetry={read.retry}
      plan={plan}
      refreshError={read.refreshError}
      retrying={read.refreshError !== undefined && read.retrying}
      titles={titles}
      tree={tree}
      view={view}
      visible={visible}
    />
  );
}
