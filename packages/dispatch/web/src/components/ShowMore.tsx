import { Button } from "@legion/design/ui";
import type { ReactNode, Ref } from "react";
import { type ButtonRead, useReadButton } from "../hooks/read-button";
import { armHeldClick, heldPress } from "./held-press";
import type { PageWords } from "./tooltips";

interface MoreWords {
  readonly loading_more: string;
  readonly show_more: string;
  readonly show_more_left: string;
}

export interface ListMoreValue {
  readonly held: boolean;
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
        data-acts-at-once={undefined}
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
        <ShowMoreLabel held={more.held} words={more.words}>
          {more.left === undefined ? undefined : (
            <span {...more.words.authorText}>{more.left}</span>
          )}
        </ShowMoreLabel>
      </Button>
    </div>
  );
}

export function ShowMoreLabel({
  children,
  held = false,
  words,
}: {
  children: ReactNode;
  held?: boolean;
  words: MoreWords;
}): ReactNode {
  return (
    <span>
      {held ? words.loading_more : words.show_more}
      {children === undefined ? null : (
        <>
          {" ("}
          {children} {words.show_more_left})
        </>
      )}
    </span>
  );
}

const APP_WORDS = { busy: "Loading…", idle: "Show more" };

export function HandingShowMore({
  fetching,
  hasMore,
  onFetch,
}: {
  fetching: boolean;
  hasMore: boolean;
  onFetch: () => void;
}): ReactNode {
  if (!hasMore) return null;
  return (
    <div className="mt-4">
      <Button
        data-acts-at-once={undefined}
        onClick={heldPress(fetching, onFetch).onClick}
        pending={fetching}
      >
        {fetching ? APP_WORDS.busy : APP_WORDS.idle}
      </Button>
    </div>
  );
}

export function ShowMore({
  hasMore,
  onFetch,
  read,
}: {
  hasMore: boolean;
  onFetch: () => void;
  read: ButtonRead;
}): ReactNode {
  const more = useReadButton({
    reads: [read],
    start: onFetch,
    words: APP_WORDS,
  });
  if (!hasMore) {
    return null;
  }
  return (
    <div className="mt-4">
      <Button {...more.props} pending={more.out}>
        {more.label}
      </Button>
    </div>
  );
}
