import { type ReactNode, useMemo } from "react";

import { QueryError } from "../../components/QueryError";
import { assembleTree } from "./assemble";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { TREE_WORDS } from "./tree-words";
import { useConversationTree } from "./useConversationTree";
import { TreeView, type TreeViewName } from "./views/TreeView";

export default function TreeViewTab({
  view,
  issueKey,
  isClosed,
  visible,
  onOpen,
  hrefOf,
}: {
  readonly view: TreeViewName;
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible: boolean;
  readonly onOpen: (rowId: string) => void;
  readonly hrefOf: (rowId: string) => string;
}): ReactNode {
  const read = useConversationTree(issueKey, visible);
  const tree = useMemo(() => assembleTree(read.nodes), [read.nodes]);
  const titles = useTreeTitles(issueKey, read.nodes);
  if (read.error !== null && read.nodes.length === 0) {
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
    <TreeTitlesProvider titles={titles}>
      <TreeView
        hrefOf={hrefOf}
        issueKey={issueKey}
        maySettle={!isClosed && read.first.may_settle === true}
        onOpen={onOpen}
        tree={tree}
        view={view}
      />
    </TreeTitlesProvider>
  );
}
