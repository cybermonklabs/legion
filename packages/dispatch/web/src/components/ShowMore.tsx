import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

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
    <div className="mt-4">
      <Button {...more.props} pending={more.out}>
        {more.label}
      </Button>
    </div>
  );
}
