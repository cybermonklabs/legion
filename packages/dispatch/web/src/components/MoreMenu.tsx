import { Icon, PaletteScope, ToolbarButton, ToolbarGlyph } from "@legion/design/ui";
import {
  Fragment,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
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
import { bringAnchorIntoSight } from "./panel-room";
import { useTooltips } from "./tooltips";
import { WaitingPanel } from "./WaitingPanel";

const LABEL = "More";

function words({ children, copied, icon, label, refusal }: MoreRowProps): ReactNode {
  return (
    <>
      <ToolbarGlyph glyph={icon} />
      <span className="flex min-w-0 flex-col wrap-anywhere">
        {children ?? label}
        {refusal === undefined ? null : <span className="max-w-56 text-xs">{refusal.words}</span>}
      </span>
      {copied === undefined ? null : (
        <span className="ms-auto shrink-0">
          <Icon name={copied === "copied" ? "check" : "copy"} />
        </span>
      )}
    </>
  );
}

export interface MenuSection {
  readonly children: ReactNode;
  readonly id: string;
  readonly kind: "section";
}

export type MoreMenuProps = {
  readonly actions: readonly (MoreRowProps | MenuSection)[];
  readonly display?: DisplayMenuProps | undefined;
  readonly name?: string;
  readonly size?: ControlSize | undefined;
} & (
  | { readonly onOpenChange: (open: boolean) => void; readonly open: boolean }
  | { readonly onOpenChange?: never; readonly open?: never }
);

export function useMoreMenu({
  actions,
  display,
  name = LABEL,
  onOpenChange,
  open: shown,
  size = "comfortable",
  trigger: outside,
}: MoreMenuProps & { readonly trigger?: RefObject<HTMLButtonElement | null> }) {
  const [ownOpen, setOwnOpen] = useState(false);
  const [entry, setEntry] = useState<MenuEntry>({ row: 0 });
  const isOpen = shown ?? ownOpen;
  const setOpen = onOpenChange ?? setOwnOpen;
  const shut = () => {
    setOpen(false);
    if (display?.open === true) display.onOpenChange(false);
  };
  const displayOpen = useRef(false);
  useLayoutEffect(() => {
    if (display === undefined && displayOpen.current) setOpen(false);
    displayOpen.current = display?.open === true;
  });
  const own = useRef<HTMLButtonElement>(null);
  const trigger = outside ?? own;
  const tooltips = useTooltips();
  const parts = usePanelParts();
  const close = () => {
    shut();
    trigger.current?.focus();
  };
  const open = (row: MenuEntry["row"], byKey: boolean) => {
    if (byKey) bringAnchorIntoSight(trigger.current);
    setEntry({ row });
    setOpen(true);
  };
  const hung = { anchorRef: trigger, label: name };
  const openOnArrow = (event: KeyboardEvent<HTMLButtonElement>) => {
    if ((event.key !== "ArrowDown" && event.key !== "ArrowUp") || inputMethodKey(event)) return;
    event.preventDefault();
    armHeldControl(event.currentTarget);
    open(event.key === "ArrowDown" ? 0 : -1, true);
  };
  const openOnPress = (event: MouseEvent<HTMLButtonElement>) =>
    heldPress(false, () => open(0, event.detail === 0)).onClick(event);
  return {
    button: {
      "aria-expanded": isOpen,
      "aria-haspopup": "menu",
      onClick: isOpen ? close : openOnPress,
      onKeyDown: openOnArrow,
      ref: trigger,
    },
    menu: isOpen ? { actions, display, entry, hung, parts, shut, size, tooltips, trigger } : null,
  } as const;
}

export type MoreMenuFacts = ReturnType<typeof useMoreMenu>["menu"];

export function MorePanel({ menu }: { readonly menu: MoreMenuFacts }): ReactNode {
  if (menu === null) return null;
  const { actions, display, entry, hung, parts, shut, size, tooltips, trigger } = menu;
  if (parts === undefined) return <WaitingPanel {...hung} align="right" onOpenChange={shut} />;
  const { MoreMenuBody, MoreMenuItem, MorePanelItem } = parts;
  const appearance = { Item: MorePanelItem, kind: "item" } as const;
  return (
    <MoreMenuBody {...hung} entry={entry} onClose={shut}>
      {display === undefined ? null : (
        <DisplayMenu {...display} appearance={appearance} size={size} />
      )}
      {actions.map((action) => {
        if ("kind" in action) return <Fragment key={action.id}>{action.children}</Fragment>;
        const { checked, copied, label, id = label, panel, stays = checked !== undefined } = action;
        if (panel !== undefined) {
          return (
            <PanelAction action={action} appearance={appearance} key={label} panel={panel}>
              {words(action)}
            </PanelAction>
          );
        }
        const leave = () => {
          shut();
          trigger.current?.focus({ preventScroll: true });
          if (trigger.current !== null) armHandOff(trigger.current);
        };
        return (
          <Fragment key={id}>
            <MoreMenuItem
              {...action}
              onLeave={stays ? undefined : leave}
              title={tooltips && copied !== undefined ? action.name : undefined}
            >
              {words(action)}
            </MoreMenuItem>
            {copied === undefined ? null : (
              <CopyNote className="block max-w-64 px-2 wrap-anywhere" marked status={copied} />
            )}
          </Fragment>
        );
      })}
    </MoreMenuBody>
  );
}

export function MoreMenu(props: MoreMenuProps): ReactNode {
  const { button, menu } = useMoreMenu(props);
  return (
    <>
      <ToolbarButton
        {...button}
        data-control={CONTROL.moreMenu}
        glyph="dots"
        glyphOnly
        label={props.name ?? LABEL}
        size={props.size ?? "comfortable"}
      />
      <PaletteScope name={null}>
        <MorePanel menu={menu} />
      </PaletteScope>
    </>
  );
}
