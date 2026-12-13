import { Button } from "@legion/design/components/Button";
import { type ReactNode, type Ref, type RefObject, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { StatusGlyph } from "../../components/StatusGlyph";
import { statusGlyph } from "../../components/status-glyph";
import { IssueLine } from "./BlockedByControl";
import {
  CALENDAR_PAGE,
  CIRCLED_DOT,
  FLAG,
  GRID_SQUARE,
  HOUSE,
  LINED_SQUARE,
  RIGHT_OVER_LEFT_ARROWS,
  SMILING_FACE,
  TICKED_BOX,
  UPRIGHT_BAR,
} from "./details-icons";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow } from "./details-rows";
import { DETAILS_ROW_REQUEST_EVENT } from "./margin-slot";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { MarginSections } from "./useMarginSections";

/** How many entries a list of unbounded length in Details draws at first, and how many more each
 *  press of the Show more under it draws (`useListPages`). */
const LIST_PAGE = 20;

/** The controls of an entry a press of Show more can move the focus to, and of the history a
 *  focus can be handed to (`IssueHistory.tsx`). */
export const ENTRY_CONTROLS = "a[href], button:not(:disabled)";

/** The look of Show more, under a list's entries and under the history's (`IssueHistory.tsx`). */
export const SHOW_MORE_CONTROL =
  "dispatch-inline-link min-h-0! px-0 py-0 type-meta font-normal underline text-text-muted";

/** The rows of each section that a control elsewhere on the page opens Details at
 *  (`DetailsRow`), each where it is drawn: the section opens for a request of one of them.
 *  People holds the issue's collaborators, whose place there is `DetailsPeople`. */
const SECTION_ROWS: Readonly<Record<MarginSection, readonly DetailsRow[]>> = {
  development: ["labels", "parent", "route"],
  people: ["collaborators"],
  references: [],
};

/** The issues of a list of them, each its key as a link and its title, where it has one, beside
 *  it, drawn 20 at a time (`useListPages`). */
export function IssueList({
  issues,
}: {
  issues: readonly { readonly key: string; readonly title: string | undefined }[];
}): ReactNode {
  const pages = useListPages<HTMLDivElement>();
  return (
    <div className="flex w-full min-w-0 flex-col gap-1" ref={pages.list}>
      {issues.slice(0, pages.drawn).map((one) => (
        <IssueLine issueKey={one.key} key={one.key} title={one.title} />
      ))}
      {pages.more(issues.length)}
    </div>
  );
}

/** The pages of one list of unbounded length in Details (`useListPages`). */
export interface ListPages<E extends Element> {
  /** How many of the list's entries it draws: its first `LIST_PAGE`, and `LIST_PAGE` more for
   *  each press of its Show more. */
  readonly drawn: number;
  /** The box the list draws its entries in, each entry one child of it in the list's order,
   *  for the list to hand to that box: where a press of Show more finds the first entry it drew
   *  unless the list says otherwise (`more`'s `entry`). */
  readonly list: RefObject<E | null>;
  readonly showMore: (entry?: (index: number) => Element | null | undefined) => void;
  /** The list's Show more, which the list draws under its entries: for a list of `count`
   *  entries, nothing once every entry is drawn. `entry` is the list's entry at a place of it,
   *  as the page draws it, which the press moves the focus to: by default the child of `list`
   *  at that place. `className` places the control in the list that draws it. */
  readonly more: (
    count: number,
    entry?: (index: number) => Element | null | undefined,
    className?: string
  ) => ReactNode;
}

/**
 * The one paging rule of every list of unbounded length that Details draws but the history: the
 * list draws its first 20 entries and, under them, Show more, which says how many entries are
 * left and draws the next 20, in the words and the look of the history's own control
 * (`IssueHistory.tsx`). A press keeps the entries drawn and reads nothing, and the control goes
 * once no entry is left. The list's entries are one sequence, whatever reads they come from: the
 * entries of a source drawn after another take the places after that one's, share its pages and
 * its control, and count in the `count` the control is given, which is the whole list's.
 *
 * The press draws the next entries before it returns (`flushSync`), and moves the focus to the
 * first of them (`focusEntry`), whether the control stays or goes, rather than let it fall to the
 * page as the last press takes the control away. A control that a change made elsewhere takes
 * away, as the list falls to what it draws, hands nothing on: that loss is not the reader's, and
 * the focus stays on the page's body.
 */
export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  const [drawn, setDrawn] = useState(LIST_PAGE);
  const list = useRef<E>(null);
  const showMore = (
    entry: (index: number) => Element | null | undefined = (index) => list.current?.children[index]
  ) => {
    flushSync(() => setDrawn(drawn + LIST_PAGE));
    focusEntry(entry(drawn));
  };
  return {
    drawn,
    list,
    showMore,
    more: (count, entry = (index) => list.current?.children[index], className = "") =>
      count <= drawn ? null : (
        <ShowMore className={className} left={count - drawn} onMore={() => showMore(entry)} />
      ),
  };
}

