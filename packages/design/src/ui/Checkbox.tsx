import { Checkbox as BaseCheckbox } from "@base-ui/react/checkbox";
import { useId } from "react";
import { CHOICE, CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { passSendKey } from "./send-key";

export type CheckboxProps = Omit<
  BaseCheckbox.Root.Props,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
  readonly labelHidden?: boolean;
  readonly touchSlot?: boolean;
  readonly weight?: "normal" | "medium";
};

const TOUCH_SLOT = "inline-flex shrink-0 items-center justify-center any-pointer-coarse:size-11";

export function Checkbox({
  label,
  labelHidden = false,
  id,
  onKeyDown,
  touchSlot = false,
  weight = "normal",
  ...props
}: CheckboxProps) {
  const slotted = labelHidden && touchSlot;
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  const box = (
    <BaseCheckbox.Root
      {...props}
      {...palette}
      aria-label={labelHidden ? label : props["aria-label"]}
      className={`${slotted ? CONTROL_TARGET : "relative"} inline-flex size-4 shrink-0 items-center justify-center rounded-xs border border-border-choice bg-bg text-on-primary disabled:cursor-default disabled:opacity-60 aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary data-[checked]:bg-primary data-[indeterminate]:border-primary data-[indeterminate]:bg-primary`}
      data-checkbox-alone={labelHidden ? "" : undefined}
      data-design-checkbox=""
      data-design-focus=""
      id={controlId}
      nativeButton
      onKeyDown={passSendKey(onKeyDown)}
      render={<button type="button" />}
    >
      <BaseCheckbox.Indicator className="absolute">
        <svg
          aria-hidden="true"
          className="size-3"
          fill="none"
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth={2}
          viewBox="0 0 16 16"
        >
          <path d={props.indeterminate === true ? "M3 8h10" : "m3 8 3 3 7-7"} />
        </svg>
      </BaseCheckbox.Indicator>
    </BaseCheckbox.Root>
  );
  if (labelHidden) return slotted ? <span className={TOUCH_SLOT}>{box}</span> : box;
  return (
    <label
      {...palette}
      className={weight === "medium" ? `${CHOICE} font-medium` : CHOICE}
      htmlFor={controlId}
    >
      {box}
      {label}
    </label>
  );
}
