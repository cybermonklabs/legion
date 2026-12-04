import type { ReactNode } from "react";

import { TruncatedText } from "./TruncatedText";

/** A wrapping line that clips every item that does not fit on its first line. It wraps upward
 *  (`flex-wrap-reverse`, packed at its foot), so a hidden line's box stands above the first line,
 *  inside the strip's own 44 px. A hidden line below the first one would reach past the strip's
 *  foot, where the phone's rows count what holds still. */
export const stripTextLine = "flex h-[1lh] flex-wrap-reverse content-start overflow-hidden";

/** A sizing copy that supplies width without adding text to the label. */
export function StripMeasure({ className, text }: { className: string; text: string }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`invisible h-0 before:content-[attr(data-strip-size)] ${className}`}
      data-strip-size={text}
    />
  );
}

const graphemes = new Intl.Segmenter();

/** A text's first grapheme, whole: an accent or an emoji is never split from its letter. */
export function firstGrapheme(text: string): string {
  return graphemes.segment(text).containing(0)?.segment ?? "";
}

/** Two invisible measurements set the minimum to the first letter plus an ellipsis and the
 *  maximum to the full text. The real text fills the grid cell without sizing it. A wrapping
 *  row packs this item at its minimum (its flex basis is its min-content, the first letter and
 *  the ellipsis), so it either draws at least a letter and an ellipsis or moves to the clipped
 *  line. Generated text keeps the measurements out of the DOM label. `className` holds the
 *  item's own type, which the measurements inherit, so each measures the text as it is drawn. */
export function StripText({
  children,
  className = "",
}: {
  children: string;
  className?: string;
}): ReactNode {
  const text = children.trim();
  const first = firstGrapheme(text);
  const minimum = text === first ? text : `${first}…`;
  return (
    <span
      className={`grid max-w-max grow basis-[min-content] *:col-start-1 *:row-start-1 ${className}`}
    >
      <TruncatedText className="w-0 min-w-full text-start">{children}</TruncatedText>
      <StripMeasure className="whitespace-nowrap pe-px" text={minimum} />
      <StripMeasure className="whitespace-normal [overflow-wrap:anywhere]" text={text} />
    </span>
  );
}

/** A strip label's own width: zero, so the whole label stays out of the grid's min-content
 *  width, and a percentage minimum that fills the sized cell and overrides the link's 44 px
 *  touch floor. */
export const stripTitleWidth = "w-0 min-w-full!";

/** A strip label's floor: its first three characters and "…" ("INF…"). A label of five
 *  characters or fewer ("TSK-4") is its own floor: "TSK…" would free about 3 px and drop the
 *  number that names the item. */
export function stripFloor(label: string): string {
  return label.length <= 5 ? label : `${label.slice(0, 3)}…`;
}

/**
 * One invisible copy sizes the title's grid cell: the floor, on one line, which is both the
 * cell's min-content width and its max-content width. So the strip can never squeeze the label
 * below its floor - a flex line gives way at a neighbour that can shrink before it goes under
 * that width - and `grow` still lets the cell take whatever room the strip has left. The real
 * label fills the cell without sizing it, and the generated text adds nothing to the label or
 * its accessible name.
 *
 * A floor set below the words the strip promises is what squeezed the open item's issue into a
 * column about 55 px wide, where its key, its title and its mark each wrapped onto a line of
 * their own ("Ph…" / "IN…" / "◐", `menu-reading-view-more-390x844-menu.png`; the triage's
 * item 3).
 */
export function StripTitle({
  children,
  floor,
  weight = "font-semibold",
}: {
  children: ReactNode;
  floor: string;
  weight?: string;
}): ReactNode {
  return (
    <span className="grid min-w-0 grow items-center *:col-start-1 *:row-start-1">
      {children}
      <StripMeasure className={`whitespace-nowrap pe-px text-sm ${weight}`} text={floor} />
    </span>
  );
}
