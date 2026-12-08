import { heldPress } from "@legion/design/components/held-press";
import { borderDefault, linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";

/** The button at the foot of an offset-paged list: it reads the next page and says so while that
 *  read is in flight. A list with no next page renders none, so a caller hands it the infinite
 *  query's own two flags and its fetcher and writes no condition of its own. */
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
