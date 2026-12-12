import { Button } from "@legion/design";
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
    <Button
      className={`mt-4 min-h-[var(--size-touch-target)] rounded-control border px-3 py-2 type-body font-medium refused:cursor-not-allowed refused:opacity-50 ${borderDefault} ${linkText} ${linkHoverText}`}
      held={fetching}
      onPress={onFetch}
    >
      {fetching ? "Loading…" : "Show more"}
    </Button>
  );
}
