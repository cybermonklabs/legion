import { Icon, IconButton, PaletteScope, ToolbarButton, ToolbarGlyph } from "@legion/design/ui";
import {
  Fragment,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { type MoreRowProps, PanelAction } from "./BarAction";
import { CopyNote } from "./CopyNote";
import { CONTROL, type ControlSize } from "./control-names";
import { DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { armHandOff, armHeldControl } from "./focus-place";
import { heldPress } from "./held-press";
import type { MenuEntry } from "./MoreMenuBody";
import { usePanelParts } from "./panel-parts-store";
import { useTooltips } from "./tooltips";
import { WaitingPanel } from "./WaitingPanel";

const LABEL = "More";

function words({ children, copied, icon, label, refusal }: MoreRowProps): ReactNode {
  return (
    <>
      <ToolbarGlyph glyph={icon} />
      <span className="flex flex-col">
        {children ?? label}
        {refusal === undefined ? null : <span className="max-w-56 text-xs">{refusal.words}</span>}
      </span>
      {copied === undefined ? null : (
        <span className="ms-auto">
          <Icon name={copied === "copied" ? "check" : "copy"} />
        </span>
      )}
    </>
  );
}

export interface MoreMenuActions {
  readonly close: () => void;
}

export interface MenuSection {
  readonly children: ReactNode;
  readonly id: string;
  readonly kind: "section";
}

export interface MoreMenuProps {
  readonly actions: readonly (MoreRowProps | MenuSection)[];
  readonly actionsRef?: RefObject<MoreMenuActions | null>;
  readonly display?: DisplayMenuProps;
  readonly name?: string;
  readonly onOpenChange?: (open: boolean) => void;
  readonly place?: "bar" | "head";
  readonly size?: ControlSize;
}

export function MoreMenu({
  actions,
  actionsRef,
  display,
  name = LABEL,
  onOpenChange,
  place = "bar",
  size = "comfortable",
}: MoreMenuProps): ReactNode {
  const [entry, setEntry] = useState<MenuEntry | null>(null);
  const shut = () => {
    setEntry(null);
    onOpenChange?.(false);
    if (display?.open === true) display.onOpenChange(false);
  };
  const displayOpen = useRef(false);
  useLayoutEffect(() => {
    if (display === undefined && displayOpen.current) setEntry(null);
    displayOpen.current = display?.open === true;
  });
  const trigger = useRef<HTMLButtonElement>(null);
  const tooltips = useTooltips();
  const parts = usePanelParts();
  const close = () => {
    shut();
    trigger.current?.focus();
  };
  const open = (row: MenuEntry["row"]) => {
    onOpenChange?.(true);
    setEntry({ row });
  };
  useImperativeHandle(actionsRef, () => ({ close: entry === null ? close : shut }));
  const hung = { anchorRef: trigger, label: name };
  let menu: ReactNode = null;
  if (entry !== null && parts === undefined)
    menu = <WaitingPanel {...hung} align="right" onOpenChange={shut} />;
  if (entry !== null && parts !== undefined) {
    const { MoreMenuBody, MoreMenuItem, MorePanelItem } = parts;
    const appearance = { Item: MorePanelItem, kind: "item" } as const;
    menu = (
      <MoreMenuBody {...hung} entry={entry} onClose={shut}>
        {display === undefined ? null : (
          <DisplayMenu {...display} appearance={appearance} size={size} />
        )}
        {actions.map((action) => {
          if ("kind" in action) return <Fragment key={action.id}>{action.children}</Fragment>;
          const {
            checked,
            copied,
            label,
            id = label,
            onPress,
            panel,
            stays = checked !== undefined,
          } = action;
          if (panel !== undefined) {
            return (
              <PanelAction action={action} appearance={appearance} key={label} panel={panel}>
                {words(action)}
              </PanelAction>
            );
          }
          const pressed = () => {
            shut();
            trigger.current?.focus({ preventScroll: true });
            if (trigger.current !== null) armHandOff(trigger.current);
            onPress();
          };
          return (
            <Fragment key={id}>
              <MoreMenuItem {...action} onPress={stays ? onPress : pressed}>
                {words(action)}
              </MoreMenuItem>
              {copied === undefined ? null : <CopyNote status={copied} />}
            </Fragment>
          );
        })}
      </MoreMenuBody>
    );
  }
  const openOnArrow = (event: KeyboardEvent<HTMLButtonElement>) => {
    if ((event.key !== "ArrowDown" && event.key !== "ArrowUp") || inputMethodKey(event)) return;
    event.preventDefault();
    armHeldControl(event.currentTarget);
    open(event.key === "ArrowDown" ? 0 : -1);
  };
  const own = {
    "aria-expanded": entry !== null,
    "aria-haspopup": "menu" as const,
    onClick: entry === null ? heldPress(false, () => open(0)).onClick : close,
    onKeyDown: openOnArrow,
    ref: trigger,
  };
  return (
    <>
      {place === "head" ? (
        <PaletteScope name={tooltips ? null : "page"}>
          <IconButton
            {...own}
            data-ask-more=""
            icon="more"
            label={name}
            title={tooltips ? name : undefined}
          />
        </PaletteScope>
      ) : (
        <ToolbarButton
          {...own}
          data-control={CONTROL.moreMenu}
          glyph="dots"
          glyphOnly
          label={name}
          size={size}
        />
      )}
      <PaletteScope name={place === "head" ? "page" : null}>{menu}</PaletteScope>
    </>
  );
}
