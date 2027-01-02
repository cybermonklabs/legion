import { Button, type IconName } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";

import { ariaKeyshortcuts, MOD_KEY_LABEL, useActionKeys } from "../../hooks/keymap";
import type { KeymapActionId } from "../../hooks/keymap-catalogue";

function railText(key: string): string {
  return key
    .trim()
    .split(/\s+/)
    .map((combo) => {
      const parts = combo.split("+");
      const last = parts.pop() ?? "";
      if (parts.length === 0) return last;
      const held = parts.map((part) => (part === "$mod" ? MOD_KEY_LABEL : part));
      const named = last.length === 1 ? last.toUpperCase() : last;
      return MOD_KEY_LABEL === "⌘" && parts.every((part) => part === "$mod")
        ? `${held.join("")}${named}`
        : [...held, named].join(" ");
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
  const first = keys[0];
  return (
    <div className="flex flex-col">
      <Tooltip label={label} shortcut={first === undefined ? undefined : railText(first)}>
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
