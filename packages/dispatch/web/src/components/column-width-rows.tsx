import type { KeyboardEvent, ReactNode } from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { surfaceMutedHoverBg } from "../theme/classes";
import {
  focusVisibleRing,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../theme/shell-classes";
import { focusableIn } from "./focus-place";
import { heldPress } from "./held-press";
import { TruncatedText } from "./TruncatedText";

/**
 * The rows of a Markdown table's **Columns** menu (`ColumnsMenu`'s `rows`): a row for each column
 * with its Narrower, Wider and Default width controls. They load with the table's controls
 * (`MarkdownTableFrame.tsx`, `markdown-table-resting-line.tsx`), apart from the page's first
 * load, which draws a data table's menu of tick boxes alone.
 */

/** Width step (in CSS pixels) shared by Narrower and Wider controls in `ColumnWidthRows`. */
export const COLUMN_WIDTH_STEP = 24;

/** One action button in a column's menu row (narrower, wider, or default width). Held buttons stay
 *  in the Tab order (`aria-disabled`) and ignore presses. */
export interface ColumnsMenuAction {
  readonly disabled?: boolean;
  readonly onPress: () => void;
}

/** One column's row: its label and its width controls. */
export interface ColumnsMenuEntry {
  readonly id: string;
  readonly label: string;
  readonly narrower?: ColumnsMenuAction;
  readonly resetWidth?: ColumnsMenuAction;
  readonly wider?: ColumnsMenuAction;
}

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

/** A row for each of `entries`: the column's label and its width controls. */
export function ColumnWidthRows({
  entries,
}: {
  readonly entries: readonly ColumnsMenuEntry[];
}): ReactNode {
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: delegates arrow-key focus traversal across the menu's native buttons inside `AnchoredPanel`'s dialog; Tab remains native.
    <div className="flex flex-col" onKeyDown={handleMenuArrowKey}>
      {entries.map((entry) => (
        <div
          className={`flex flex-wrap items-center justify-between gap-x-2 gap-y-1 rounded px-2 py-1 ${surfaceMutedHoverBg}`}
          data-columns-menu-entry=""
          key={entry.id}
        >
          <TruncatedText className="min-w-0 text-sm font-medium">{entry.label}</TruncatedText>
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
        </div>
      ))}
    </div>
  );
}
