import type { ComponentPropsWithRef } from "react";
import { buttonLook, COMPACT_SECONDARY } from "./button-look";
import { APP_HEIGHT_FLOOR_OFF, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import { PICKER_TRIGGER } from "./list-row";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type PickerTriggerLook = "field" | "compact" | "plain" | "bare" | "head" | "head-tight";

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

const HEAD =
  "ds-control inline-flex h-7 min-w-0 shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium not-aria-disabled:hover:bg-page-hair aria-disabled:cursor-not-allowed aria-disabled:not-data-palette:text-ink-disabled aria-disabled:data-palette:text-page-quiet pointer-coarse:h-9";

const OWN_WORDS: Readonly<Partial<Record<PickerTriggerLook, string>>> = {
  plain: `${buttonLook("plain", false)} ${APP_HEIGHT_FLOOR_OFF} min-w-9! justify-center md:min-w-7!`,
  bare: `${CONTROL_TARGET} ${APP_HEIGHT_FLOOR_OFF} inline-flex min-w-0 max-w-full cursor-pointer items-center self-stretch rounded-[inherit] any-pointer-coarse:min-w-11 aria-disabled:cursor-default aria-disabled:opacity-60`,
  head: HEAD,
  "head-tight": `${HEAD} @max-card-head-tight/askhead:min-w-7 @max-card-head-tight/askhead:justify-center @max-card-head-tight/askhead:px-1`,
};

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
  const own = OWN_WORDS[look];
  const face =
    own ??
    (look === "compact"
      ? `${COMPACT_SECONDARY} gap-1`
      : `${PICKER_TRIGGER} text-left ${sizing === "fill" ? "w-full" : "max-w-full"} ${whole ? WRAPS : ""}`);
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
        className={
          own === undefined
            ? `min-w-0 grow ${whole ? "wrap-anywhere" : "truncate"}`
            : "flex min-w-0 items-center"
        }
        id={wordsId}
        title={whole || own !== undefined ? undefined : wordsTitle}
      >
        {children}
      </span>
      {own === undefined ? <Icon name="chevron-down" /> : null}
    </button>
  );
}
