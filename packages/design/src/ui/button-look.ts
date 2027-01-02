import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";

export type StandardButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "success-outline"
  | "danger-outline";

export type SharedLook = StandardButtonVariant | "plain";

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text not-aria-disabled:hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text not-aria-disabled:hover:bg-surface-hover",
  "success-outline":
    "border-callout-success-line bg-transparent text-success not-aria-disabled:hover:bg-surface-hover not-aria-disabled:hover:text-success-hover",
  "danger-outline":
    "border-callout-danger-line bg-transparent text-danger not-aria-disabled:hover:bg-surface-hover",
};

const BASE = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center gap-2 rounded-md font-medium aria-disabled:cursor-default aria-disabled:opacity-60`;

const BARE = `${CONTROL_FACE} bg-transparent px-2 not-aria-disabled:hover:bg-surface-hover`;

export const CARD_HEAD_HEIGHT = "h-7 pointer-coarse:h-9";

export const CARD_HEAD_LOOK = `${CARD_HEAD_HEIGHT} inline-flex shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium`;

export const BUTTON_WRAPS =
  "h-auto! min-h-9 min-w-0 max-w-full shrink! whitespace-normal! text-left wrap-anywhere md:min-h-7";

export function hasSharedLook(variant: string): variant is SharedLook {
  return variant === "plain" || variant in VARIANT;
}

export const HEADING_LOOK = `${BASE} ${BARE} max-w-full text-left text-xs text-text-muted`;

export const LINK_ROW_LOOK = `${CONTROL_TARGET} flex! min-h-9! min-w-0 flex-auto flex-wrap items-center gap-x-2 rounded-md px-2 py-1 text-sm text-text md:min-h-7! hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus aria-[current=page]:bg-surface-hover aria-[current=page]:text-accent forced-colors:aria-[current=page]:underline`;

const OPEN_GROUND = "aria-expanded:bg-surface-hover";

export function buttonControlLook(
  variant: SharedLook,
  square: boolean,
  fill: boolean = false
): string {
  const look = buttonLook(variant, square, fill);
  return variant === "ghost" ? `${look} ${OPEN_GROUND}` : look;
}

export function buttonLook(variant: SharedLook, square: boolean, fill: boolean = false): string {
  const words = `${BASE} whitespace-nowrap text-sm`;
  if (variant === "plain") return `${words} ${BARE} text-text`;
  const face = square ? (fill ? "size-full" : CONTROL_SQUARE) : `${CONTROL_FACE} px-3`;
  return `${words} ${face} justify-center border ${VARIANT[variant]}`;
}
