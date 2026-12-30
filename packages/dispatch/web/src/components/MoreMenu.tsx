import { PaletteScope, ToolbarButton, ToolbarGlyph } from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { type BarActionProps, PanelAction } from "./BarAction";
import { CONTROL, type ControlSize } from "./control-names";
import { DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { armHandOff } from "./focus-place";
import { heldPress } from "./held-press";
import type { PanelTriggerAppearance } from "./PanelTrigger";
import { usePanelParts } from "./panel-parts-store";
import { WaitingPanel } from "./WaitingPanel";

const LABEL = "More";

function words({ icon, label, refusal }: BarActionProps): ReactNode {
  return (
    <>
      <ToolbarGlyph glyph={icon} />
      <span className="flex flex-col">
        {label}
        {refusal === undefined ? null : <span className="max-w-56 text-xs">{refusal.words}</span>}
      </span>
    </>
  );
}

export interface MoreMenuProps {
  readonly actions: readonly BarActionProps[];
  readonly display?: DisplayMenuProps;
  readonly size?: ControlSize;
}

export function MoreMenu({ actions, display, size = "comfortable" }: MoreMenuProps): ReactNode {
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const parts = usePanelParts();
  const close = () => {
    setOpen(false);
    trigger.current?.focus();
  };
  const place = { anchorRef: trigger, label: LABEL, onOpenChange: setOpen };
  let menu: ReactNode = null;
  if (open && parts === undefined) menu = <WaitingPanel {...place} align="right" />;
  if (open && parts !== undefined) {
    const { MoreMenuBody, MoreMenuItem, MorePanelItem } = parts;
    const appearance: PanelTriggerAppearance = { Item: MorePanelItem, kind: "item" };
    menu = (
      <MoreMenuBody {...place}>
        {display === undefined ? null : (
          <DisplayMenu {...display} appearance={appearance} role="menuitem" size={size} />
        )}
        {actions.map((action) => {
          const { checked, label, onPress, panel } = action;
          if (panel !== undefined) {
            return (
              <PanelAction
                action={action}
                appearance={appearance}
                key={label}
                panel={panel}
                role="menuitem"
                shown={words(action)}
              />
            );
          }
          const pressed = () => {
            close();
            if (trigger.current !== null) armHandOff(trigger.current);
            onPress();
          };
          return (
            <MoreMenuItem
              {...action}
              key={label}
              onPress={checked === undefined ? pressed : onPress}
            >
              {words(action)}
            </MoreMenuItem>
          );
        })}
      </MoreMenuBody>
    );
  }
  return (
    <>
      <ToolbarButton
        aria-expanded={open}
        aria-haspopup="menu"
        data-control={CONTROL.moreMenu}
        glyph="dots"
        glyphOnly
        label={LABEL}
        onClick={open ? close : heldPress(false, () => setOpen(true)).onClick}
        ref={trigger}
        size={size}
      />
      <PaletteScope name={null}>{menu}</PaletteScope>
    </>
  );
}
