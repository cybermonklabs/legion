import { Icon, ToggleIconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageInkFill, pageLineBorder, pageMutedText, pageQuietText } from "../theme/shell-classes";
import { dsGhostControl, dsPageGhostControl } from "./design-controls";
import { heldPress } from "./held-press";
import { useTooltips } from "./tooltips";

export function PinButton({
  busy,
  inCard = false,
  label,
  onClick,
  pinned,
  quiet = false,
  title,
}: {
  busy?: string;
  inCard?: boolean;
  label: string;
  onClick: () => void;
  pinned: boolean;
  quiet?: boolean;
  title?: string;
}): ReactNode {
  const press = heldPress(busy !== undefined, onClick);
  const tooltips = useTooltips();
  if (inCard) {
    return (
      <button
        aria-description={busy}
        aria-label={label}
        className={tooltips ? dsGhostControl : dsPageGhostControl}
        data-card-pin=""
        {...press}
        title={tooltips ? (busy ?? title ?? label) : undefined}
        type="button"
      >
        <Icon filled={pinned} name="pin" />
      </button>
    );
  }
  if (tooltips) {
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
