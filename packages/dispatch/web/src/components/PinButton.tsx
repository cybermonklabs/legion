import { Icon, PaletteScope, ToggleIconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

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
  const tooltip = tooltips ? (busy ?? title ?? label) : undefined;
  if (!inCard) {
    return (
      <PaletteScope name={tooltips ? null : "page"}>
        <ToggleIconButton
          aria-description={busy}
          icon="pin"
          label={label}
          pressed={pinned}
          quiet={quiet}
          title={tooltip}
          {...press}
        />
      </PaletteScope>
    );
  }
  return (
    // biome-ignore lint/plugin/native-control: in a card's head the pin has the height and the bare face of the head's other ghost controls (design-controls.tsx), 28 px with a mouse and 36 px by touch; the shared ToggleIconButton is a 32 px button with a filled face
    <button
      aria-description={busy}
      aria-label={label}
      className={tooltips ? dsGhostControl : dsPageGhostControl}
      data-card-pin=""
      {...press}
      title={tooltip}
      type="button"
    >
      <Icon filled={pinned} name="pin" />
    </button>
  );
}
