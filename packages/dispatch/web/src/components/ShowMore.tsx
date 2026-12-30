import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { useReadPress } from "./held-press";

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
