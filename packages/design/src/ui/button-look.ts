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

const PRESSABLE = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap font-medium aria-disabled:cursor-default aria-disabled:opacity-60`;

export function isStandard(variant: string): variant is StandardButtonVariant {
  return variant in VARIANT;
}

const BARE = `${CONTROL_TARGET} ${CONTROL_FACE} inline-flex shrink-0 cursor-pointer select-none items-center gap-2 rounded-md bg-transparent px-2 font-medium not-aria-disabled:hover:bg-surface-hover aria-disabled:cursor-default aria-disabled:opacity-60`;

export const PLAIN_LOOK = `${BARE} whitespace-nowrap text-sm text-text`;

export const HEADING_LOOK = `${BARE} max-w-full text-left text-xs text-text-muted`;

export const LINK_ROW_LOOK = `${CONTROL_TARGET} flex! min-h-9! min-w-0 flex-auto flex-wrap items-center gap-x-2 rounded-md px-2 py-1 text-sm text-text md:min-h-7! hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus aria-[current=page]:bg-surface-hover aria-[current=page]:text-accent forced-colors:aria-[current=page]:underline`;

export function buttonLook(
  variant: StandardButtonVariant,
  square: boolean,
  fill: boolean = false,
  size?: "compact"
): string {
  const [sides, words] = size === "compact" ? ["px-2", "text-xs"] : ["px-3", "text-sm"];
  const box = square ? (fill ? "size-full" : CONTROL_SQUARE) : `${CONTROL_FACE} ${sides}`;
  return `${PRESSABLE} ${words} ${box} gap-2 rounded-md border ${VARIANT[variant]}`;
}
