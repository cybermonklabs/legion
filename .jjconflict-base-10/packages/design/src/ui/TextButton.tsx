import type { ComponentPropsWithRef } from "react";
import { CONTROL_TARGET } from "./control-size";

type TextButtonTone = "default" | "muted";

const TONE: Readonly<Record<TextButtonTone, string>> = {
  default: "text-text",
  muted: "text-text-muted",
};

export type TextButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "title" | "type"
> & {
  readonly children: string;
  readonly title?: string;
  readonly tone?: TextButtonTone;
};

export function TextButton({
  children,
  title = children,
  tone = "default",
  ...props
}: TextButtonProps) {
  return (
    <button
      {...props}
      className={`${CONTROL_TARGET} flex min-w-0 flex-1 cursor-pointer items-center text-left text-sm font-medium ${TONE[tone]}`}
      data-design-focus=""
      type="button"
    >
      <span className="truncate" title={title}>
        {children}
      </span>
    </button>
  );
}
