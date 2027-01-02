import { PaletteScope, ToolbarButton, ToolbarGlyph } from "@legion/design/ui";
import { type KeyboardEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { type BarActionProps, PanelAction } from "./BarAction";
import { CONTROL, type ControlSize } from "./control-names";
import { DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { armHandOff, armHeldControl } from "./focus-place";
import { heldPress } from "./held-press";
import type { MenuEntry } from "./MoreMenuBody";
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
  const [entry, setEntry] = useState<MenuEntry | null>(null);
  const shut = () => {
    setEntry(null);
    if (display?.open === true) display.onOpenChange(false);
  };
  const displayOpen = useRef(false);
  const displayShown = display !== undefined;
  const displayNowOpen = display?.open === true;
  useLayoutEffect(() => {
    if (!displayShown && displayOpen.current) setEntry(null);
    displayOpen.current = displayNowOpen;
  }, [displayShown, displayNowOpen]);
  const trigger = useRef<HTMLButtonElement>(null);
  const parts = usePanelParts();
  const close = () => {
    shut();
    trigger.current?.focus();
  };
  const place = { anchorRef: trigger, label: LABEL };
  let menu: ReactNode = null;
  if (entry !== null && parts === undefined)
    menu = <WaitingPanel {...place} align="right" onOpenChange={shut} />;
  if (entry !== null && parts !== undefined) {
    const { MoreMenuBody, MoreMenuItem, MorePanelItem } = parts;
    const appearance = { Item: MorePanelItem, kind: "item" } as const;
    menu = (
      <MoreMenuBody {...place} entry={entry} onClose={shut}>
        {display === undefined ? null : (
          <DisplayMenu {...display} appearance={appearance} size={size} />
        )}
        {actions.map((action) => {
          const { checked, label, onPress, panel } = action;
          if (panel !== undefined) {
            return (
              <PanelAction action={action} appearance={appearance} key={label} panel={panel}>
                {words(action)}
              </PanelAction>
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
  const openOnArrow = (event: KeyboardEvent<HTMLButtonElement>) => {
    if ((event.key !== "ArrowDown" && event.key !== "ArrowUp") || inputMethodKey(event)) return;
    event.preventDefault();
    armHeldControl(event.currentTarget);
    setEntry({ row: event.key === "ArrowDown" ? 0 : -1 });
  };
  return (
    <>
      <ToolbarButton
        aria-expanded={entry !== null}
        aria-haspopup="menu"
        data-control={CONTROL.moreMenu}
        glyph="dots"
        glyphOnly
        label={LABEL}
        onClick={entry === null ? heldPress(false, () => setEntry({ row: 0 })).onClick : close}
        onKeyDown={openOnArrow}
        ref={trigger}
        size={size}
      />
      <PaletteScope name={null}>{menu}</PaletteScope>
    </>
  );
}
