import { type ReactNode, useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { borderDefault, card, surfaceMutedBg, textSecondaryOnCanvas } from "../theme/shell-classes";
import { AnchoredPanel } from "./AnchoredPanel";
import { type BarLook, type BarTone, badged, barButton } from "./bar-look";
import { CONTROL, type ControlName, type ControlSize, controlPadding } from "./control-names";
import { ARM_ON_PRESS, armHeldControl, movePageFocus, useFocusPlace } from "./focus-place";
import { heldPress } from "./held-press";

export const PANEL_FRAME =
  "flex max-h-[min(20rem,calc(100dvh-16px))] w-64 max-w-[calc(100vw-16px)] flex-col overflow-y-auto rounded-lg border shadow-lg";

export const FIELDS_FRAME =
  "flex max-h-[calc(100dvh-16px)] w-[294px] max-w-[calc(100vw-16px)] flex-col overflow-y-auto rounded-lg border p-1 shadow-lg";

export type PanelTriggerAppearance =
  | { readonly kind: "bar"; readonly look: BarLook }
  | { readonly kind: "class"; readonly className: string };

export interface PanelTriggerProps {
  readonly actionName?: string;
  readonly align?: "left" | "right";
  readonly appearance?: PanelTriggerAppearance;
  readonly ariaDisabled?: boolean;
  readonly children: (close: () => void) => ReactNode;
  readonly control?: ControlName;
  readonly count?: number;
  readonly describedBy?: string;
  readonly focusOnOpen?: boolean;
  readonly fields?: boolean;
  readonly handOffOnPress?: boolean;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly label: ReactNode;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly panelClassName?: string;
  readonly panelLabel?: string;
  readonly pressClosesToTrigger?: boolean;
  readonly role?: "menuitem";
  readonly size?: ControlSize;
  readonly stacked?: boolean;
  readonly title?: string;
  readonly tooltip?: string;
}

export function PanelTrigger({
  actionName,
  align = "left",
  appearance,
  ariaDisabled = false,
  children,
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
  pressClosesToTrigger = false,
  role,
  size = "comfortable",
  stacked = false,
  title,
  tooltip,
}: PanelTriggerProps): ReactNode {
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
    if (trigger.current !== null) movePageFocus(trigger.current);
  };
  const press = heldPress(ariaDisabled, () => onOpenChange(true));
  const pressWhileOpen = pressClosesToTrigger ? close : () => onOpenChange(false);
  const ownTrigger = `rounded-lg border text-sm font-semibold whitespace-nowrap refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;
  const look = appearance?.kind === "bar" ? appearance.look : undefined;
  const counted = count !== undefined && count > 0;
  const glyph = look?.icon;
  const name =
    title ??
    (glyph === undefined || typeof label !== "string"
      ? undefined
      : counted
        ? `${label} · ${count}`
        : label);
  let face: ReactNode;
  if (look === undefined) {
    face = (
      <>
        {label}
        {count === undefined ? null : ` · ${count}`}
      </>
    );
  } else if (glyph !== undefined) {
    face = badged(glyph, count);
  } else {
    face = (
      <>
        {label}
        {counted ? ` · ${count}` : null}
      </>
    );
  }
  const tone: BarTone =
    look?.filled === true ? "filled" : counted ? "tint" : fields && open ? "pressed" : "quiet";
  const corners = look?.joined === true ? "rounded-l-lg" : "rounded-lg";
  const className =
    look !== undefined
      ? barButton(size, tone, glyph !== undefined, corners)
      : appearance?.kind === "class"
        ? appearance.className
        : ownTrigger;
  return (
    <>
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-describedby={describedBy}
        aria-disabled={press["aria-disabled"]}
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={name}
        className={className}
        data-control={control}
        data-dd-action-name={actionName}
        onClick={open ? pressWhileOpen : press.onClick}
        onKeyDown={
          openOnArrow && !open
            ? (event) => {
                if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
                if (inputMethodKey(event)) return;
                event.preventDefault();
                if (ariaDisabled) return;
                armHeldControl(event.currentTarget);
                onOpenChange(true);
              }
            : undefined
        }
        ref={trigger}
        role={role}
        title={tooltip ?? name}
        type="button"
      >
        {face}
      </button>
      {open ? (
        <AnchoredPanel
          align={align}
          anchorRef={trigger}
          className={
            panelClassName ??
            (fields
              ? `${FIELDS_FRAME} text-sm font-normal ${card}`
              : `${PANEL_FRAME} text-sm font-normal ${stacked ? "items-start gap-2 p-2" : "p-1"} ${card}`)
          }
          focusOnOpen={focusOnOpen}
          label={title ?? panelLabel ?? (typeof label === "string" ? label : undefined)}
          onDismiss={() => onOpenChange(false)}
          role="dialog"
        >
          {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - where a press can remove a control while the panel stays open, the focus handler records its place and the capture handlers arm its hand-off (`useFocusPlace`, `armOnPress`). A menu whose choice closes it returns focus through close instead. */}
          <div
            className="contents"
            {...(handOffOnPress ? ARM_ON_PRESS : undefined)}
            onFocus={handOffOnPress ? noteFocus : undefined}
            ref={content}
          >
            {children(close)}
          </div>
        </AnchoredPanel>
      ) : null}
    </>
  );
}