/** The groups of a list Details draws as one sequence of their entries, a step's runs by their
 *  task or Legion's agents by their role, cut where its pages end (`useListPages`): each group
 *  with those of its entries among the first `drawn` of the sequence, and none whose entries are
 *  all after them. */
export function groupsDrawn<G, T>(
  groups: readonly G[],
  entriesOf: (group: G) => readonly T[],
  drawn: number
): readonly { readonly entries: readonly T[]; readonly group: G }[] {
  let left = drawn;
  return groups.flatMap((group) => {
    const entries = entriesOf(group).slice(0, left);
    left -= entries.length;
    return entries.length === 0 ? [] : [{ entries, group }];
  });
}

/** Moves the focus to `entry`, the first entry a press of Show more drew: to its first link or
 *  button, and where it holds none, a label or a step's run, to the entry itself, which then
 *  takes a focus moved to it and stays out of the tab order (`tabindex` -1), as a heading of
 *  Details the focus is handed to does. */
function focusEntry(entry: Element | null | undefined): void {
  if (!(entry instanceof HTMLElement)) return;
  const control = entry.matches(ENTRY_CONTROLS)
    ? entry
    : entry.querySelector<HTMLElement>(ENTRY_CONTROLS);
  if (control !== null) {
    control.focus();
    return;
  }
  if (!entry.hasAttribute("tabindex")) entry.setAttribute("tabindex", "-1");
  entry.focus();
}

/** Show more, on a line of its own under a list's entries: how many entries are left, "Show more
 *  (25 left)" (`ShowMoreWords`), in the look of the history's own control (`IssueHistory.tsx`). */
function ShowMore({
  className,
  left,
  onMore,
}: {
  className: string;
  left: number;
  onMore: () => void;
}): ReactNode {
  return (
    <div className={`w-full ${className}`}>
      <Button
        className={SHOW_MORE_CONTROL}
        onClick={onMore}
        type="button"
        variant="ghost"
        {...pageChrome}
      >
        <ShowMoreWords count={left} />
      </Button>
    </div>
  );
}

/** The words of Show more, the list's and the history's: "Show more" and `count`, drawn
 *  for how many entries are left, " (25 left)". They are one child of the control, so the space
 *  before the count holds below 1280 px where a pointer of the device is coarse. There
 *  `styles.css` makes the button a flex box, which drops a space between two of its children. */
export function ShowMoreWords({
  count,
  historyLeft = false,
}: {
  count: number | string;
  historyLeft?: boolean;
}): ReactNode {
  return (
    <span>
      {CONTROL_LABELS.show_more}
      {" ("}
      <span data-history-left={historyLeft ? "" : undefined} {...authorText}>
        {count}
      </span>{" "}
      {CONTROL_LABELS.show_more_left})
    </span>
  );
}

/** One named section of the panel's properties, open or closed by its own one control. A closed
 *  section keeps its rows on the page and hides them (`hidden`: out of view, out of the tab order
 *  and out of the accessibility tree), so what a reader sees is what the page holds, and what a
 *  row holds of its own - a draft, an open form, a refusal said in the row - is still there when
 *  the section opens again, as the panel's is when Details does (`slots/details.tsx`). */
export function PropertySection({
  children,
  drawerBox,
  headingRef,
  name,
  sections,
}: {
  children: ReactNode;
  /** The drawer's `aside` the panel is placed in, which a request for a row is sent to. */
  drawerBox: HTMLElement | null;
  /** Takes the section's heading, its own control, so a focus can be handed to it. */
  headingRef?: Ref<HTMLButtonElement>;
  name: MarginSection;
  sections: MarginSections;
}): ReactNode {
  const open = sections.isOpen(name);
  // A control elsewhere on the page that opens Details at one of this section's rows asks the
  // drawer for that row before it looks for it (`useOpenDetailsAt` sends
  // `DETAILS_ROW_REQUEST_EVENT`). A closed section opens for it as its heading opens it, so the
  // reader's kept choice follows, and in the same task, so the row is no longer hidden when the
  // control looks for it and its control takes the focus.
  const latest = useRef(sections);
  latest.current = sections;
  useEffect(() => {
    if (drawerBox === null) return;
    const openForRow = (event: Event) => {
      if (
        !(event instanceof CustomEvent) ||
        !SECTION_ROWS[name].includes(event.detail) ||
        latest.current.isOpen(name)
      ) {
        return;
      }
      flushSync(() => latest.current.toggle(name));
    };
    drawerBox.addEventListener(DETAILS_ROW_REQUEST_EVENT, openForRow);
    return () => drawerBox.removeEventListener(DETAILS_ROW_REQUEST_EVENT, openForRow);
  }, [drawerBox, name]);
  return (
    <section data-margin-section={name}>
      <h2>
        <Button
          aria-expanded={open}
          className="flex min-h-11 w-full items-center justify-between gap-2 px-0 type-meta font-semibold tracking-wider uppercase text-text-muted md:min-h-8"
          onClick={() => sections.toggle(name)}
          ref={headingRef}
          type="button"
          variant="ghost"
          {...pageChrome}
        >
          <span>{MARGIN_SECTION_NAMES[name]}</span>
          <span aria-hidden="true">{open ? "−" : "+"}</span>
        </Button>
      </h2>
      <div className="flex min-w-0 flex-col" hidden={!open}>
        {children}
      </div>
    </section>
  );
}

