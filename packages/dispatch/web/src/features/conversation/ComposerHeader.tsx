import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";

export function ComposerHeader({
  onClose,
  title,
}: {
  readonly onClose: () => void;
  readonly title: string;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-x-3">
      <p className={`text-sm font-semibold ${textPrimaryOnSurface}`}>{title}</p>
      <div className="-mr-3 ml-auto">
        <Button onClick={onClose} variant="ghost">
          Close
        </Button>
      </div>
    </div>
  );
}
