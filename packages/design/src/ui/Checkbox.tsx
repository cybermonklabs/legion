import { Checkbox as BaseCheckbox } from "@base-ui/react/checkbox";
import { useId } from "react";
import { CHOICE } from "./control-size";
import { isHeld } from "./held";
import { usePaletteMark } from "./PaletteScope";
import { isSendKey, passSendKey } from "./send-key";

export type CheckboxProps = Omit<
  BaseCheckbox.Root.Props,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
  readonly labelHidden?: boolean;
  readonly weight?: "normal" | "medium";
};

export function Checkbox({
  label,
  labelHidden = false,
  id,
  onClick,
  onKeyDown,
  weight = "normal",
  ...props
}: CheckboxProps) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  const held = isHeld(props);
  const box = (
    <BaseCheckbox.Root
      {...props}
      {...palette}
      aria-label={labelHidden ? label : props["aria-label"]}
      className="relative inline-flex size-4 shrink-0 items-center justify-center rounded-xs border border-border-choice bg-bg text-on-primary aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary data-[checked]:bg-primary"
      data-checkbox-alone={labelHidden ? "" : undefined}
      data-design-checkbox=""
      data-design-focus=""
      id={controlId}
      nativeButton
      onClick={held ? undefined : onClick}
      onKeyDown={passSendKey<Parameters<NonNullable<typeof onKeyDown>>[0]>((event) => {
        onKeyDown?.(event);
        if (held && event.key === " ") event.currentTarget.blur();
        if (!held || event.key !== "Enter" || isSendKey(event)) return;
        event.preventDefault();
      })}
      readOnly={held}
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
          <path d="m3 8 3 3 7-7" />
        </svg>
      </BaseCheckbox.Indicator>
    </BaseCheckbox.Root>
  );
  if (labelHidden) return box;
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
