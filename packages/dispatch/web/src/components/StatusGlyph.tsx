import type { ReactNode } from "react";

import { type IssueStatus, isIssueStatus, statusText } from "../features/project/board-model";
import { type PrototypeChoice, usePrototypeChoice } from "../features/prototype/prototype-choices";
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

/** One of the prototype's sets of status icons (`prototype-choices.ts`, `statusIcons`). */
type IconSet = PrototypeChoice<"statusIcons">;

/** What `StatusGlyph` draws: a shape by its glyph alone, a status's mark, or a status's icon in
 *  one of the prototype's sets. */
type StatusGlyphProps =
  | { readonly glyph: StatusGlyphText; readonly set?: never }
  | { readonly className?: never; readonly set?: never; readonly status: string }
  | {
      /** Where the icon stands in its host: its margin and its alignment. */
      readonly className?: string;
      /** The set to draw the icon in, or `chosen`, the set the reader chose in Settings. */
      readonly set: IconSet | "chosen";
      readonly status: string;
    };

/** A status's shape (`status-glyph.ts`), one em square. Given a `status`, the mark a reference to
 *  an issue draws: its group's shape in its group's colour, an image named by the status's words,
 *  the same markup, attribute for attribute, as `statusGlyphElement` builds. Given a `glyph`
 *  alone, the shape it names in its slot's colour, hidden from assistive technology, for a place
 *  whose words beside it say the status already. No place draws one now: the status control of
 *  the issue header (`issue/IssueHeader.tsx`) and of the issue page's properties row
 *  (`issue-page/IssuePropertiesRow.tsx`) draws the status's icon in the chosen set (`set`,
 *  below), an image that names the status itself, with no word beside it.
 *
 *  Given a `set` too, the status's icon in one of the prototype's three sets, which the owner
 *  chooses between (`prototype-choices.ts`): one icon for each
 *  of the nine statuses, no two alike, 16 px square, in the design language's status colours, an
 *  image named and titled by the status's words. `chosen` draws the set the reader chose in
 *  Settings, and Settings' preview draws each set by its name. A status Dispatch does not know
 *  draws its word there. Only React draws a set: `statusGlyphElement` builds the mark alone. */
