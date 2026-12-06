/**
 * The boxes of `CopyButton`, in one place: the base box both of its forms stand in, the
 * icon-only one and the one that shows its value as a label, and the icon-only button's box
 * built on it. Written once here, so a change to the tap height or the radius reaches both;
 * `CopyButton.tsx` draws each form in its own.
 */

/** The box both forms stand in: a 44 px tap target, 32 px from `md`, its content in one row
 *  centred on the box's height. Whether the box keeps its width is each form's own: the icon-only
 *  one always does, and the one that shows its value does everywhere but inside `NoTooltips`,
 *  where the value it draws wraps and the box narrows to its line (`CopyButton`). `styles.css`
 *  names the height this box is drawn at `--copy-box`, which an ask header's lines take: a change
 *  to the height here is a change there. */
export const copyBoxClassName = "inline-flex min-h-11 items-center rounded-lg md:min-h-8";

/** The icon-only button's box: the base, no narrower than it is tall and never giving up that
 *  width, the icon centred in it. */
export const copyIconBoxClassName = `${copyBoxClassName} min-w-11 shrink-0 justify-center md:min-w-8`;

/** The icon-only button's box as a control of the design language (`look="design"`): 28 px
 *  square from `md` and 36 px below it, with the 44 px press square `styles.css` draws for a
 *  `ds-control` under a finger, which takes no room (the design's Part 3, 15.1). */
export const copyDesignIconBoxClassName =
  "ds-control inline-flex size-7 shrink-0 items-center justify-center rounded-md max-md:size-9";
