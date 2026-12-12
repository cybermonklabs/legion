import { Button } from "@legion/design";
import type { ReactNode } from "react";

/** Only the composer floating over a quote needs a Close button and a title above the field. */
export function ComposerHeader({
  onClose,
  title,
}: {
  readonly onClose: () => void;
  readonly title: string;
}): ReactNode {
  return (
    <div className="flex items-center justify-between gap-3">
      <p className="type-body text-text">{title}</p>
      <Button onClick={onClose} variant="ghost">
        Close
      </Button>
    </div>
  );
}
