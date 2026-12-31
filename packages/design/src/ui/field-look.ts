import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";

export const FIELD_LOOK =
  "w-full rounded-md border border-border-strong bg-bg px-2 text-sm text-text placeholder:text-empty-state aria-invalid:border-danger focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus";

export const FIELD_STACK = "flex min-w-0 flex-col gap-1";

export const FIELD_LABEL = "text-xs font-semibold text-text-muted";

export const INPUT_FRAME = `${CONTROL_TARGET} block`;

export const INPUT_LOOK = `relative ${CONTROL_FACE} ${FIELD_LOOK} text-ellipsis`;

/* Chromium keeps the datalist indicator's width in the room an input gives its text even where
   the indicator is not drawn. */
export const INPUT_LIST_LOOK =
  "[&::-webkit-calendar-picker-indicator]:hidden [&::-webkit-calendar-picker-indicator]:w-0";
