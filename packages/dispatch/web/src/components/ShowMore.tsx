import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { borderDefault, linkHoverText, linkText } from "../theme/shell-classes";
import { armHeldClick, heldPress } from "./held-press";
import type { PageWords } from "./tooltips";

interface MoreWords {
  readonly show_more: string;
  readonly show_more_left: string;
}

export interface ListMoreValue {
  readonly held: boolean;
  readonly left: number | undefined;
  readonly onMore: () => void;
  readonly words: MoreWords & Pick<PageWords, "authorText" | "pageChrome">;
}

export function ListMoreControl({
  className = "",
  more,
}: {
  className?: string;
  more: ListMoreValue | null;
}): ReactNode {
  if (more === null) return null;
  return (
    <div className={`w-full ${className}`}>
      <Button
        {...more.words.pageChrome}
        onClick={(event) => {
          armHeldClick(event);
          more.onMore();
        }}
        pending={more.held}
        presentation="show-more"
        type="button"
        variant="inline"
      >
        <ShowMoreLabel
          count={
            more.left === undefined ? undefined : (
              <span {...more.words.authorText}>{more.left}</span>
            )
          }
          words={more.words}
        />
      </Button>
    </div>
  );
}

export function ShowMoreLabel({ count, words }: { count: ReactNode; words: MoreWords }): ReactNode {
  return (
    <span>
      {words.show_more}
      {count === undefined ? null : (
        <>
          {" ("}
          {count} {words.show_more_left})
        </>
      )}
    </span>
  );
}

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
