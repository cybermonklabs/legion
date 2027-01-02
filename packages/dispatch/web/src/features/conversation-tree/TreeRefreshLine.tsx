import type { ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { TREE_WORDS } from "./tree-words";
import { treeReadError } from "./useConversationTree";

export function TreeRefreshLine({
  error,
  onRetry,
  retrying,
}: {
  readonly error: Error | undefined;
  readonly onRetry: () => void;
  readonly retrying: boolean;
}): ReactNode {
  if (error === undefined) return null;
  return (
    <div data-tree-refresh="">
      <QueryError
        error={treeReadError(error)}
        message={TREE_WORDS.refreshFailed}
        onRetry={onRetry}
        retrying={retrying}
      />
    </div>
  );
}
