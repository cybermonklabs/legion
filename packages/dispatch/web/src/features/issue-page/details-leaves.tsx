import { type ReactNode, type Ref, type RefObject, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { StatusGlyph } from "../../components/list/status";
import { pageRowBorder } from "../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  pressClearance,
  pressClearanceRow,
} from "../../theme/shell-classes";
import { IssueLine } from "./BlockedByControl";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "./details-rows";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { MarginSections } from "./useMarginSections";

const LIST_PAGE = 20;

export const ENTRY_CONTROLS = "a[href], button:not(:disabled)";

export const SHOW_MORE_CONTROL = `dispatch-inline-link text-xs font-medium underline ${pageMutedText}`;

const SECTION_ROWS: Readonly<Record<MarginSection, readonly DetailsRow[]>> = {
  development: ["labels", "parent", "route"],
  people: ["collaborators"],
  references: [],
};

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

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (
    count: number,
    entry?: (index: number) => Element | null | undefined,
    className?: string
  ) => ReactNode;
}

export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  const [drawn, setDrawn] = useState(LIST_PAGE);
  const list = useRef<E>(null);
  return {
    drawn,
    list,
    more: (count, entry = (index) => list.current?.children[index], className = "") =>
      count <= drawn ? null : (
        <ShowMore
          className={className}
          left={count - drawn}
          onMore={() => {
            flushSync(() => setDrawn(drawn + LIST_PAGE));
            focusEntry(entry(drawn));
          }}
        />
      ),
  };
}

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
      <button className={SHOW_MORE_CONTROL} onClick={onMore} type="button" {...pageChrome}>
        <ShowMoreWords count={<span {...authorText}>{left}</span>} />
      </button>
    </div>
  );
}

export function ShowMoreWords({ count }: { count: ReactNode }): ReactNode {
  return (
    <span>
      {CONTROL_LABELS.show_more}
      {" ("}
      {count} {CONTROL_LABELS.show_more_left})
    </span>
  );
}

export function PropertySection({
  children,
  drawerBox,
  headingRef,
  name,
  sections,
}: {
  children: ReactNode;
  drawerBox: HTMLElement | null;
  headingRef?: Ref<HTMLButtonElement>;
  name: MarginSection;
  sections: MarginSections;
}): ReactNode {
  const open = sections.isOpen(name);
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
        <button
          aria-expanded={open}
          className={`flex min-h-11 w-full items-center justify-between gap-2 text-xs leading-4 font-semibold tracking-[0.08em] uppercase md:min-h-8 ${pageQuietText}`}
          onClick={() => sections.toggle(name)}
          ref={headingRef}
          type="button"
          {...pageChrome}
        >
          <span>{MARGIN_SECTION_NAMES[name]}</span>
          <span aria-hidden="true">{open ? "−" : "+"}</span>
        </button>
      </h2>
      <div className="flex min-w-0 flex-col" hidden={!open}>
        {children}
      </div>
    </section>
  );
}

export const SMALL_GLYPH = "⊘";

export const STATUS_ROW_GLYPH = <StatusGlyph decorative status="in_progress" testId={false} />;

export function Row({
  children,
  clearsPresses = false,
  glyph,
  label,
  row,
  testId,
  valueRef,
  wide = false,
}: {
  children: ReactNode;
  clearsPresses?: boolean;
  glyph?: ReactNode;
  label?: ReactNode;
  row?: DetailsRow;
  testId?: string;
  valueRef?: Ref<HTMLDivElement>;
  wide?: boolean;
}): ReactNode {
  return (
    <div
      className={`grid min-w-0 gap-2.5 border-b py-2 text-sm leading-5 ${
        wide ? "grid-cols-1" : "grid-cols-[112px_minmax(0,1fr)]"
      } ${clearsPresses ? `${pressClearanceRow} ` : ""}${pageRowBorder}`}
      data-details-property={typeof label === "string" ? label : (row ?? testId)}
      data-testid={testId}
      {...(row === undefined ? {} : { [DETAILS_ROW_ATTRIBUTE]: row })}
    >
      {label === undefined ? null : (
        <div className={`flex min-w-0 items-start gap-[7px] ${pageQuietText}`}>
          <span
            aria-hidden="true"
            // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's glyph size, kept as is so the small glyph stays inside its column
            className={`w-4 shrink-0 text-center ${glyph === SMALL_GLYPH ? "text-[9px]" : ""}`}
          >
            {glyph}
          </span>
          <span className="min-w-0" {...pageChrome}>
            {label}
          </span>
        </div>
      )}
      <div
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:break-word] ${clearsPresses ? `${pressClearance} ` : ""}${pageInkText}`}
        ref={valueRef}
      >
        {children}
      </div>
    </div>
  );
}
