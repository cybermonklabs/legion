import { APP_FLOOR_OFF, CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";

export type StandardButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "success-outline"
  | "danger-outline";

export type BareButtonVariant = "plain" | "row";

export type SharedLook = StandardButtonVariant | BareButtonVariant;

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

const BARE_INK: Readonly<Record<BareButtonVariant, string>> = {
  plain: "text-text",
  row: "text-text-muted group-hover:text-text group-focus-within:text-text any-pointer-coarse:min-w-11",
};

export const CARD_HEAD_LOOK =
  "inline-flex h-7 shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium pointer-coarse:h-9";

export const HELD =
  "aria-disabled:not-data-palette:opacity-60 aria-disabled:data-palette:text-text-disabled";

export const COMPACT_SECONDARY = `${CONTROL_TARGET} any-pointer-coarse:before:box-content any-pointer-coarse:before:border any-pointer-coarse:before:border-transparent inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent ${HELD}`;

export function hasSharedLook(variant: string): variant is SharedLook {
  return variant in BARE_INK || variant in VARIANT;
}

export const HEADING_LOOK = `${BASE} ${BARE} max-w-full text-left text-xs text-text-muted`;

export const HEADING_ARROW_LOOK = `${BASE} ${CONTROL_FACE} bg-transparent pr-1 pl-2 text-text-muted hover:bg-surface-hover`;

export const HEADING_LINK_LOOK = `${BASE} ${CONTROL_FACE} ${APP_FLOOR_OFF} bg-transparent pr-2 pl-1 text-xs text-text-muted hover:bg-surface-hover aria-[current=page]:text-accent forced-colors:aria-[current=page]:underline`;

export const PROPERTY_HEADING_LOOK = `${BASE} ${CONTROL_FACE} max-w-full bg-transparent text-left text-xs text-text`;

export const LINK_ROW_LOOK = `${CONTROL_TARGET} flex! min-h-9! min-w-0 flex-auto flex-wrap items-center gap-x-2 rounded-md px-2 py-1 text-sm text-text md:min-h-7! hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus aria-[current=page]:bg-surface-hover aria-[current=page]:text-accent forced-colors:aria-[current=page]:underline`;

const OPEN_GROUND = "aria-expanded:bg-surface-hover";

export function buttonControlLook(
  variant: SharedLook,
  square: boolean,
  fill: boolean = false,
  size?: "compact"
): string {
  const look = buttonLook(variant, square, fill, size);
  return variant === "ghost" ? `${look} ${OPEN_GROUND}` : look;
}

export function buttonLook(
  variant: SharedLook,
  square: boolean,
  fill: boolean = false,
  size?: "compact"
): string {
  if (variant === "plain" || variant === "row") {
    return `${BASE} whitespace-nowrap text-sm ${BARE} ${BARE_INK[variant]}`;
  }
  const [sides, letters] = size === "compact" ? ["px-2", "text-xs"] : ["px-3", "text-sm"];
  const words = `${BASE} whitespace-nowrap ${letters}`;
  const face = square ? (fill ? "size-full" : CONTROL_SQUARE) : `${CONTROL_FACE} ${sides}`;
  return `${words} ${face} justify-center border ${VARIANT[variant]}`;
}