export function StatusGlyph(props: StatusGlyphProps): ReactNode {
  if (props.set === "chosen") {
    return <ChosenSetIcon className={props.className ?? ""} status={props.status} />;
  }
  if (props.set !== undefined) return setIcon(props.set, props.status, props.className ?? "");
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

/** `status`'s icon in the set the reader chose in Settings (`prototype-choices.ts`). */
function ChosenSetIcon({ className, status }: { className: string; status: string }): ReactNode {
  const [set] = usePrototypeChoice("statusIcons");
  return setIcon(set, status, className);
}

/** `status`'s icon in `set`, an image named and titled by the status's words, or the word alone
 *  for a status Dispatch does not know, which no set draws. */
function setIcon(set: IconSet, status: string, className: string): ReactNode {
  const word = statusText(status);
  if (!isIssueStatus(status)) {
    return (
      <span className={`text-xs ${dsStatusIdleText} ${className}`} title={word}>
        {word}
      </span>
    );
  }
  return (
    <svg
      aria-label={word}
      className={`inline-block size-4 shrink-0 ${setColour(status)} ${className}`}
      data-status-icon={status}
      data-status-icon-set={set}
      data-testid={`status-icon-${set}-${status}`}
      role="img"
      viewBox={GLYPH_VIEW_BOX}
    >
      <title>{word}</title>
      {SET_SHAPES[set](status)}
    </svg>
  );
}

/** The colour of a status's icon in a set (the design language's rule 7): yellow while the work
 *  moves, green once it is done, the quiet grey before it starts. */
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

/** A check on a filled disc: done, in every set. */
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

const ICON_LINE = {
  fill: "none",
  stroke: "currentColor",
  strokeLinecap: "round" as const,
  strokeLinejoin: "round" as const,
  strokeWidth: 1.5,
};

/** The glyphs set: one picture of what the status means, so no two need learning apart. */
function glyphsIcon(status: IssueStatus): ReactNode {
  switch (status) {
    case "triage":
      // An inbox tray: newly in, not yet sorted.
      return <path {...ICON_LINE} d="M2 9.5l1.8-5.5h8.4L14 9.5V13H2zM2 9.5h3.5l1 1.5h3l1-1.5H14" />;
    case "icebox":
      // A snowflake: frozen, set aside.
      return <path {...ICON_LINE} d="M8 2v12M2.8 5l10.4 6M2.8 11l10.4-6" />;
    case "backlog":
      // A stack: waiting in the list.
      return <path {...ICON_LINE} d="M3 4.5h10M3 8h10M3 11.5h10" />;
    case "todo":
      return <circle {...ICON_RING} />;
    case "in_progress":
      // A play mark in a ring: running now.
      return (
        <>
          <circle {...ICON_RING} />
          <path d="M6.5 5.4v5.2L10.8 8z" fill="currentColor" />
        </>
      );
    case "testing":
      // A flask: being tested.
      return (
        <path
          {...ICON_LINE}
          d="M6 2h4M6.8 2v4L3.2 12.6A1 1 0 0 0 4.1 14h7.8a1 1 0 0 0 .9-1.4L9.2 6V2M5 10h6"
        />
      );
    case "needs_review":
      // An eye: waiting for a reviewer's look.
      return (
        <>
          <path
            {...ICON_LINE}
            d="M1.8 8S4.2 3.8 8 3.8 14.2 8 14.2 8 11.8 12.2 8 12.2 1.8 8 1.8 8z"
          />
          <circle cx={8} cy={8} fill="currentColor" r={1.9} />
        </>
      );
    case "retro":
      // A turning-back arrow: looking back on the work.
      return <path {...ICON_LINE} d="M3.2 5.2A5.5 5.5 0 1 1 2.6 9M3.2 2.4v2.8H6" />;
    case "done":
      return doneIcon();
  }
}

/** The statuses the track set draws as steps, in the order the work reaches them: each fills the
 *  steps up to its own place, and retro, past the fourth, fills all four. */
const TRACK_ORDER: readonly IssueStatus[] = [
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
];

/** The x of each of the track's four steps. */
const TRACK_STEPS = [3, 6.33, 9.67, 13] as const;

/** The track set: the lifecycle as four steps, each status filling the steps it has reached;
 *  the three statuses before work is taken on draw no step, and say which by their first. */
function trackIcon(status: IssueStatus): ReactNode {
  if (status === "done") return doneIcon();
  if (status === "triage") {
    return (
      <>
        <path {...ICON_LINE} d="M5.9 5.6a2.2 2.2 0 1 1 3.1 2c-.7.3-1 .8-1 1.5V10" />
        <circle cx={8} cy={12.6} fill="currentColor" r={0.95} />
      </>
    );
  }
  if (status === "icebox") {
    return <path {...ICON_LINE} d="M8 2.5v11M3.2 5.25l9.6 5.5M3.2 10.75l9.6-5.5" />;
  }
  if (status === "backlog") {
    return <path {...ICON_LINE} d="M3 5.5h10M3 10.5h10" />;
  }
  const reached = TRACK_ORDER.indexOf(status);
  const dots = TRACK_STEPS.map((cx, index) =>
    reached >= index ? (
      <circle cx={cx} cy={8} fill="currentColor" key={cx} r={1.6} />
    ) : (
      <circle cx={cx} cy={8} fill="none" key={cx} r={1.15} stroke="currentColor" strokeWidth={1} />
    )
  );
  if (status === "retro") {
    return (
      <>
        {dots}
        <path {...ICON_LINE} d="M2 12.5h12" />
      </>
    );
  }
  return <>{dots}</>;
}

/** Each set's icons, by the set's name. */
const SET_SHAPES: Readonly<Record<IconSet, (status: IssueStatus) => ReactNode>> = {
  glyphs: glyphsIcon,
  rings: ringsIcon,
  track: trackIcon,
};
