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

import { heldPress } from "../../components/held-press";
import { statusGlyph } from "../../components/list/status-glyph";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { IssueLine } from "./BlockedByControl";
import { DETAILS_ROW_ATTRIBUTE, DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "./details-rows";
import { authorText, MARGIN_SECTION_NAMES, type MarginSection, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { MarginSections } from "./useMarginSections";

const LIST_PAGE = 20;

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
  readonly more: (count: number, options?: ListMore) => ReactNode;
  readonly reveal: (count: number) => void;
}

export interface ListMore {
  readonly entry?: (index: number) => Element | null | undefined;
  readonly className?: string;
  readonly next?: () => Promise<number | false>;
  readonly counted?: boolean;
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
        className = "",
        counted = true,
        entry = (index: number) => list.current?.children[index],
        next,
      } = {}
    ) => {
      if (count <= drawn && next === undefined) return null;
      return (
        <ShowMore
          className={className}
          held={busy}
          left={counted && count > drawn ? count - drawn : undefined}
          onMore={() => {
            let available: number | false = next === undefined ? drawn + LIST_PAGE : false;
            void press({
              draw: () => {
                if (available !== false) {
                  reveal(Math.min(drawn + LIST_PAGE, available));
                }
              },
              focusTarget: () => (available === false ? undefined : entry(drawn)),
              read:
                next === undefined
                  ? undefined
                  : async () => {
                      available = await next();
                    },
            });
          }}
        />
      );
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

function ShowMore({
  className,
  held,
  left,
  onMore,
}: {
  className: string;
  held: boolean;
  left: number | undefined;
  onMore: () => void;
}): ReactNode {
  return (
    <div className={`w-full ${className}`}>
      <button
        className={`${SHOW_MORE_CONTROL} refused:opacity-50`}
        {...heldPress(held, onMore)}
        type="button"
        {...pageChrome}
      >
        {left === undefined ? (
          <span>{CONTROL_LABELS.show_more}</span>
        ) : (
          <ShowMoreWords count={<span {...authorText}>{left}</span>} />
        )}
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
