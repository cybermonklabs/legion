import type { ReactNode } from "react";

/**
 * Text that ends in an ellipsis when it does not fit inside a control that is a flex container:
 * a link that `styles.css` makes `inline-flex` below 1280 px where a pointer of the device is
 * coarse, or any button or link that is `inline-flex` by its own classes. `text-overflow` never
 * applies to a flex container's own text, so `truncate` on the control alone cuts the text
 * mid-word with no ellipsis. This span is the flex item the ellipsis applies to. Where the
 * control is a block, the span is inline and the control's own `truncate` draws it. A surface
 * whose text is long enough to be cut passes `title` so a pointer reader can see what was cut.
 */
export function TruncatedText({
  children,
  className = "",
  elementTiming,
  hidden,
  title,
}: {
  children: ReactNode;
  className?: string;
  /** The span's Element Timing name. Chromium names the box that holds a text in that text's
   *  paint entry: this span inside a flex control, the control itself where the control is a
   *  block. */
  elementTiming?: string | undefined;
  /** Whether a host that keeps the text on the page shows none of it now (`components/kept.tsx`):
   *  the span stays, `hidden`. */
  hidden?: boolean;
  title?: string;
}): ReactNode {
  return (
    <span
      className={`truncate ${className}`}
      hidden={hidden}
      title={title}
      {...{ elementtiming: elementTiming }}
    >
      {children}
    </span>
  );
}
