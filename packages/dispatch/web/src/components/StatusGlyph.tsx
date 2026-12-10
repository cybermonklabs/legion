import type { ReactNode } from "react";

import { statusText } from "../features/project/board-model";
import {
  eachMark,
  GLYPH_BOX,
  GLYPH_VIEW_BOX,
  type GlyphShape,
  type StatusGlyphText,
  statusGlyph,
  statusGlyphClassName,
} from "./status-glyph";

/** A shape's attributes by the names React takes them by: `stroke-width` as `strokeWidth`. */
function reactShapes(shapes: readonly GlyphShape[]): readonly GlyphShape[] {
  return shapes.map(({ attributes, tag }) => ({
    attributes: Object.fromEntries(
      Object.entries(attributes).map(([name, value]) => [
        name.replace(/-([a-z])/gu, (_, letter: string) => letter.toUpperCase()),
        value,
      ])
    ),
    tag,
  }));
}

/** Each mark's shapes as React draws them, read once. */
const REACT_SHAPES = eachMark(reactShapes);

/** How a status's mark is hidden (`StatusGlyph`'s `hidden`): an svg takes no `hidden` attribute,
 *  and its box's class sets its display, which only an inline style outranks. */
const HIDDEN_MARK = { display: "none" } as const;

/** A status's shape (`status-glyph.ts`), one em square. Given a `status`, the mark a reference to
 *  an issue draws: its group's shape in its group's colour, an image named by the status's words,
 *  the same markup, attribute for attribute, as `statusGlyphElement` builds. `hidden` takes that
 *  mark off the page and out of the accessibility tree, naming nothing and holding no
 *  `data-status-glyph`, as a hidden kept node holds no mark (`whileShown`), and keeps its
 *  shapes, for a host that keeps each shape's mark while its issue's status takes another
 *  (`RefLink`, `components/kept.tsx`). Given a `glyph` alone, the shape it names in its slot's
 *  colour, hidden from assistive technology, for a place whose words beside it say the status
 *  already: the issue page's status pill, and the icon of its Status row. */
export function StatusGlyph(
  props:
    | { readonly status: string; readonly hidden?: boolean }
    | { readonly glyph: StatusGlyphText }
): ReactNode {
  const glyph = "glyph" in props ? props.glyph : statusGlyph(props.status);
  const shapes = REACT_SHAPES[glyph].map(({ attributes, tag: Shape }, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: a mark's shapes never move, and two of them may share a tag.
    <Shape key={index} {...attributes} />
  ));
  const hidden = !("glyph" in props) && props.hidden === true;
  return "glyph" in props ? (
    <svg
      aria-hidden="true"
      className={GLYPH_BOX}
      data-status-glyph={glyph}
      viewBox={GLYPH_VIEW_BOX}
    >
      {shapes}
    </svg>
  ) : (
    <svg
      aria-hidden={hidden ? "true" : undefined}
      aria-label={hidden ? undefined : statusText(props.status)}
      className={statusGlyphClassName(props.status)}
      data-status-glyph={hidden ? undefined : glyph}
      role={hidden ? undefined : "img"}
      style={hidden ? HIDDEN_MARK : undefined}
      viewBox={GLYPH_VIEW_BOX}
    >
      {shapes}
    </svg>
  );
}
