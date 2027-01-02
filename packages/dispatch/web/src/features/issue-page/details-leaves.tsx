import { DisclosureButton, PaletteScope } from "@legion/design/ui";
import { type ReactNode, type Ref, useEffect, useRef } from "react";
import { flushSync } from "react-dom";

import { StatusGlyph } from "../../components/list/status";
import {
  ListMoreControl,
  type ListPages,
  ShowMoreLabel,
  useShowMorePages,
} from "../../components/ShowMore";
import { SHOW_MORE_WORDS } from "../../components/show-more-words";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText, pageQuietText, pressClearanceRow } from "../../theme/shell-classes";
import type { ReadAgainFocus } from "../doc/read-again-focus";
import { IssueLine } from "./BlockedByControl";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "./details-rows";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import type { MarginSections } from "./useMarginSections";

export const LIST_MORE_WORDS = { authorText, pageChrome, ...SHOW_MORE_WORDS };

const SECTION_ROWS: Readonly<Record<MarginSection, readonly DetailsRow[]>> = {
  development: ["labels", "parent", "route"],
  people: ["collaborators"],
  references: [],
};

export function IssueList({
  issues,
  pages,
}: {
  issues: readonly { readonly key: string; readonly title: string | undefined }[];
  pages: ListPages<HTMLDivElement>;
}): ReactNode {
  return (
    <div className="flex w-full min-w-0 flex-col gap-1" ref={pages.list}>
      {issues.slice(0, pages.drawn).map((one) => (
        <IssueLine issueKey={one.key} key={one.key} title={one.title} />
      ))}
      <ListMoreControl more={pages.more(issues.length)} />
    </div>
  );
}

export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  return useShowMorePages<E>(LIST_MORE_WORDS);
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

export function ShowMoreWords({ children }: { children: ReactNode }): ReactNode {
  return <ShowMoreLabel words={LIST_MORE_WORDS}>{children}</ShowMoreLabel>;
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
      <h2
        className={`grid min-h-11 grid-cols-1 text-xs font-semibold md:min-h-8 any-pointer-coarse:min-h-11 ${pageQuietText}`}
      >
        <PaletteScope name="page">
          <DisclosureButton
            dense
            onClick={() => sections.toggle(name)}
            open={open}
            ref={headingRef}
            {...pageChrome}
          >
            {MARGIN_SECTION_NAMES[name]}
          </DisclosureButton>
        </PaletteScope>
      </h2>
      <div className="flex min-w-0 flex-col" hidden={!open}>
        {children}
      </div>
    </section>
  );
}

export const STATUS_ROW_GLYPH = <StatusGlyph decorative status="in_progress" testId={false} />;

export function Row({
  children,
  clearsPresses = false,
  count,
  glyph,
  label,
  row,
  testId,
  valueFocus,
  valueRef,
  wide = false,
}: {
  children: ReactNode;
  clearsPresses?: boolean;
  count?: number;
  glyph?: ReactNode;
  label?: string;
  row?: DetailsRow;
  testId?: string;
  valueFocus?: ReadAgainFocus;
  valueRef?: Ref<HTMLDivElement>;
  wide?: boolean;
}): ReactNode {
  return (
    <div
      className={`grid min-w-0 gap-2 border-b py-2 text-sm ${
        wide ? "grid-cols-1" : "grid-cols-[112px_minmax(0,1fr)]"
      } ${clearsPresses ? `${pressClearanceRow} ` : ""}${pageRowBorder}`}
      data-details-property={label ?? row ?? testId}
      data-testid={testId}
      {...(row === undefined ? {} : { [DETAILS_ROW_ATTRIBUTE]: row })}
    >
      {label === undefined ? null : (
        <div className={`flex min-w-0 items-start gap-[7px] ${pageQuietText}`}>
          <span aria-hidden="true" className="w-4 shrink-0 text-center">
            {glyph}
          </span>
          <span className="min-w-0" {...pageChrome}>
            {label}
            {count === undefined ? null : (
              <>
                {" · "}
                <span {...authorText}>{count}</span>
              </>
            )}
          </span>
        </div>
      )}
      <div
        {...(valueFocus === undefined
          ? {}
          : { ...valueFocus, style: { outline: "none" }, tabIndex: -1 })}
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:break-word] ${pageInkText}`}
        ref={valueRef}
      >
        {children}
      </div>
    </div>
  );
}
