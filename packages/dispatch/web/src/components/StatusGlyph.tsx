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

const REACT_SHAPES = eachMark(reactShapes);

export function StatusGlyph(
  props: { readonly status: string } | { readonly glyph: StatusGlyphText }
): ReactNode {
  const glyph = "glyph" in props ? props.glyph : statusGlyph(props.status);
  const shapes = REACT_SHAPES[glyph].map(({ attributes, tag: Shape }, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: a mark's shapes never move, and two of them may share a tag.
    <Shape key={index} {...attributes} />
  ));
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
      aria-label={statusText(props.status)}
      className={statusGlyphClassName(props.status)}
      data-status-glyph={glyph}
      role="img"
      viewBox={GLYPH_VIEW_BOX}
    >
      {shapes}
    </svg>
  );
}
