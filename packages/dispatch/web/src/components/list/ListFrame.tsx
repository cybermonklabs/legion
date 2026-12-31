import { DisclosureButton } from "@legion/design/ui";
import { useVirtualizer, useWindowVirtualizer, type Virtualizer } from "@tanstack/react-virtual";
import {
  type CSSProperties,
  createContext,
  Fragment,
  type ReactNode,
  type Ref,
  type RefObject,
} from "react";

import {
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { TruncatedText } from "../TruncatedText";

export const HAND_OFF_CONTAINER_ATTRIBUTE = "data-hand-off-container";

export const HAND_OFF_CONTAINER = { [HAND_OFF_CONTAINER_ATTRIBUTE]: "" } as const;

export const WINDOW_OVERSCAN = 12;

export type FrameWindow = Virtualizer<HTMLDivElement, Element>;

export function useFrameWindow({
  count,
  estimateSize,
  getItemKey,
  overscan,
  scroller,
}: {
  readonly count: number;
  readonly estimateSize: (index: number) => number;
  readonly getItemKey: (index: number) => string;
  readonly overscan: number;
  readonly scroller: RefObject<HTMLDivElement | null>;
}): FrameWindow {
  return useVirtualizer({
    count,
    getScrollElement: () => scroller.current,
    estimateSize,
    getItemKey,
    initialRect: { width: 1000, height: 600 },
    overscan,
  });
}

interface RowWindowOptions {
  readonly count: number;
  readonly estimateSize: (index: number) => number;
  readonly gap: number;
  readonly getItemKey: (index: number) => number | string;
  readonly overscan: number;
  readonly scrollMargin: number;
}

export type RowWindow = Virtualizer<HTMLElement, Element> | Virtualizer<Window, Element>;

export function useBoxWindow({
  scroller,
  ...options
}: RowWindowOptions & {
  readonly scroller: RefObject<HTMLElement | null>;
}): Virtualizer<HTMLElement, Element> {
  return useVirtualizer({ ...options, getScrollElement: () => scroller.current });
}

export function usePageWindow(options: RowWindowOptions): Virtualizer<Window, Element> {
  return useWindowVirtualizer(options);
}

export interface WindowSlot {
  readonly count: number;
  readonly index: number;
  readonly measure: (node: Element | null) => void;
}

export const WindowSlotContext = createContext<WindowSlot | undefined>(undefined);

type FrameBox = {
  readonly "aria-label"?: string;
  readonly className?: string;
  readonly "data-control"?: string;
  readonly "data-testid": string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly style?: CSSProperties;
  readonly tabIndex?: number;
} & (
  | { readonly element: "div"; readonly ref: Ref<HTMLDivElement> }
  | { readonly element: "section"; readonly ref: Ref<HTMLElement> }
);

type ListFrameProps = {
  readonly box: FrameBox;
  readonly children?: ReactNode;
};

export function WindowRows({
  children,
  spacer: Spacer,
  window: lineWindow,
}: {
  readonly children: (index: number, measure: (element: Element | null) => void) => ReactNode;
  readonly spacer: "li" | "tr";
  readonly window: FrameWindow;
}): ReactNode {
  const drawn = lineWindow.getVirtualItems();
  const first = drawn[0];
  const last = drawn.at(-1);
  return (
    <>
      {first ? <Spacer aria-hidden style={{ height: first.start }} /> : null}
      {drawn.map((line) => (
        <Fragment key={line.key}>{children(line.index, lineWindow.measureElement)}</Fragment>
      ))}
      {last ? (
        <Spacer aria-hidden style={{ height: lineWindow.getTotalSize() - last.end }} />
      ) : null}
    </>
  );
}

export function ListFrame({ box, children }: ListFrameProps): ReactNode {
  const attributes = {
    "aria-label": box["aria-label"],
    className: box.className,
    ...box.marks,
    "data-control": box["data-control"],
    "data-list-part": "list-frame",
    "data-testid": box["data-testid"],
    style: box.style,
    tabIndex: box.tabIndex,
  };
  return box.element === "section" ? (
    <section {...attributes} ref={box.ref}>
      {children}
    </section>
  ) : (
    <div {...attributes} ref={box.ref}>
      {children}
    </div>
  );
}

interface GroupToggle {
  readonly expanded: boolean;
  readonly label: string;
  readonly onToggle: () => void;
}

interface TableGroupRow extends GroupToggle {
  readonly form: "table";
  readonly children?: ReactNode;
  readonly columns: number;
  readonly continued: boolean;
  readonly count?: string;
  readonly index: number;
  readonly measure: (element: Element | null) => void;
  readonly title: string | null;
  readonly width: number;
}

interface ListGroupHeading extends GroupToggle {
  readonly form: "list";
}

export function ListGroupRow(props: TableGroupRow | ListGroupHeading): ReactNode {
  if (props.form === "list") {
    const { expanded, label, onToggle } = props;
    return (
      <li
        className={`flex h-9 items-center rounded-md px-2 any-pointer-coarse:h-11 ${surfaceMutedBg}`}
      >
        <h2
          // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
          className={`min-w-0 text-xs font-semibold tracking-wide uppercase ${textMutedOnSurfaceMuted}`}
        >
          <DisclosureButton
            data-list-group-toggle=""
            dense
            onClick={onToggle}
            open={expanded}
            tone="inherit"
          >
            <TruncatedText title={label}>{label}</TruncatedText>
          </DisclosureButton>
        </h2>
      </li>
    );
  }
  return <TableGroupLine {...props} />;
}

function TableGroupLine({
  children,
  columns,
  continued,
  count,
  expanded,
  index,
  label,
  measure,
  onToggle,
  title,
  width,
}: TableGroupRow): ReactNode {
  return (
    <tr {...HAND_OFF_CONTAINER} className={surfaceMutedBg} data-index={index} ref={measure}>
      <td className="h-9 px-2 py-0" colSpan={columns}>
        <div
          className="sticky left-0 flex flex-wrap items-center gap-x-4 gap-y-1"
          style={{ width }}
        >
          <span
            className={`flex min-w-0 items-center font-semibold any-pointer-coarse:min-h-11 ${textPrimaryOnCanvas}`}
          >
            <DisclosureButton
              aria-label={label}
              data-list-group-toggle=""
              dense
              onClick={onToggle}
              open={expanded}
              tone="inherit"
            >
              {title === null ? null : (
                <TruncatedText className="max-w-max shrink-0 grow basis-16" title={title}>
                  {title}
                </TruncatedText>
              )}
              {continued ? (
                <span
                  className={`shrink-0 font-normal whitespace-nowrap ${textMutedOnSurfaceMuted}`}
                >
                  (continued)
                </span>
              ) : null}
              {count === undefined ? null : (
                <TruncatedText
                  className={`min-w-0 font-normal ${textMutedOnSurfaceMuted}`}
                  title={count}
                >
                  {count}
                </TruncatedText>
              )}
            </DisclosureButton>
          </span>
          {children}
        </div>
      </td>
    </tr>
  );
}
