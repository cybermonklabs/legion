import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";

export type StandardButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "compact"
  | "compact-success"
  | "compact-danger"
  | "success-outline"
  | "danger-outline";

const COMPACT = "px-2! text-xs! bg-surface not-aria-disabled:hover:bg-surface-hover";

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text not-aria-disabled:hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text not-aria-disabled:hover:bg-surface-hover",
  compact: `${COMPACT} border-border-strong text-text`,
  "compact-success": `${COMPACT} border-success text-success`,
  "compact-danger": `${COMPACT} border-border-strong text-danger`,
  "success-outline":
    "border-callout-success-line bg-transparent text-success not-aria-disabled:hover:bg-surface-hover",
  "danger-outline":
    "border-callout-danger-line bg-transparent text-danger not-aria-disabled:hover:bg-surface-hover",
};

export function isStandard(variant: string): variant is StandardButtonVariant {
  return variant in VARIANT;
}

export function buttonLook(variant: StandardButtonVariant, square: boolean): string {
  return `${CONTROL_TARGET} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} px-3`} inline-flex shrink-0 cursor-pointer select-none items-center justify-center gap-2 whitespace-nowrap rounded-md border text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60 ${VARIANT[variant]}`;
}
