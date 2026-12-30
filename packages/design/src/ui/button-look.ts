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

export function isStandard(variant: string): variant is StandardButtonVariant {
  return variant in VARIANT;
}

const BARE = `${CONTROL_TARGET} ${CONTROL_FACE} inline-flex shrink-0 cursor-pointer select-none items-center gap-2 rounded-md bg-transparent px-2 font-medium not-aria-disabled:hover:bg-surface-hover aria-disabled:cursor-default aria-disabled:opacity-60`;

export const PLAIN_LOOK = `${BARE} whitespace-nowrap text-sm text-text`;

export const HEADING_LOOK = `${BARE} max-w-full text-left text-xs text-text-muted`;

export function buttonLook(
  variant: StandardButtonVariant,
  square: boolean,
  fill: boolean = false
): string {
  return `${CONTROL_TARGET} ${square ? (fill ? "size-full" : CONTROL_SQUARE) : `${CONTROL_FACE} px-3`} inline-flex shrink-0 cursor-pointer select-none items-center justify-center gap-2 whitespace-nowrap rounded-md border text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60 ${VARIANT[variant]}`;
}