/** The one text glyph of Details' rows drawn smaller than the row's text, so that it fits its
 *  14 px column (`Row`'s `w-3.5`): the page's typeface (`Dispatch Inter`, `styles.css`) draws ⊘
 *  19 px wide at the row's 14 px, to 2 px from the row's name, and 13 px wide at 9 px. Every
 *  other text glyph fits at the row's size, and each icon is drawn to the column. */
export const SMALL_GLYPH = "⊘";

/** The Status row's shape: that of a status in motion, as the prototype draws the row, which the
 *  page's one status icon draws (`StatusGlyph`). It is named through `statusGlyph`, since the
 *  character that names it is no character the page draws as text. */
export const STATUS_ROW_SHAPE = statusGlyph("in_progress");
export type DetailsGlyph =
  | "status"
  | "priority"
  | "assignee"
  | "labels"
  | "advances"
  | "parent"
  | "due-date"
  | "blocked-by"
  | "blocks"
  | "repository"
  | "pull-request"
  | "external-links"
  | "claim"
  | "route"
  | "components"
  | "tasks"
  | "opened-by"
  | "approval"
  | "files";

function renderDetailsGlyph(glyph: DetailsGlyph): ReactNode {
  switch (glyph) {
    case "status":
      return <StatusGlyph glyph={STATUS_ROW_SHAPE} />;
    case "priority":
      return UPRIGHT_BAR;
    case "assignee":
      return "●";
    case "labels":
      return "#";
    case "advances":
    case "external-links":
      return "↗";
    case "parent":
      return "↑";
    case "due-date":
      return CALENDAR_PAGE;
    case "blocked-by":
      return SMALL_GLYPH;
    case "blocks":
      return CIRCLED_DOT;
    case "repository":
      return HOUSE;
    case "pull-request":
      return RIGHT_OVER_LEFT_ARROWS;
    case "claim":
      return FLAG;
    case "route":
      return "→";
    case "components":
      return GRID_SQUARE;
    case "tasks":
      return TICKED_BOX;
    case "opened-by":
      return SMILING_FACE;
    case "approval":
    case "files":
      return LINED_SQUARE;
  }
}

/**
 * One row of Details (the prototype's `.frow`): a column of 112 px with the property's shape
 * and its name, and the value beside it; a `wide` row is one column, for a property whose own
 * control names it. `row` names the row a control elsewhere opens Details at (`details-rows.ts`),
 * and `valueRef` takes the box of the row's value.
 */
export function Row({
  children,
  glyph,
  label,
  labelCount,
  row,
  testId,
  valueRef,
  wide = false,
}: {
  children: ReactNode;
  glyph?: DetailsGlyph;
  label?: string;
  labelCount?: number;
  row?: DetailsRow;
  /** The row's `data-testid`, by which the page's tests and its browser tests find it. */
  testId?: string;
  valueRef?: Ref<HTMLDivElement>;
  wide?: boolean;
}): ReactNode {
  return (
    <div
      className={`grid min-w-0 gap-2 border-b border-border py-2 type-body ${
        wide ? "grid-cols-1" : "grid-cols-[112px_minmax(0,1fr)]"
      }`}
      data-details-property={
        labelCount === undefined && label !== undefined ? label : (row ?? testId)
      }
      data-testid={testId}
      {...(row === undefined ? {} : { [DETAILS_ROW_ATTRIBUTE]: row })}
    >
      {label === undefined ? null : (
        <div className="flex min-w-0 items-start gap-2 text-text-muted">
          <span
            aria-hidden="true"
            className={`w-5 shrink-0 text-center ${glyph === "blocked-by" ? "type-meta" : ""}`}
          >
            {glyph === undefined ? null : renderDetailsGlyph(glyph)}
          </span>
          <span className="min-w-0" {...pageChrome}>
            {label}
            {labelCount === undefined ? null : (
              <>
                {" · "}
                <span {...authorText}>{labelCount}</span>
              </>
            )}
          </span>
        </div>
      )}
      <div
        className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 [overflow-wrap:break-word] text-text"
        ref={valueRef}
      >
        {children}
      </div>
    </div>
  );
}
