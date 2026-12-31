import type { ComponentPropsWithRef } from "react";
import { usePaletteMark } from "./PaletteScope";

type ChoiceMarkType = "checkbox" | "radio";
type ChoiceMarkSize = "regular" | "small";

const LOOK =
  "grid shrink-0 cursor-pointer appearance-none place-content-center border border-border-choice bg-bg checked:border-primary aria-disabled:cursor-default forced-colors:appearance-auto forced-colors:before:hidden";

const SHAPE: Readonly<Record<ChoiceMarkType, string>> = {
  checkbox:
    "rounded-xs before:[clip-path:polygon(23%_46%,37.5%_60%,77%_21%,86%_29%,37.5%_78%,14%_54%)] checked:bg-primary checked:before:bg-on-primary",
  radio: "rounded-full before:rounded-full checked:before:bg-primary",
};

const SIZE: Readonly<
  Record<ChoiceMarkSize, Readonly<Record<ChoiceMarkType, string>> & { readonly box: string }>
> = {
  regular: { box: "mt-0.5 size-4", checkbox: "before:size-3", radio: "before:size-2" },
  small: { box: "mt-1 size-3", checkbox: "before:size-2.5", radio: "before:size-1.5" },
};

export type ChoiceMarkProps = Omit<
  ComponentPropsWithRef<"input">,
  "children" | "className" | "disabled" | "size" | "style" | "type"
> & {
  readonly size?: ChoiceMarkSize;
  readonly type: ChoiceMarkType;
};

export function ChoiceMark({ size = "regular", type, ...props }: ChoiceMarkProps) {
  return (
    <input
      {...props}
      {...usePaletteMark()}
      className={`${LOOK} ${SHAPE[type]} ${SIZE[size].box} ${SIZE[size][type]}`}
      data-design-focus=""
      type={type}
    />
  );
}
