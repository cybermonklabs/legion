import { PaletteScope, ToolbarButton } from "@legion/design/ui";
import {
  type ComponentType,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useRef,
} from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  borderDefault,
  pressClearanceCompact,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import type { BarLook } from "./bar-look";
import { CONTROL, type ControlName, type ControlSize, controlPadding } from "./control-names";
import { ARM_ON_PRESS, armHeldControl, armPickFrom, useFocusPlace } from "./focus-place";
import { heldPress } from "./held-press";
import { PanelPopover } from "./PanelPopover";
import { useTooltips } from "./tooltips";

export const PANEL_FRAME = "flex max-h-[min(20rem,var(--available-height))] w-64 flex-col";

const FIELDS_FRAME = "flex w-[294px] flex-col";

export interface BarAppearance {
  readonly kind: "bar";
  readonly look: BarLook;
}

interface ClassAppearance {
  readonly className: string;
  readonly kind: "class";
}

export interface PanelItemProps {
  readonly "aria-describedby"?: string;
  readonly "aria-disabled"?: true;
  readonly "aria-expanded": boolean;
  readonly "aria-haspopup": "dialog";
  readonly "aria-label"?: string;
  readonly children: ReactNode;
  readonly "data-control": ControlName;
  readonly "data-dd-action-name"?: string;
  readonly onClick: (event: MouseEvent<HTMLElement>) => void;
  readonly ref: RefObject<HTMLElement | null>;
}

interface ItemAppearance {
  readonly Item: ComponentType<PanelItemProps>;
  readonly kind: "item";
}

export type PanelTriggerAppearance = BarAppearance | ClassAppearance | ItemAppearance;

export type PanelTriggerFace =
  | { readonly appearance?: BarAppearance; readonly label: string }
  | { readonly appearance?: ClassAppearance | ItemAppearance };

export interface PanelTriggerOptions {
  readonly actionName?: string;
  readonly align?: "left" | "right";
  readonly ariaDisabled?: boolean;
  readonly children: (close: () => void) => ReactNode;
  readonly childrenAtOnce?: boolean;
  readonly control?: ControlName;
  readonly count?: number;
  readonly describedBy?: string;
  readonly focusOnOpen?: boolean;
  readonly fields?: boolean;
  readonly handOffOnPress?: boolean;
  readonly label: ReactNode;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly panelClassName?: string;
  readonly panelLabel?: string;
  readonly size?: ControlSize;
  readonly stacked?: boolean;
  readonly title?: string;
  readonly tooltip?: string;
}

export type PanelTriggerProps = PanelTriggerOptions & PanelTriggerFace;

export function PanelTrigger({
  actionName,
  align = "left",
  appearance,
  ariaDisabled = false,
  children,
  childrenAtOnce = false,
  control = CONTROL.panelTrigger,
  count,
  describedBy,
  fields = false,
  focusOnOpen,
  handOffOnPress = true,
  label,
  onOpenChange,
  open,
  openOnArrow = false,
  panelClassName,
  panelLabel,
  size = "comfortable",
  stacked = false,
  title,
  tooltip,
}: PanelTriggerProps): ReactNode {
  const tooltips = useTooltips();
  const trigger = useRef<HTMLButtonElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => content.current,
    (container) => {
      const panel = container.parentElement;
      return panel instanceof HTMLElement ? panel : null;
    }
  );
  const close = () => {
    const opener = trigger.current;
    onOpenChange(false);
    if (opener === null) return;
    opener.focus();
    armPickFrom(opener);
  };
  const press = heldPress(ariaDisabled, () => onOpenChange(true));
  const pressWhileOpen = () => {
    onOpenChange(false);
    trigger.current?.focus();
  };
  const ownTrigger = `rounded-lg border text-sm font-semibold whitespace-nowrap refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;
  const bar =
    appearance?.kind === "bar" && typeof label === "string"
      ? { ...appearance.look, label }
      : undefined;
  const Item = appearance?.kind === "item" ? appearance.Item : undefined;
  const counted = count !== undefined && count > 0;
  const shared = {
    "aria-describedby": describedBy,
    "aria-disabled": press["aria-disabled"],
    "aria-expanded": open,
    "aria-haspopup": "dialog",
    "aria-label": title,
    "data-control": control,
    "data-dd-action-name": actionName,
    onClick: open ? pressWhileOpen : press.onClick,
    onKeyDown:
      openOnArrow && !open
        ? (event: KeyboardEvent<HTMLButtonElement>) => {
            if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
            if (inputMethodKey(event)) return;
            event.preventDefault();
            if (ariaDisabled) return;
            armHeldControl(event.currentTarget);
            onOpenChange(true);
          }
        : undefined,
    ref: trigger,
  } as const;
  return (
    <>
      {Item !== undefined ? (
        <Item {...shared}>{label}</Item>
      ) : bar === undefined ? (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control for a trigger that passes a class of its own, and for one that passes no look, such as Epic actions; the design package has no part with those looks
        <button
          {...shared}
          className={appearance?.kind === "class" ? appearance.className : ownTrigger}
          title={tooltip ?? title}
          type="button"
        >
          {label}
          {count === undefined ? null : ` · ${count}`}
        </button>
      ) : (
        <ToolbarButton
          {...shared}
          count={count}
          glyph={bar.icon ?? bar.lead}
          glyphOnly={bar.icon !== undefined}
          joined={bar.joined ? "left" : undefined}
          label={bar.label}
          size={size}
          title={tooltip}
          tone={
            bar.filled
              ? "filled"
              : counted || bar.tinted
                ? "tint"
                : fields && open
                  ? "pressed"
                  : "quiet"
          }
        />
      )}
      <PaletteScope name={panelClassName === undefined || tooltips ? null : "page"}>
        <PanelPopover
          align={align}
          anchorRef={trigger}
          childrenAtOnce={childrenAtOnce}
          className={
            panelClassName ??
            (fields
              ? FIELDS_FRAME
              : `${PANEL_FRAME} ${stacked ? `items-start gap-2 p-2 ${pressClearanceCompact}` : ""}`)
          }
          focusOnOpen={focusOnOpen}
          label={title ?? panelLabel ?? (typeof label === "string" ? label : undefined)}
          onOpenChange={onOpenChange}
          open={open}
        >
          {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - where a press can remove a control while the panel stays open, the focus handler records its place and the capture handlers arm its hand-off (`useFocusPlace`, `armOnPress`). A menu whose choice closes it returns focus through close instead. */}
          <div
            className="contents"
            {...(handOffOnPress ? ARM_ON_PRESS : undefined)}
            onFocus={handOffOnPress ? noteFocus : undefined}
            ref={content}
          >
            {open ? children(close) : null}
          </div>
        </PanelPopover>
      </PaletteScope>
    </>
  );
}
