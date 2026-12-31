import { Icon, ToolbarGlyph } from "@legion/design/ui";
import { type KeyboardEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { roveFocus } from "../features/shell/roving";
import { surfaceMutedHoverBg } from "../theme/classes";
import {
  focusVisibleRing,
  secondaryButtonDisabledText,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { type BarActionProps, PanelAction } from "./BarAction";
import { CONTROL, type ControlSize } from "./control-names";
import { DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { armHandOff } from "./focus-place";
import { heldPress } from "./held-press";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

const ITEM = `flex min-h-11 w-full items-center gap-2 rounded px-2 text-left text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${textSecondaryOnCanvas} ${surfaceMutedHoverBg} refused:cursor-not-allowed ${secondaryButtonDisabledText}`;

const ITEM_APPEARANCE: PanelTriggerAppearance = { className: ITEM, kind: "class" };

const ITEMS = '[role="menuitem"], [role="menuitemcheckbox"]';

export function walkMenuItems(event: KeyboardEvent<HTMLElement>): void {
  const { currentTarget: menu, key, target } = event;
  if (key !== "ArrowDown" && key !== "ArrowUp") return;
  if (!(target instanceof HTMLElement) || !menu.contains(target)) return;
  event.preventDefault();
  roveFocus([...menu.querySelectorAll<HTMLElement>(ITEMS)], target, key === "ArrowDown" ? 1 : -1);
}

function words({ label, refusal }: BarActionProps): ReactNode {
  return (
    <span className="flex flex-col">
      {label}
      {refusal === undefined ? null : <span className="text-xs font-normal">{refusal.words}</span>}
    </span>
  );
}

function Item({ action, close }: { action: BarActionProps; close: () => void }): ReactNode {
  const { checked, icon, label, onPress, panel, refusal } = action;
  if (panel !== undefined) {
    return (
      <PanelAction
        action={action}
        appearance={ITEM_APPEARANCE}
        panel={panel}
        role="menuitem"
        shown={
          <>
            <ToolbarGlyph glyph={icon} />
            {words(action)}
          </>
        }
      />
    );
  }
  const described = {
    "aria-describedby": refusal?.id,
    "aria-label": refusal === undefined ? undefined : label,
  };
  if (checked !== undefined) {
    return (
      <button
        aria-checked={checked}
        className={ITEM}
        role="menuitemcheckbox"
        type="button"
        {...described}
        {...heldPress(refusal !== undefined, onPress)}
      >
        <span className={checked ? undefined : "invisible"}>
          <Icon name="check" />
        </span>
        <ToolbarGlyph glyph={icon} />
        {words(action)}
      </button>
    );
  }
  return (
    <button
      className={ITEM}
      role="menuitem"
      type="button"
      {...described}
      {...heldPress(refusal !== undefined, () => {
        close();
        const more = document.activeElement;
        if (more?.getAttribute("data-control") === CONTROL.moreMenu) armHandOff(more);
        onPress();
      })}
    >
      <ToolbarGlyph glyph={icon} />
      {words(action)}
    </button>
  );
}

export interface MoreMenuProps {
  readonly actions: readonly BarActionProps[];
  readonly display?: DisplayMenuProps;
  readonly size?: ControlSize;
}

export function MoreMenu({ actions, display, size = "comfortable" }: MoreMenuProps): ReactNode {
  const [open, setOpen] = useState(false);
  const displayOpen = useRef(false);
  useLayoutEffect(() => {
    if (display === undefined && displayOpen.current) setOpen(false);
    displayOpen.current = display?.open === true;
  });
  return (
    <PanelTrigger
      align="right"
      appearance={{ kind: "bar", look: { icon: "dots" } }}
      control={CONTROL.moreMenu}
      label="More"
      onOpenChange={setOpen}
      open={open}
      size={size}
    >
      {(close) => (
        // biome-ignore lint/plugin/native-control: main's More menu markup; this change only renames its key handler to the shared walkMenuItems
        <div
          aria-label="More"
          className="flex w-full flex-col"
          onKeyDown={walkMenuItems}
          role="menu"
        >
          {display === undefined ? null : (
            <DisplayMenu {...display} appearance={ITEM_APPEARANCE} role="menuitem" size={size} />
          )}
          {actions.map((action) => (
            <Item action={action} close={close} key={action.label} />
          ))}
        </div>
      )}
    </PanelTrigger>
  );
}
