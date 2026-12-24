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
  /** What the cut label shows on hover: the whole label where it names nothing else. */
  readonly title?: string;
  readonly tone?: TextButtonTone;
};

/** A button whose label is text that takes the rest of its flex line and is cut with an ellipsis
 *  where it does not fit there, such as a name that opens its item. The whole label stays its
 *  accessible name. */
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
