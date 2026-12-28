import type { ReactNode } from "react";

import { kbdHint, railHoverBg, railHoverText, railSecondaryText } from "../../theme/shell-classes";

export function RailButton({
  ariaKeyshortcuts,
  className,
  icon,
  label,
  onOpen,
  shortcut,
}: {
  ariaKeyshortcuts: string;
  className: string;
  icon?: ReactNode;
  label: string;
  onOpen: () => void;
  shortcut: string;
}): ReactNode {
  return (
    <button
      aria-keyshortcuts={ariaKeyshortcuts}
      className={`${className} flex min-h-11 w-full items-center justify-between rounded-lg px-3 text-left text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
      onClick={onOpen}
      type="button"
    >
      <span className="inline-flex items-center gap-2">
        {icon}
        {label}
      </span>
      <kbd className={`rounded px-1.5 py-0.5 text-xs font-medium ${kbdHint}`}>{shortcut}</kbd>
    </button>
  );
}
