import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useLayoutEffect, useState } from "react";

import { whoAmIQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { type AssembledTree, assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { TreeRefreshLine } from "./TreeRefreshLine";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { TREE_WORDS } from "./tree-words";
import { useConversationTree } from "./useConversationTree";
import { TreeView, type TreeViewName, type TreeViewProps, type ViewPlan } from "./views/TreeView";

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
  reader,
  refreshFailed,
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
        reader={reader}
        tree={tree}
        view={view}
      >
        <TreeRefreshLine failed={refreshFailed} onRetry={onRetry} retrying={retrying} />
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
  const [held, setHeld] = useState(read.nodes);
  if (visible && held !== read.nodes) setHeld(read.nodes);
  const nodes = visible ? read.nodes : held;
  const tree = assembledOnce(nodes);
  const titles = useTreeTitles(issueKey, nodes);
  const reader = useQuery(whoAmIQuery()).data?.login;
  const drawn = read.first !== undefined;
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
  if (read.first === undefined) return null;
  return (
    <DrawnView
      hrefOf={hrefOf}
      issueKey={issueKey}
      maySettle={!isClosed && read.first.may_settle === true}
      onOpen={onOpen}
      onRetry={read.retry}
      plan={plan}
      reader={reader}
      refreshFailed={read.refreshFailed}
      retrying={read.refreshFailed && read.retrying}
      titles={titles}
      tree={tree}
      view={view}
      visible={visible}
    />
  );
}
