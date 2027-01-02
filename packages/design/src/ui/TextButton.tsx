import type { ReactNode } from "react";
import { PressButton, type PressProps, type TextCorner, type TextVariant } from "./Button";
import { useTooltipsOn } from "./TooltipsOff";

type TextButtonTone = "default" | "muted" | "inherit";

const VARIANT: Readonly<Record<TextButtonTone, TextVariant>> = {
  default: "text",
  muted: "text-muted",
  inherit: "text-inherit",
};

export type TextButtonProps = Omit<PressProps, "type"> & {
  readonly tone?: TextButtonTone;
} & (
    | { readonly children: string; readonly wrap?: false; readonly corner?: never }
    | { readonly children: ReactNode; readonly wrap: true; readonly corner?: TextCorner }
  );

export function TextButton({
  children,
  title,
  tone = "default",
  wrap = false,
  ...props
}: TextButtonProps) {
  const tooltips = useTooltipsOn();
  const cut = !wrap && typeof children === "string" ? children : undefined;
  return (
    <PressButton {...props} square={false} variant={VARIANT[tone]}>
      <span
        className={`relative ${wrap ? "min-w-0 grow wrap-anywhere" : "truncate"}`}
        title={tooltips && props.refused === undefined ? (title ?? cut) : undefined}
      >
        {children}
      </span>
    </PressButton>
  );
}
