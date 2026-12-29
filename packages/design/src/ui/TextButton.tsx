import type { ReactNode } from "react";
import {
  type ButtonCount,
  CountWords,
  countWords,
  PressButton,
  type PressProps,
  type TextVariant,
} from "./Button";
import { useTooltipsOn } from "./TooltipsOff";

type TextButtonTone = "default" | "muted" | "inherit";

const VARIANT: Readonly<Record<TextButtonTone, TextVariant>> = {
  default: "text",
  muted: "text-muted",
  inherit: "text-inherit",
};

export type TextButtonProps = Omit<PressProps, "type" | "variant"> & {
  readonly tone?: TextButtonTone;
} & (
    | { readonly children: string; readonly count?: ButtonCount; readonly wrap?: false }
    | { readonly children: ReactNode; readonly count?: never; readonly wrap: true }
  );

export function TextButton({
  children,
  count,
  title,
  tone = "default",
  wrap = false,
  ...props
}: TextButtonProps) {
  const tooltips = useTooltipsOn();
  const label = typeof children === "string" ? children : undefined;
  const counted = count !== undefined && label !== undefined;
  const whole = label === undefined || count === undefined ? label : countWords(count, label);
  return (
    <PressButton {...props} square={false} variant={VARIANT[tone]}>
      <span
        className={wrap ? "min-w-0 wrap-anywhere" : "truncate"}
        title={
          tooltips && props.refused === undefined
            ? (title ?? (wrap ? undefined : whole))
            : undefined
        }
      >
        {counted ? <CountWords count={count} label={label} /> : children}
      </span>
    </PressButton>
  );
}
