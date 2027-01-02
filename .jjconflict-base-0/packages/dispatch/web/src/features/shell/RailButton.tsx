import { Button, type IconName } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";

export function RailButton({
  ariaKeyshortcuts,
  icon,
  label,
  onOpen,
  shortcut,
}: {
  ariaKeyshortcuts: string;
  icon: IconName;
  label: string;
  onOpen: () => void;
  shortcut: string;
}): ReactNode {
  return (
    <div className="flex flex-col">
      <Tooltip label={label} shortcut={shortcut}>
        <Button aria-keyshortcuts={ariaKeyshortcuts} icon={icon} onClick={onOpen} variant="plain">
          {label}
        </Button>
      </Tooltip>
    </div>
  );
}
