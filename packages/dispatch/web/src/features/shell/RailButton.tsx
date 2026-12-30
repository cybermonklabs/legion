import type { ReactNode } from "react";

import { kbdHint, railHoverBg, railHoverText, railSecondaryText } from "../../theme/shell-classes";
import { IS_MAC, keyTokens } from "./key-text";
import { ariaKeyshortcuts, useActionKeys } from "./keymap";
import type { KeymapActionId } from "./keymap-catalogue";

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
  className,
  label,
  onOpen,
}: {
  action: KeymapActionId;
  className: string;
  label: string;
  onOpen: () => void;
}): ReactNode {
  const keys = useActionKeys(action);
  return (
    <button
      aria-keyshortcuts={ariaKeyshortcuts(keys) || undefined}
      className={`${className} flex min-h-11 w-full items-center justify-between rounded-lg px-3 text-left text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
      onClick={onOpen}
      type="button"
    >
      <span>{label}</span>
      {keys.length === 0 ? null : (
        <span className="flex items-center gap-1">
          {keys.map((key) => (
            <kbd
              className={`inline-flex min-h-5 items-center rounded-md px-1 text-xs font-medium ${kbdHint}`}
              key={key}
            >
              {railText(key)}
            </kbd>
          ))}
        </span>
      )}
    </button>
  );
}
