import type { ReactNode } from "react";

import { borderDefault, linkHoverText, linkText } from "../theme/shell-classes";
import { heldPress } from "./held-press";

/** The look a list's Show more takes where its caller gives none: a bordered box under the list. */
const LIST_FOOT_LOOK = `mt-4 min-h-11 rounded-lg border px-3 py-2 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${borderDefault} ${linkText} ${linkHoverText}`;

/** The button at the foot of a paged list: it draws or reads the next page and says so while that
 *  read is in flight. A list with no next page renders none, so a caller hands it the infinite
 *  query's own two flags and its fetcher and writes no condition of its own; a list the page
 *  holds whole hands it `fetching` false and the press that draws the next page. Its words are
 *  "Show more" where the caller gives none of its own (`children`: "10 more"), and its look the
 *  bordered box under a page's list where the caller gives none of its own (`className`). */
export function ShowMore({
  children,
  className = LIST_FOOT_LOOK,
  fetching,
  hasMore,
  onFetch,
}: {
  children?: ReactNode;
  className?: string;
  fetching: boolean;
  hasMore: boolean;
  onFetch: () => void;
}): ReactNode {
  if (!hasMore) {
    return null;
  }
  return (
    <button className={className} {...heldPress(fetching, onFetch)} type="button">
      {fetching ? "Loading…" : (children ?? "Show more")}
    </button>
  );
}
