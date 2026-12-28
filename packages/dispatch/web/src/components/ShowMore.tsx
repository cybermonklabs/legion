import type { ReactNode } from "react";

import { borderDefault, linkHoverText, linkText } from "../theme/shell-classes";
import { type ButtonRead, useReadButton } from "./read-button";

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
    words: { busy: "Loading…", idle: "Show more" },
  });
  if (!hasMore) {
    return null;
  }
  return (
    <button
      className={`mt-4 min-h-11 rounded-lg border px-3 py-2 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${borderDefault} ${linkText} ${linkHoverText}`}
      {...more.props}
      type="button"
    >
      {more.label}
    </button>
  );
}
