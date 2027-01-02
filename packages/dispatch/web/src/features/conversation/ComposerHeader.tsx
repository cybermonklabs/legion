import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";

export function ComposerHeader({
  heading = false,
  onClose,
  title,
}: {
  readonly heading?: boolean;
  readonly onClose: () => void;
  readonly title: string;
}): ReactNode {
  const Title = heading ? "h2" : "p";
  return (
    <div className="flex flex-wrap items-center gap-x-3">
      <Title className={`text-sm font-semibold ${textPrimaryOnSurface}`}>{title}</Title>
      <div className="-mr-3 ml-auto">
        <Button onClick={onClose} variant="ghost">
          Close
        </Button>
      </div>
    </div>
  );
}
