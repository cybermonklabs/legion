import { Button } from "@legion/design/ui/compact";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";

export function RailButton({
  ariaKeyshortcuts,
  className,
  label,
  onOpen,
  shortcut,
}: {
  ariaKeyshortcuts: string;
  className: string;
  label: string;
  onOpen: () => void;
  shortcut: string;
}): ReactNode {
  return (
    <div className={`${className} flex flex-col`}>
      <Tooltip label={label} shortcut={shortcut}>
        <Button aria-keyshortcuts={ariaKeyshortcuts} onClick={onOpen} shortcut={shortcut} variant="ghost">
          {label}
        </Button>
      </Tooltip>
    </div>
  );
}
