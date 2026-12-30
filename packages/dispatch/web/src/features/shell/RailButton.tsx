import { Button } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";

export function RailButton({
  ariaKeyshortcuts,
  className = "",
  label,
  onOpen,
  shortcut,
}: {
  ariaKeyshortcuts: string;
  className?: string;
  label: string;
  onOpen: () => void;
  shortcut: string;
}): ReactNode {
  return (
    <div
      className={`${className} flex flex-col [&>button]:justify-start [&>button]:border-0 [&>button]:px-2`}
    >
      <Tooltip label={label} shortcut={shortcut}>
        <Button aria-keyshortcuts={ariaKeyshortcuts} onClick={onOpen} variant="ghost">
          {label}
        </Button>
      </Tooltip>
    </div>
  );
}
