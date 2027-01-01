import type { ComponentPropsWithRef } from "react";
import { CHOICE_LOOK, type ChoiceType } from "./choice-look";
import { usePaletteMark } from "./PaletteScope";

type ChoiceMarkSize = "regular" | "small";

const NATIVE =
  "grid cursor-pointer appearance-none place-content-center forced-colors:appearance-auto forced-colors:before:hidden";

const SIGN: Readonly<Record<ChoiceType, string>> = {
  checkbox:
    "before:[clip-path:polygon(23%_46%,37.5%_60%,77%_21%,86%_29%,37.5%_78%,14%_54%)] checked:before:bg-on-primary",
  radio: "before:rounded-full checked:before:bg-primary",
};

const SIZE: Readonly<
  Record<ChoiceMarkSize, Readonly<Record<ChoiceType, string>> & { readonly box: string }>
> = {
  regular: { box: "mt-0.5 size-4", checkbox: "before:size-3", radio: "before:size-2" },
  small: { box: "mt-1 size-3", checkbox: "before:size-2.5", radio: "before:size-1.5" },
};

export type ChoiceMarkProps = Omit<
  ComponentPropsWithRef<"input">,
  "children" | "className" | "disabled" | "readOnly" | "size" | "style" | "type"
> & {
  readonly size?: ChoiceMarkSize;
  readonly type: ChoiceType;
};

export function ChoiceMark({ size = "regular", type, ...props }: ChoiceMarkProps) {
  return (
    <input
      {...props}
      {...usePaletteMark()}
      className={`${CHOICE_LOOK[type]} ${NATIVE} ${SIGN[type]} ${SIZE[size].box} ${SIZE[size][type]}`}
      data-design-focus=""
      type={type}
    />
  );
}
