import type { Column } from "@tanstack/react-table";
import { type ChangeEventHandler, type KeyboardEvent, type ReactNode, useState } from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { checkboxAccent, surfaceMutedHoverBg } from "../theme/classes";
import {
  focusVisibleRing,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import { focusableIn } from "./focus-place";
import { heldPress } from "./held-press";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";
import { TruncatedText } from "./TruncatedText";

/** Width step (in CSS pixels) shared by Narrower and Wider controls in `ColumnsMenu`. */
export const COLUMN_WIDTH_STEP = 24;

/** One action button in a column's menu row (narrower, wider, or default width). Held buttons stay
 *  in the Tab order (`aria-disabled`) and ignore presses. */
export interface ColumnsMenuAction {
  readonly disabled?: boolean;
  readonly onPress: () => void;
}

/** Show/hide checkbox state for a column entry. */
export interface ColumnsMenuVisibility {
  readonly checked: boolean;
  readonly onChange: ChangeEventHandler<HTMLInputElement>;
}

/** Plain-value entry rendered by `ColumnsMenu`. Data tables adapt TanStack columns into these;
 *  Markdown tables pass width-action entries directly without building a table model. */
export interface ColumnsMenuEntry {
  readonly id: string;
  readonly label: string;
  readonly narrower?: ColumnsMenuAction;
  readonly resetWidth?: ColumnsMenuAction;
  readonly visibility?: ColumnsMenuVisibility;
  readonly wider?: ColumnsMenuAction;
}

export type ColumnsMenuProps<TData = unknown> = {
  /** How the trigger is drawn (`PanelTriggerAppearance`): in the control bar's look where the bar
   *  draws the menu, quiet. A menu outside any bar is given none and keeps `PanelTrigger`'s own
   *  look. */
  readonly appearance?: PanelTriggerAppearance;
  readonly size?: ControlSize;
} & (
  | {
      /** The table's leaf columns, in the order the menu lists them; the ones the reader may not
       *  hide are left out. */
      readonly columns: readonly Column<TData, unknown>[];
      readonly entries?: undefined;
    }
  | {
      readonly columns?: undefined;
      /** Plain-value entries, one per column, with optional visibility and width controls. */
      readonly entries: readonly ColumnsMenuEntry[];
    }
);

const WIDTH_BUTTON_CLASS = `inline-flex min-h-6 min-w-6 items-center justify-center rounded border px-1.5 text-xs font-medium outline-none focus-visible:ring-2 refused:opacity-40 ${focusVisibleRing} ${surfaceBg} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;

/** Arrow-key traversal inside the open Columns menu panel: ArrowRight/ArrowLeft walk focusable
 *  controls linearly across the panel, while ArrowDown/ArrowUp move to the matching slot in the
 *  next or previous column row (falling back to linear traversal when only one row has controls).
 *  Tab and Shift+Tab remain native. */
function handleMenuArrowKey(event: KeyboardEvent<HTMLDivElement>): void {
  if (inputMethodKey(event) || event.altKey || event.ctrlKey || event.metaKey) return;
  const { key } = event;
  if (key !== "ArrowDown" && key !== "ArrowUp" && key !== "ArrowLeft" && key !== "ArrowRight") {
    return;
  }
  const container = event.currentTarget;
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || !container.contains(active)) return;
  const controls = focusableIn(container);
  const index = controls.indexOf(active);
  if (index === -1 || controls.length <= 1) return;

  event.preventDefault();
  if (key === "ArrowRight" || key === "ArrowLeft") {
    const delta = key === "ArrowRight" ? 1 : -1;
    controls[(index + delta + controls.length) % controls.length]?.focus();
    return;
  }

  const rows = [...container.querySelectorAll<HTMLElement>("[data-columns-menu-entry]")]
    .map((row) => focusableIn(row))
    .filter((rowControls) => rowControls.length > 0);
  if (rows.length <= 1) {
    const delta = key === "ArrowDown" ? 1 : -1;
    controls[(index + delta + controls.length) % controls.length]?.focus();
    return;
  }
  const rowIndex = rows.findIndex((rowControls) => rowControls.includes(active));
  if (rowIndex === -1) return;
  const slotIndex = rows[rowIndex]?.indexOf(active) ?? 0;
  const delta = key === "ArrowDown" ? 1 : -1;
  const targetRow = rows[(rowIndex + delta + rows.length) % rows.length];
  targetRow?.[Math.min(slotIndex, targetRow.length - 1)]?.focus();
}

function WidthActionButton({
  action,
  ariaLabel,
  text,
}: {
  readonly action: ColumnsMenuAction;
  readonly ariaLabel: string;
  readonly text: string;
}): ReactNode {
  return (
    <button
      aria-label={ariaLabel}
      className={WIDTH_BUTTON_CLASS}
      {...heldPress(Boolean(action.disabled), action.onPress)}
      type="button"
    >
      {text}
    </button>
  );
}

/**
 * The one columns menu: a trigger and a panel of column rows (show/hide tick boxes, width step
 * controls, or both). Drawn in a table's control row (`ControlRow`) or toolbar, keeping its own
 * open state.
 */
export function ColumnsMenu<TData = unknown>(props: ColumnsMenuProps<TData>): ReactNode {
  const [open, setOpen] = useState(false);
  const entries: readonly ColumnsMenuEntry[] =
    props.entries ??
    props.columns
      .filter((column) => column.getCanHide())
      .map((column) => ({
        id: column.id,
        label: String(column.columnDef.header),
        visibility: {
          checked: column.getIsVisible(),
          onChange: column.getToggleVisibilityHandler(),
        },
      }));
  return (
    <PanelTrigger
      align="right"
      appearance={props.appearance}
      control={CONTROL.columnsMenu}
      label="Columns"
      onOpenChange={setOpen}
      open={open}
      size={props.size}
    >
      {() => (
        // biome-ignore lint/a11y/noStaticElementInteractions: delegates arrow-key focus traversal across the menu's native buttons and checkboxes inside `AnchoredPanel`'s dialog; Tab remains native.
        <div className="flex flex-col" onKeyDown={handleMenuArrowKey}>
          {entries.map((entry) => {
            const hasWidthActions =
              entry.narrower !== undefined ||
              entry.wider !== undefined ||
              entry.resetWidth !== undefined;
            if (!hasWidthActions && entry.visibility !== undefined) {
              return (
                <label
                  className={`flex items-center gap-2 rounded px-2 py-1 ${surfaceMutedHoverBg}`}
                  data-columns-menu-entry=""
                  key={entry.id}
                >
                  <input
                    checked={entry.visibility.checked}
                    className={checkboxAccent}
                    onChange={entry.visibility.onChange}
                    type="checkbox"
                  />
                  {entry.label}
                </label>
              );
            }
            return (
              <div
                className={`flex flex-wrap items-center justify-between gap-x-2 gap-y-1 rounded px-2 py-1 ${surfaceMutedHoverBg}`}
                data-columns-menu-entry=""
                key={entry.id}
              >
                {entry.visibility !== undefined ? (
                  <label className="flex min-w-0 items-center gap-2">
                    <input
                      checked={entry.visibility.checked}
                      className={checkboxAccent}
                      onChange={entry.visibility.onChange}
                      type="checkbox"
                    />
                    <TruncatedText className="min-w-0">{entry.label}</TruncatedText>
                  </label>
                ) : (
                  <TruncatedText className="min-w-0 text-sm font-medium">
                    {entry.label}
                  </TruncatedText>
                )}
                {hasWidthActions ? (
                  <div className="flex shrink-0 items-center gap-1">
                    {entry.narrower !== undefined ? (
                      <WidthActionButton
                        action={entry.narrower}
                        ariaLabel={`Make ${entry.label} narrower`}
                        text="−"
                      />
                    ) : null}
                    {entry.wider !== undefined ? (
                      <WidthActionButton
                        action={entry.wider}
                        ariaLabel={`Make ${entry.label} wider`}
                        text="+"
                      />
                    ) : null}
                    {entry.resetWidth !== undefined ? (
                      <WidthActionButton
                        action={entry.resetWidth}
                        ariaLabel={`${entry.label} default width`}
                        text="Default"
                      />
                    ) : null}
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>
      )}
    </PanelTrigger>
  );
}
