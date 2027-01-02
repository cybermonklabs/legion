import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { focusOwnStop } from "../lib/focusable";

export function JumpToLatest({
  fresh,
  jump,
}: {
  readonly fresh: number;
  readonly jump: () => HTMLElement | null;
}): ReactNode {
  return (
    <div className="pointer-events-auto rounded-md shadow-lg">
      <Button
        {...(fresh === 0 ? {} : { count: { unit: "new", value: `${fresh}` } })}
        data-testid="jump-to-latest"
        onClick={() => {
          const latest = jump();
          if (latest !== null) focusOwnStop(latest);
        }}
        variant="primary"
      >
        Jump to latest
      </Button>
    </div>
  );
}
