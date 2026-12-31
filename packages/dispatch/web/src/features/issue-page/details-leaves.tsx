import { PaletteScope, TextButton } from "@legion/design/ui";
import {
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { StatusGlyph } from "../../components/list/status";
import { ListMoreControl, type ListMoreValue, ShowMoreLabel } from "../../components/ShowMore";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText, pageQuietText, pressClearanceRow } from "../../theme/shell-classes";
import { IssueLine } from "./BlockedByControl";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "./details-rows";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { MarginSections } from "./useMarginSections";

const LIST_PAGE = 20;

export const LIST_MORE_WORDS = {
  authorText,
  pageChrome,
  loading_more: CONTROL_LABELS.loading_more,
  show_more: CONTROL_LABELS.show_more,
  show_more_left: CONTROL_LABELS.show_more_left,
};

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
      <ListMoreControl more={pages.more(issues.length)} />
    </div>
  );
}

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (count: number, options?: ListMore) => ListMoreValue | null;
  readonly reveal: (count: number) => void;
  readonly words: ListMoreValue["words"];
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
}

export function useListPages<E extends Element = HTMLElement>(): ListPages<E> {
  const [drawn, setDrawn] = useState(LIST_PAGE);
  const { busy, press } = usePressAndFocus();
  const list = useRef<E>(null);
  const reveal = useCallback((count: number) => setDrawn(Math.max(LIST_PAGE, count)), []);
  return {
    drawn,
    list,
    reveal,
    words: LIST_MORE_WORDS,
    more: (count, { entry = (index: number) => list.current?.children[index] } = {}) => {
      if (count <= drawn) return null;
      return {
        held: busy,
        left: count - drawn,
        onMore: () =>
          void press({
            draw: () => reveal(drawn + LIST_PAGE),
            focusTarget: () => entry(drawn),
          }),
        words: LIST_MORE_WORDS,
      };
    },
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
        className={`relative flex min-h-11 text-xs font-semibold md:min-h-8 any-pointer-coarse:min-h-11 ${pageQuietText}`}
      >
        <PaletteScope name="page">
          <TextButton
            aria-expanded={open}
            onClick={() => sections.toggle(name)}
            ref={headingRef}
            tone="inherit"
            wrap
            {...pageChrome}
          >
            <span className="block pr-4">{MARGIN_SECTION_NAMES[name]}</span>
          </TextButton>
        </PaletteScope>
        <span
          aria-hidden="true"
          className="pointer-events-none absolute top-1/2 right-0 -translate-y-1/2"
          {...pageChrome}
        >
          {open ? "−" : "+"}
        </span>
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
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:break-word] ${pageInkText}`}
        ref={valueRef}
      >
        {children}
      </div>
    </div>
  );
}
