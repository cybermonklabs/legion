import type { ComponentPropsWithRef } from "react";
import { buttonLook, CARD_HEAD_LOOK, COMPACT_SECONDARY } from "./button-look";
import { APP_HEIGHT_FLOOR_OFF, TOUCH_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { PickerFace, type PickerSizing, usePickerLook } from "./PickerFace";
import { pressOnce } from "./press-once";

export type PickerTriggerLook = "field" | "compact" | "plain" | "bare" | "head";

type OwnLook = Exclude<PickerTriggerLook, "field" | "compact">;

type PickerTriggerShape =
  | {
      readonly look?: "field" | undefined;
      readonly sizing?: PickerSizing | undefined;
      readonly wordsTitle?: string | undefined;
    }
  | {
      readonly look: "compact";
      readonly sizing?: undefined;
      readonly wordsTitle?: string | undefined;
    }
  | {
      readonly look: OwnLook;
      readonly sizing?: undefined;
      readonly wordsTitle?: undefined;
    };

export type PickerTriggerProps = Omit<
  ComponentPropsWithRef<"button">,
  "className" | "style" | "title" | "type"
> &
  PickerTriggerShape & {
    readonly wordsId?: string | undefined;
  };

const OWN_WORDS: Readonly<Record<OwnLook, string>> = {
  plain: `${buttonLook("plain", false)} ${APP_HEIGHT_FLOOR_OFF} min-w-9! justify-center md:min-w-7!`,
  bare: `${TOUCH_TARGET} ${APP_HEIGHT_FLOOR_OFF} inline-flex min-w-0 max-w-full cursor-pointer items-center self-stretch rounded-[inherit] any-pointer-coarse:min-w-11 aria-disabled:cursor-default aria-disabled:opacity-60`,
  head: `${TOUCH_TARGET} ${CARD_HEAD_LOOK} min-w-0 not-aria-disabled:hover:bg-page-hair aria-disabled:cursor-default aria-disabled:opacity-60`,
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
  const field = usePickerLook(sizing);
  const own = look === "field" || look === "compact" ? undefined : OWN_WORDS[look];
  const face = own ?? (look === "compact" ? `${COMPACT_SECONDARY} gap-1` : field);
  return (
    <button
      {...props}
      {...usePaletteMark()}
      aria-disabled={disabled || held || undefined}
      className={face}
      data-design-dense={look === "head" ? "" : undefined}
      data-design-focus=""
      disabled={disabled}
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      {own === undefined ? (
        <PickerFace wordsId={wordsId} wordsTitle={wordsTitle}>
          {children}
        </PickerFace>
      ) : (
        <span className="flex min-w-0 items-center gap-1" id={wordsId}>
          {children}
        </span>
      )}
    </button>
  );
}
