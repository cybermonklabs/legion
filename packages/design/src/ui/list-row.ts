import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";

export const POPUP_SURFACE =
  "max-w-(--available-width) rounded-lg border border-border bg-surface p-1 text-sm text-text shadow-lg";

export const LIST_ROW =
  "flex min-w-0 shrink-0 items-center gap-2 rounded-md px-2 py-1 text-sm text-text any-pointer-coarse:min-h-11 hover:bg-surface-hover data-[highlighted]:bg-surface-hover data-[selected]:font-medium data-[disabled]:opacity-60 data-[disabled]:cursor-default";

export const PART_LINE =
  "border border-border group-hover/option:border-border-strong group-data-[active]/option:border-border-strong";

export const LIST_MARK = "inline-flex size-4 shrink-0 items-center justify-center";
export const CHECK_PATH = "m3 8 3 3 7-7";

export const PICKER_FIELD =
  "min-w-0 rounded-md border border-border-strong bg-bg px-2 text-sm text-text placeholder:text-empty-state";

export const PICKER_TRIGGER = `${CONTROL_FACE} ${CONTROL_TARGET} ${PICKER_FIELD} inline-flex items-center justify-between gap-2 text-left font-normal aria-disabled:cursor-default aria-disabled:opacity-60`;

export const SCROLL_LIST =
  "min-h-0 overflow-y-auto overscroll-contain [background-image:linear-gradient(var(--color-surface)_40%,transparent),linear-gradient(transparent,var(--color-surface)_60%),radial-gradient(farthest-side_at_50%_0%,var(--color-border-strong),transparent),radial-gradient(farthest-side_at_50%_100%,var(--color-border-strong),transparent)] [background-attachment:local,local,scroll,scroll] [background-position:top,bottom,top,bottom] [background-size:100%_1.5rem,100%_1.5rem,100%_0.5rem,100%_0.5rem] bg-no-repeat";

export const MENU_POPUP = `${POPUP_SURFACE} ${SCROLL_LIST} flex max-h-(--available-height) min-w-0 flex-col`;

export const MENU_ROW = `${LIST_ROW} cursor-pointer select-none`;
