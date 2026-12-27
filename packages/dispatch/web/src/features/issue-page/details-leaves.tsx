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

import { statusGlyph } from "../../components/list/status-glyph";
import { ListMoreControl, type ListMoreValue, ShowMoreLabel } from "../../components/ShowMore";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { IssueLine } from "./BlockedByControl";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "./details-rows";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { MarginSections } from "./useMarginSections";

const LIST_PAGE = 20;

const LIST_MORE_WORDS = {
  authorText,
  pageChrome,
  show_more: CONTROL_LABELS.show_more,
  show_more_left: CONTROL_LABELS.show_more_left,
};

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
      <ListMoreControl more={pages.more(issues.length)} />
    </div>
  );
}

export interface ListPages<E extends Element> {
  readonly drawn: number;
  readonly list: RefObject<E | null>;
  readonly more: (count: number, options?: ListMore) => ListMoreValue | null;
  readonly reveal: (count: number) => void;
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
  readonly next?: () => Promise<boolean>;
  readonly counted?: boolean;
  readonly retryTarget?: () => Element | null | undefined;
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
    more: (
      count,
      {
        counted = true,
        entry = (index: number) => list.current?.children[index],
        next,
        retryTarget,
      } = {}
    ) => {
      if (count <= drawn && next === undefined) return null;
      return {
        held: busy,
        left: counted && count > drawn ? count - drawn : undefined,
        onMore: () => {
          let available = next === undefined;
          void press({
            draw: () => {
              if (available) {
                reveal(drawn + LIST_PAGE);
              }
            },
            focusTarget: () => (available ? entry(drawn) : retryTarget?.()),
            read:
              next === undefined
                ? undefined
                : async () => {
                    available = await next();
                  },
          });
        },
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

export const STATUS_ROW_SHAPE = statusGlyph("in_progress");

export function Row({
  children,
  glyph,
  label,
  row,
  testId,
  valueRef,
  wide = false,
}: {
  children: ReactNode;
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
      } ${pageRowBorder}`}
      data-details-property={typeof label === "string" ? label : (row ?? testId)}
      data-testid={testId}
      {...(row === undefined ? {} : { [DETAILS_ROW_ATTRIBUTE]: row })}
    >
      {label === undefined ? null : (
        <div className={`flex min-w-0 items-start gap-[7px] ${pageQuietText}`}>
          <span
            aria-hidden="true"
            className={`w-3.5 shrink-0 text-center ${glyph === SMALL_GLYPH ? "text-[9px]" : ""}`}
          >
            {glyph}
          </span>
          <span className="min-w-0" {...pageChrome}>
            {label}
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
