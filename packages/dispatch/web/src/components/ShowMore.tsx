import type { ReactNode } from "react";

import { borderDefault, linkHoverText, linkText } from "../theme/shell-classes";
import { heldPress } from "./held-press";

export function ShowMore({
  fetching,
  hasMore,
  onFetch,
}: {
  fetching: boolean;
  hasMore: boolean;
  onFetch: () => void;
}): ReactNode {
  if (!hasMore) {
    return null;
  }
  return (
    <button
      className={`mt-4 min-h-11 rounded-lg border px-3 py-2 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${borderDefault} ${linkText} ${linkHoverText}`}
      {...heldPress(fetching, onFetch)}
      type="button"
    >
      {fetching ? "Loading…" : "Show more"}
    </button>
  );
}
