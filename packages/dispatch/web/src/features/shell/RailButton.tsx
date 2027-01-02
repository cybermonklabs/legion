import { Button, type IconName } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";
import { IS_MAC, keyTokens } from "../../hooks/key-text";
import { ariaKeyshortcuts, useActionKeys } from "../../hooks/keymap";
import type { KeymapActionId } from "../../hooks/keymap-catalogue";

function railText(key: string): string {
  return keyTokens(key)
    .map(({ parts }) => {
      const last = parts.at(-1) ?? "";
      const modifiers = parts.slice(0, -1);
      if (modifiers.length === 0) return last;
      return [...modifiers, last.length === 1 ? last.toUpperCase() : last].join(IS_MAC ? "" : " ");
    })
    .join(" ");
}

export function RailButton({
  action,
  icon,
  label,
  onOpen,
}: {
  action: KeymapActionId;
  icon: IconName;
  label: string;
  onOpen: () => void;
}): ReactNode {
  const keys = useActionKeys(action);
  const shortcut = keys.length === 0 ? undefined : keys.map(railText).join(" / ");
  return (
    <div className="flex flex-col">
      <Tooltip label={label} shortcut={shortcut}>
        <Button
          aria-keyshortcuts={ariaKeyshortcuts(keys) || undefined}
          icon={icon}
          onClick={onOpen}
          variant="plain"
        >
          {label}
        </Button>
      </Tooltip>
    </div>
  );
}
