import { Button } from "@legion/design/components/Button";
import { kbdHint } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";

/** A rail control that stands for a keyboard binding: its label, then the keys that also run it,
 *  so a person who has not learned the binding can still reach what it opens. It is the
 *  foundation's ghost Button, which the rail's dark surface (`design-dark-surface`) colours.
 *  `className` carries the control's place in the rail (its top margin), which differs per call
 *  site. */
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
    <Button
      aria-keyshortcuts={ariaKeyshortcuts}
      className={`${className} w-full`}
      onClick={onOpen}
      variant="ghost"
    >
      <span className="flex w-full items-center justify-between gap-2">
        <span>{label}</span>
        <kbd className={`rounded-control px-1 type-meta font-medium ${kbdHint}`}>{shortcut}</kbd>
      </span>
    </Button>
  );
}
