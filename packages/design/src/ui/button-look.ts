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
    "border-callout-success-line bg-transparent text-success not-aria-disabled:hover:bg-surface-hover not-aria-disabled:hover:text-success-hover",
  "danger-outline":
    "border-callout-danger-line bg-transparent text-danger not-aria-disabled:hover:bg-surface-hover",
};

const PRESS = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap font-medium aria-disabled:cursor-default aria-disabled:opacity-60`;

export const PRESSABLE = `${PRESS} text-sm`;

export function isStandard(variant: string): variant is StandardButtonVariant {
  return variant in VARIANT;
}

export function buttonLook(
  variant: StandardButtonVariant,
  square: boolean,
  size?: "compact"
): string {
  const [sides, words] = size === "compact" ? ["px-2", "text-xs"] : ["px-3", "text-sm"];
  return `${PRESS} ${words} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} ${sides}`} gap-2 rounded-md border ${VARIANT[variant]}`;
}
