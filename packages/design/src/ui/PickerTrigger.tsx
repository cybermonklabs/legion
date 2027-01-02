import type { ComponentPropsWithRef } from "react";
import { COMPACT_SECONDARY } from "./button-look";
import { Icon } from "./Icon";
import { PICKER_TRIGGER } from "./list-row";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type PickerTriggerLook = "field" | "compact";

export type PickerTriggerProps = Omit<
  ComponentPropsWithRef<"button">,
  "className" | "style" | "title" | "type"
> & {
  readonly look?: PickerTriggerLook;
  readonly sizing?: "fill" | "content";
  readonly wordsId?: string | undefined;
  readonly wordsTitle?: string | undefined;
};

const WRAPS = "h-auto! min-h-9 py-1 md:min-h-7";

export function PickerTrigger({
  "aria-disabled": held,
  children,
  disabled = false,
  look = "field",
  onKeyDown,
  sizing = "fill",
  wordsId,
  wordsTitle,
  ...props
}: PickerTriggerProps) {
  const whole = !useTooltipsOn();
  const face =
    look === "compact"
      ? `${COMPACT_SECONDARY} gap-1`
      : `${PICKER_TRIGGER} text-left ${sizing === "fill" ? "w-full" : "max-w-full"} ${whole ? WRAPS : ""}`;
  return (
    <button
      {...props}
      {...usePaletteMark()}
      aria-disabled={disabled || held || undefined}
      className={face}
      data-design-focus=""
      disabled={disabled}
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      <span
        className={`relative min-w-0 grow ${whole ? "wrap-anywhere" : "truncate"}`}
        id={wordsId}
        title={whole ? undefined : wordsTitle}
      >
        {children}
      </span>
      <Icon name="chevron-down" />
    </button>
  );
}
