import { PaletteScope, TextButton, ToolbarButton, XL_CLEARANCE_FOR_28 } from "@legion/design/ui";
import {
  type ComponentType,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useRef,
} from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { textPrimaryOnCanvas } from "../theme/shell-classes";
import type { BarLook } from "./bar-look";
import { CONTROL, type ControlName, type ControlSize } from "./control-names";
import { ARM_ON_PRESS, armHeldControl, useFocusPlace } from "./focus-place";
import { heldPress } from "./held-press";
import { PanelPopover } from "./PanelPopover";
import { useTooltips } from "./tooltips";

export const PANEL_FRAME = "flex max-h-[min(20rem,var(--available-height))] w-64 flex-col";

const FIELDS_FRAME = "flex w-min min-w-[294px] max-w-(--available-width) flex-col";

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

export interface ItemAppearance {
  readonly Item: ComponentType<PanelItemProps>;
  readonly kind: "item";
}

interface TextAppearance {
  readonly kind: "text";
  readonly strong?: string;
}

export type PanelTriggerAppearance =
  | BarAppearance
  | ClassAppearance
  | ItemAppearance
  | TextAppearance;

export type PanelTriggerFace =
  | { readonly appearance?: BarAppearance; readonly count?: number; readonly label: string }
  | { readonly appearance: ClassAppearance | ItemAppearance; readonly count?: undefined }
  | {
      readonly appearance: TextAppearance;
      readonly ariaDisabled?: never;
      readonly count?: undefined;
      readonly label: string;
    };

export interface PanelTriggerOptions {
  readonly actionName?: string;
  readonly align?: "left" | "right";
  readonly ariaDisabled?: boolean;
  readonly children: (close: () => void) => ReactNode;
  readonly childrenAtOnce?: boolean;
  readonly control?: ControlName;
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
    onOpenChange(false);
    trigger.current?.focus();
  };
  const press = heldPress(ariaDisabled, () => onOpenChange(true));
  const pressWhileOpen = () => {
    onOpenChange(false);
    trigger.current?.focus();
  };
  const bar =
    (appearance === undefined || appearance.kind === "bar") && typeof label === "string"
      ? { ...appearance?.look, label }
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
      ) : appearance?.kind === "text" ? (
        <TextButton {...shared} title={tooltip ?? title} tone="inherit" wrap>
          <span className="block min-w-0 truncate underline decoration-dotted underline-offset-2 any-pointer-coarse:h-11 any-pointer-coarse:pt-2">
            {appearance.strong === undefined ? null : (
              <strong className={textPrimaryOnCanvas}>{appearance.strong} </strong>
            )}
            {label}
          </span>
        </TextButton>
      ) : bar === undefined ? (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control for a trigger that passes a class of its own; the design package has no part with that look
        <button
          {...shared}
          className={appearance?.kind === "class" ? appearance.className : undefined}
          title={tooltip ?? title}
          type="button"
        >
          {label}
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
          trailingGlyph={bar.trailing}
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
              : `${PANEL_FRAME} ${stacked ? `items-start gap-2 p-2 ${XL_CLEARANCE_FOR_28}` : ""}`)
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
