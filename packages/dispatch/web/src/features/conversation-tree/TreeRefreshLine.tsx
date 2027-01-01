import type { ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { TREE_WORDS } from "./tree-words";

export function TreeRefreshLine({
  failed,
  onRetry,
  retrying,
}: {
  readonly failed: boolean;
  readonly onRetry: () => void;
  readonly retrying: boolean;
}): ReactNode {
  if (!failed) return null;
  return (
    <div data-tree-refresh="">
      <QueryError message={TREE_WORDS.refreshFailed} onRetry={onRetry} retrying={retrying} />
    </div>
  );
}
