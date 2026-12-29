import { Icon, ToggleIconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageInkFill, pageLineBorder, pageMutedText, pageQuietText } from "../theme/shell-classes";
import { heldPress } from "./held-press";
import { useTooltips } from "./tooltips";

export function PinButton({
  busy,
  label,
  onClick,
  pinned,
  quiet = false,
  title,
}: {
  busy?: string;
  label: string;
  onClick: () => void;
  pinned: boolean;
  quiet?: boolean;
  title?: string;
}): ReactNode {
  const press = heldPress(busy !== undefined, onClick);
  if (useTooltips()) {
    return (
      <ToggleIconButton
        aria-description={busy}
        icon="pin"
        label={label}
        pressed={pinned}
        quiet={quiet}
        title={busy ?? title ?? label}
        {...press}
      />
    );
  }
  const resting = quiet
    ? `${pageQuietText} hover:text-page-muted`
    : `${pageLineBorder} ${pageMutedText}`;
  return (
    <button
      aria-description={busy}
      aria-label={label}
      aria-pressed={pinned}
      className={`flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg refused:cursor-not-allowed refused:opacity-50 ${
        quiet ? "" : "md:min-h-8 md:min-w-8"
      } ${pinned ? pageInkFill : resting}`}
      {...press}
      type="button"
    >
      <Icon filled={pinned} name="pin" />
    </button>
  );
}
