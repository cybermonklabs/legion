import type { ComponentPropsWithRef } from "react";
import { APP_FLOOR_OFF } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

const TEXT_SIZED_BOX =
  "relative block min-w-0 after:invisible after:block after:whitespace-pre-wrap after:break-words after:content-[attr(data-text)_'_']";

const FOCUS = {
  outline: "outline-offset-2 outline-focus focus-visible:outline-2",
  container: "focus-visible:outline-hidden",
} as const;

const APP_FLOORS_OFF = `${APP_FLOOR_OFF} [font:inherit]!`;

export type InlineTextareaProps = Omit<
  ComponentPropsWithRef<"textarea">,
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "defaultValue"
  | "readOnly"
  | "style"
  | "value"
> & {
  readonly focusShownBy: keyof typeof FOCUS;
  readonly label: string;
  readonly value: string;
};

export function InlineTextarea({ focusShownBy, label, ...props }: InlineTextareaProps) {
  return (
    <span className={TEXT_SIZED_BOX} data-text={props.value || props.placeholder}>
      <textarea
        {...props}
        {...usePaletteMark()}
        aria-label={label}
        aria-labelledby={undefined}
        className={`${APP_FLOORS_OFF} ${FOCUS[focusShownBy]} absolute inset-0 size-full resize-none overflow-hidden [text-align:inherit] placeholder:text-empty-state`}
      />
    </span>
  );
}
