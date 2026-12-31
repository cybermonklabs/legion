import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { heldPress } from "./held-press";

export function StepButton({
  children,
  onClick,
  pending = false,
  refused,
}: {
  readonly children: string;
  readonly onClick: () => void;
  readonly pending?: boolean;
  readonly refused?: string;
}): ReactNode {
  return (
    <Button
      onClick={heldPress(pending || refused !== undefined, onClick).onClick}
      pending={pending}
      refused={refused}
    >
      {children}
    </Button>
  );
}
