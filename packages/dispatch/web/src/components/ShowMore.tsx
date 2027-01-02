import { Button } from "@legion/design/ui";
import type { ReactNode, Ref } from "react";

import { armHeldClick, useReadPress } from "./held-press";
import type { PageWords } from "./tooltips";

interface MoreWords {
  readonly show_more: string;
  readonly show_more_left: string;
}

export interface ListMoreValue {
  readonly held: boolean;
  readonly heldWords?: string;
  readonly left: number | undefined;
  readonly onMore: () => void;
  readonly words: MoreWords & Partial<Pick<PageWords, "authorText" | "pageChrome">>;
}

export function ListMoreControl({
  className = "",
  marks,
  more,
  ref,
}: {
  className?: string;
  marks?: Readonly<Record<string, string>>;
  more: ListMoreValue | null;
  ref?: Ref<HTMLButtonElement>;
}): ReactNode {
  if (more === null) return null;
  return (
    <div className={`w-full ${className}`}>
      <Button
        {...more.words.pageChrome}
        {...marks}
        onClick={(event) => {
          armHeldClick(event);
          more.onMore();
        }}
        pending={more.held}
        presentation="show-more"
        ref={ref}
        type="button"
        variant="inline"
      >
        {more.held && more.heldWords !== undefined ? (
          more.heldWords
        ) : (
          <ShowMoreLabel words={more.words}>
            {more.left === undefined ? undefined : (
              <span {...more.words.authorText}>{more.left}</span>
            )}
          </ShowMoreLabel>
        )}
      </Button>
    </div>
  );
}

export function ShowMoreLabel({
  children,
  words,
}: {
  children: ReactNode;
  words: MoreWords;
}): ReactNode {
  return (
    <span>
      {words.show_more}
      {children === undefined ? null : (
        <>
          {" ("}
          {children} {words.show_more_left})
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
  onFetch: () => Promise<unknown>;
}): ReactNode {
  const { onClick } = useReadPress(fetching, onFetch);
  if (!hasMore) {
    return null;
  }
  return (
    <div className="mt-4">
      <Button onClick={onClick} pending={fetching}>
        {fetching ? "Loading…" : "Show more"}
      </Button>
    </div>
  );
}
