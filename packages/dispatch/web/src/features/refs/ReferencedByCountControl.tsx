import { Button } from "@legion/design/ui";
import type { ReactNode, Ref } from "react";

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import { pageInkText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";

interface ReferencedByCountControlCommon {
  buttonRef?: Ref<HTMLButtonElement>;
  controls: string;
  count: number | null;
  expanded: boolean;
  label: string;
  onToggle: () => void;
}

/** `pill` for today's issue header (where `HeaderDetails` draws the "Referenced by" label beside
 *  the value); `margin` for the new issue page's Details panel (which draws the label and the
 *  parenthesized count together), with the classes of the page's own links (its `ROW_LINK`),
 *  which the margin passes so today's page reads none of the new page's modules. */
export type ReferencedByCountControlProps = ReferencedByCountControlCommon &
  ({ readonly variant: "pill" } | { readonly variant: "margin"; readonly rowLink: string });

/** The box that the button and the text at 0 both take, so nothing moves when a count reaches or
 *  leaves 0. The page's touch floor grows a button to 44 px and no text, so the box asks for it. */
const BOX = {
  margin: "min-h-11 md:min-h-0 max-xl:any-pointer-coarse:min-h-11",
  pill: "min-h-11 px-3 md:min-h-8 xl:px-2 max-xl:any-pointer-coarse:min-h-11",
} as const;

/**
 * An issue's Referenced-by count on both issue pages: a button that opens the list, and plain text
 * at 0, where there is no list to open. The number has a box of its own that holds 5 digits, so
 * the control keeps its size when the count arrives or changes.
 */
export function ReferencedByCountControl(props: ReferencedByCountControlProps): ReactNode {
  const { buttonRef, controls, count, expanded, label, onToggle, variant } = props;
  const inMargin = variant === "margin";
  const words = (
    <>
      {inMargin ? <span className="whitespace-pre">{label} </span> : null}
      <span
        aria-hidden={count === null ? true : undefined}
        className={`inline-block tabular-nums ${inMargin ? "min-w-[7ch]" : "min-w-[5ch] text-center"}`}
        data-referenced-by-count-box=""
      >
        {count === null ? "\u00A0" : inMargin ? `(${count})` : count}
      </span>
    </>
  );
  if (count === 0) {
    return (
      <span
        className={`inline-flex items-center text-sm font-medium ${BOX[variant]} ${inMargin ? pageQuietText : textMutedOnSurface}`}
        data-referenced-by-control={variant}
      >
        {words}
      </span>
    );
  }
  const look =
    props.variant === "margin"
      ? `${props.rowLink} ${pageInkText}`
      : `rounded-full ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary}`;
  return (
    <Button
      aria-controls={controls}
      aria-expanded={expanded}
      aria-label={count === null ? label : `${label} (${count})`}
      className={`${BOX[variant]} ${look}`}
      data-referenced-by-control={variant}
      onClick={onToggle}
      ref={buttonRef}
      variant="text"
    >
      {words}
    </Button>
  );
}
