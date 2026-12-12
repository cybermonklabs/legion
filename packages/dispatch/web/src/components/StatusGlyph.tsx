import type { ReactNode } from "react";

import { type IssueStatus, isIssueStatus, statusText } from "../features/project/board-model";
import {
  dsStatusDoneText,
  dsStatusIdleText,
  dsStatusMovingText,
  dsStrokePaper,
} from "../theme/classes";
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

/** What `StatusGlyph` draws: a shape by its glyph alone, a status's reference mark, or its rings
 *  icon. */
type StatusGlyphProps =
  | { readonly decorative?: never; readonly glyph: StatusGlyphText; readonly set?: never }
  | {
      readonly className?: never;
      readonly decorative?: never;
      readonly set?: never;
      readonly status: string;
    }
  | {
      /** Where the icon stands in its host: its margin and its alignment. */
      readonly className?: string;
      /** Hide the icon from assistive technology when nearby words already say the status. */
      readonly decorative?: boolean;
      /** The rings icon, distinct from the generic reference mark. */
      readonly set: "rings";
      readonly status: string;
    };

/** A status's shape (`status-glyph.ts`), one em square. Given a `status`, the mark a reference to
 *  an issue draws: its group's shape in its group's colour, an image named by the status's words,
 *  the same markup, attribute for attribute, as `statusGlyphElement` builds. Given a `glyph`
 *  alone, the shape it names in its slot's colour, hidden from assistive technology, for a place
 *  whose words beside it say the status already.
 *
 *  Given `set="rings"`, one distinct icon for each of the nine statuses, 16 px square, in the
 *  design language's status colours, named and titled by the status's words. A status Dispatch
 *  does not know draws its word there. With `decorative`, either form is hidden from assistive
 *  technology and has no name or title: nearby words say the status instead. Only React draws
 *  rings icons: `statusGlyphElement` builds the reference mark alone. */
export function StatusGlyph(props: StatusGlyphProps): ReactNode {
  if (props.set !== undefined) {
    return setIcon(props.status, props.className ?? "", props.decorative ?? false);
  }
  const glyph = "glyph" in props ? props.glyph : statusGlyph(props.status);
  const shapes = REACT_SHAPES[glyph].map(({ attributes, tag: Shape }, index) => (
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

/** The status's rings icon, or the word alone for an unknown status. Named and titled unless
 *  decorative, when nearby words already say the status. */
function setIcon(status: string, className: string, decorative: boolean): ReactNode {
  const word = statusText(status);
  if (!isIssueStatus(status)) {
    return (
      <span
        aria-hidden={decorative || undefined}
        className={`text-xs ${dsStatusIdleText} ${className}`}
        title={decorative ? undefined : word}
      >
        {word}
      </span>
    );
  }
  return (
    <svg
      aria-hidden={decorative || undefined}
      aria-label={decorative ? undefined : word}
      className={`inline-block size-4 shrink-0 ${setColour(status)} ${className}`}
      data-status-icon={status}
      data-status-icon-set="rings"
      data-testid={`status-icon-rings-${status}`}
      role={decorative ? undefined : "img"}
      viewBox={GLYPH_VIEW_BOX}
    >
      {decorative ? null : <title>{word}</title>}
      {ringsIcon(status)}
    </svg>
  );
}

/** The icon's colour (the design language's rule 7): yellow while the work moves, green once it
 *  is done, the quiet grey before it starts. */
function setColour(status: IssueStatus): string {
  if (status === "done") return dsStatusDoneText;
  if (status === "in_progress" || status === "testing" || status === "needs_review") {
    return dsStatusMovingText;
  }
  if (status === "retro") return dsStatusMovingText;
  return dsStatusIdleText;
}

const ICON_RING = { cx: 8, cy: 8, fill: "none", r: 6.25, stroke: "currentColor", strokeWidth: 1.5 };
const ICON_DASHED = { ...ICON_RING, strokeDasharray: "2.45 1.83" };

/** The pie inside a ring: from twelve o'clock, clockwise, `quarters` quarters of it. */
function pie(quarters: 1 | 2 | 3 | 4): ReactNode {
  if (quarters === 4) return <circle cx={8} cy={8} fill="currentColor" r={3.75} />;
  const end = { 1: "11.75 8", 2: "8 11.75", 3: "4.25 8" }[quarters];
  return (
    <path d={`M8 8V4.25A3.75 3.75 0 ${quarters === 3 ? "1" : "0"} 1 ${end}Z`} fill="currentColor" />
  );
}

/** A check on a filled disc: done. */
function doneIcon(): ReactNode {
  return (
    <>
      <circle cx={8} cy={8} fill="currentColor" r={7} />
      <path
        className={dsStrokePaper}
        d="M4.9 8.2l2.1 2.1 4.1-4.6"
        fill="none"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth={1.6}
      />
    </>
  );
}

/** The rings set, the design's (Linear's convention): a dashed ring before work is taken on, a
 *  ring once it is to do, then a pie that fills a quarter at a time as the work moves. */
function ringsIcon(status: IssueStatus): ReactNode {
  switch (status) {
    case "triage":
      return (
        <>
          <circle {...ICON_DASHED} />
          <circle cx={8} cy={8} fill="currentColor" r={1.75} />
        </>
      );
    case "icebox":
      return (
        <>
          <circle {...ICON_DASHED} />
          <path d="M5 8h6" stroke="currentColor" strokeLinecap="round" strokeWidth={1.5} />
        </>
      );
    case "backlog":
      return <circle {...ICON_DASHED} />;
    case "todo":
      return <circle {...ICON_RING} />;
    case "in_progress":
      return (
        <>
          <circle {...ICON_RING} />
          {pie(1)}
        </>
      );
    case "testing":
      return (
        <>
          <circle {...ICON_RING} />
          {pie(2)}
        </>
      );
    case "needs_review":
      return (
        <>
          <circle {...ICON_RING} />
          {pie(3)}
        </>
      );
    case "retro":
      return (
        <>
          <circle {...ICON_RING} />
          {pie(4)}
        </>
      );
    case "done":
      return doneIcon();
  }
}
