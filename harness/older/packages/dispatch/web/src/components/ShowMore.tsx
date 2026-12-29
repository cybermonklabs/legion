import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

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
    <div className="mt-4">
      <Button onClick={heldPress(fetching, onFetch).onClick} pending={fetching}>
        {fetching ? "Loading…" : "Show more"}
      </Button>
    </div>
  );
}
