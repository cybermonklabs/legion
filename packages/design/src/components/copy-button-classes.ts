/**
 * The boxes of `CopyButton`, in one place: the base box both of its forms stand in, the
 * icon-only one and the one that shows its value as a label, and the icon-only button's box
 * built on it. Written once here, so a change to the tap height or the radius reaches both;
 * `CopyButton.tsx` draws each form in its own.
 */

/** The box both forms stand in: a 44 px tap target, 32 px from `md`, its content in one row
 *  centred on the box's height. Whether the box keeps its width is each form's own: the icon-only
 *  one always does. Under `SurfaceProvider`, a value wraps and its box narrows to the line.
 *  `css/controls.css` names the drawn height `--copy-box`, which an app can use to align
 *  neighbouring content. A change to the height here changes that value too. */
export const copyBoxClassName = "inline-flex min-h-11 items-center rounded-lg md:min-h-8";

/** The icon-only button's box: the base, no narrower than it is tall and never giving up that
 *  width, the icon centred in it. */
export const copyIconBoxClassName = `${copyBoxClassName} min-w-11 shrink-0 justify-center md:min-w-8`;
