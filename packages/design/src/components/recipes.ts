import { bgTransparent } from "../theme/classes";
import { borderTransparent } from "../theme/shell-classes";

/** Shared visual recipes for component and DOM controls; no interaction engine is imported. */
export const FOCUS_RING_CLASS =
  "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent";
export const FOCUS_RING_INSET_CLASS =
  "focus-visible:outline-2 focus-visible:-outline-offset-4 focus-visible:outline-accent";

export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";

export const BUTTON_BASE_CLASS = `inline-flex items-center justify-center gap-2 rounded-control type-body font-medium select-none cursor-pointer min-h-[var(--size-control-fine)] pointer-coarse:min-h-[var(--size-control-coarse)] aria-disabled:opacity-60 aria-disabled:cursor-default disabled:opacity-60 disabled:cursor-default ${FOCUS_RING_CLASS}`;

const BUTTON_VARIANTS: Record<ButtonVariant, string> = {
  primary: `bg-primary text-on-primary border ${borderTransparent}`,
  secondary: "bg-surface text-text border border-border-strong hover:bg-surface-hover",
  ghost: `${bgTransparent} text-text border ${borderTransparent} hover:bg-surface-hover`,
  danger: "bg-surface text-danger border border-danger hover:bg-surface-hover",
};

export function buttonClassName(
  options: { variant?: ButtonVariant; iconOnly?: boolean; className?: string } = {}
): string {
  const size = options.iconOnly
    ? "min-w-[var(--size-control-fine)] pointer-coarse:min-w-[var(--size-control-coarse)] p-1"
    : "px-2 py-1";
  const own = `${BUTTON_BASE_CLASS} ${BUTTON_VARIANTS[options.variant ?? "ghost"]} ${size}`;
  return options.className ? `${own} ${options.className}` : own;
}

export const POPUP_SURFACE_CLASS =
  "bg-surface text-text border border-border rounded-card shadow-[var(--shadow-popup)] p-1";
export const MENU_LIST_CLASS = `${POPUP_SURFACE_CLASS} flex flex-col gap-1 min-w-0`;
export const MENU_ITEM_CLASS =
  "flex w-full items-center gap-2 rounded-control px-2 py-1 type-body text-text hover:bg-surface-hover data-[highlighted]:bg-surface-hover data-[selected]:font-medium cursor-pointer select-none";
export const FIELD_LABEL_CLASS = "type-meta font-medium text-text-muted";
export const FIELD_INPUT_BASE_CLASS = `rounded-control border border-border-strong bg-bg px-2 py-1 type-body text-text placeholder:text-text-muted ${FOCUS_RING_CLASS}`;
export const FIELD_INPUT_CLASS = `w-full ${FIELD_INPUT_BASE_CLASS}`;
export const FIELD_ERROR_INPUT_CLASS = "border-danger";
export const FIELD_ERROR_TEXT_CLASS = "type-meta text-danger";
export const DIALOG_BACKDROP_CLASS = "fixed inset-0 z-modal bg-backdrop/50";
export const DIALOG_FRAME_CLASS =
  "rounded-card border border-border bg-surface text-text shadow-[var(--shadow-popup)] p-4 flex flex-col gap-3";
export const CHIP_CLASS =
  "inline-flex items-center gap-1 rounded-full border border-border bg-surface px-2 py-1 type-meta text-text";
export const LIST_ROW_CLASS =
  "flex min-w-0 items-center gap-2 rounded-control px-2 py-1 type-body text-text hover:bg-surface-hover data-[highlighted]:bg-surface-hover data-[selected]:font-medium";
export const TABS_LIST_CLASS = "flex min-w-0 items-center gap-2 border-b border-border";
export const TAB_CLASS = `inline-flex items-center justify-center gap-2 border-b-2 ${borderTransparent} px-2 py-1 type-body text-text-muted hover:bg-surface-hover aria-selected:text-text aria-selected:border-accent ${FOCUS_RING_CLASS}`;
export const SEGMENTED_LIST_CLASS =
  "inline-flex items-center gap-1 rounded-control border border-border-strong bg-surface p-1";
export const SEGMENTED_ITEM_CLASS = `inline-flex items-center justify-center gap-2 rounded-control px-2 py-1 type-body text-text hover:bg-surface-hover data-[pressed]:bg-surface-hover data-[pressed]:font-medium ${FOCUS_RING_CLASS}`;
export const TOOLTIP_POPUP_CLASS = `${POPUP_SURFACE_CLASS} type-meta px-2 py-1`;
export const SWITCH_TRACK_CLASS = `relative inline-flex h-6 w-8 shrink-0 items-center rounded-full border border-border-strong bg-surface data-[checked]:bg-primary data-[checked]:border-accent ${FOCUS_RING_CLASS}`;
export const SWITCH_THUMB_CLASS =
  "block size-4 rounded-full bg-text data-[checked]:translate-x-3 data-[checked]:bg-on-primary";
export const CHECKBOX_BOX_CLASS = `inline-flex size-4 shrink-0 items-center justify-center rounded-[var(--size-checkbox-radius)] border border-border-strong bg-bg text-on-primary data-[checked]:bg-primary data-[checked]:border-accent ${FOCUS_RING_CLASS}`;
export const RADIO_RING_CLASS = `inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-strong bg-bg text-accent data-[checked]:border-accent ${FOCUS_RING_CLASS}`;
