import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";

export type StandardButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "success-outline"
  | "danger-outline";

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text not-aria-disabled:hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text not-aria-disabled:hover:bg-surface-hover",
  "success-outline":
    "border-callout-success-line bg-transparent text-success not-aria-disabled:hover:bg-surface-hover",
  "danger-outline":
    "border-callout-danger-line bg-transparent text-danger not-aria-disabled:hover:bg-surface-hover",
};

export const PRESSABLE = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60`;

export function isStandard(variant: string): variant is StandardButtonVariant {
  return variant in VARIANT;
}

export function buttonLook(variant: StandardButtonVariant, square: boolean): string {
  return `${PRESSABLE} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} px-3`} gap-2 rounded-md border ${VARIANT[variant]}`;
}
