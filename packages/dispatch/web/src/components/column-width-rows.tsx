import { ToolbarButton } from "@legion/design/ui";
import type { KeyboardEvent, ReactNode } from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { surfaceMutedHoverBg } from "../theme/classes";
import { focusableIn } from "./focus-place";
import { heldPress } from "./held-press";
import { TruncatedText } from "./TruncatedText";

export const COLUMN_WIDTH_STEP = 24;

export interface ColumnsMenuAction {
  readonly disabled?: boolean;
  readonly onPress: () => void;
}

export interface ColumnsMenuEntry {
  readonly id: string;
  readonly label: string;
  readonly narrower?: ColumnsMenuAction;
  readonly resetWidth?: ColumnsMenuAction;
  readonly wider?: ColumnsMenuAction;
}

function handleMenuArrowKey(event: KeyboardEvent<HTMLFieldSetElement>): void {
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
    <ToolbarButton
      aria-label={ariaLabel}
      label={text}
      size="compact"
      {...heldPress(Boolean(action.disabled), action.onPress)}
    />
  );
}

export function ColumnWidthRows({
  entries,
}: {
  readonly entries: readonly ColumnsMenuEntry[];
}): ReactNode {
  return (
    <fieldset
      aria-label="Column widths"
      className="flex min-w-0 flex-col"
      onKeyDown={handleMenuArrowKey}
    >
      {entries.map((entry) => (
        <div
          className={`flex flex-wrap items-center justify-between gap-x-2 gap-y-1 rounded-md px-2 py-1 ${surfaceMutedHoverBg}`}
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
    </fieldset>
  );
}
