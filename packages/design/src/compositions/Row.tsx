import type { AriaAttributes } from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person } from "../forms/Person";
import { Status } from "../forms/Status";
import { Time } from "../forms/Time";
import type { KindValue, PersonValue, StatusValue, TimeValue } from "../forms/types";
import { CompactRow, type CompactRowProps, type RowFrameProps, type RowKind } from "./CompactRow";
import {
  type ActionValue,
  PlaceActions,
  PlaceStatusMessage,
  type StatusMessageValue,
  type StatusTone,
} from "./places";

export type {
  CompactRowProps,
  RowApproval,
  RowKind,
  RowReference,
  RowSelection,
} from "./CompactRow";

export const ROW_MAX_DEPTH = 6;

/** One 28 px indent per level; deeper outlines keep the same last indent. */
export function rowIndentPx(depth: number): number {
  return 28 * (Number.isNaN(depth) ? 0 : Math.min(Math.max(0, Math.floor(depth)), ROW_MAX_DEPTH));
}

const STATES = {
  idle: [undefined, "muted"],
  pending: ["Pending", "muted"],
  saving: ["Saving…", "muted"],
  saved: ["Saved", "muted"],
  failed: ["Could not save.", "danger"],
  conflict: ["Changed elsewhere", "danger"],
  proposed: ["Proposed", "attention"],
  settled: ["Settled", "success"],
  overtaken: ["Overtaken", "muted"],
} as const satisfies Record<string, readonly [string | undefined, StatusTone]>;

export type RowStatusState = keyof typeof STATES;

export interface RowStatus {
  readonly state: RowStatusState;
  readonly word?: string;
  readonly detail?: string;
}

export type RowMark = StatusValue | KindValue | { readonly bullet: true };

export interface RowFold {
  readonly expanded: boolean;
  readonly label: string;
  readonly onToggle: () => void;
}

export interface RowTreeItem {
  readonly level: number;
  readonly expanded?: boolean;
  readonly current?: AriaAttributes["aria-current"];
}

export interface RowContextLine {
  readonly id: string;
  readonly label?: string;
  readonly text: string;
}

export interface GeneralRowProps extends RowFrameProps {
  readonly layout?: "general";
  readonly title?: string;
  readonly href?: string;
  readonly depth?: number;
  readonly mark?: RowMark;
  readonly fold?: RowFold;
  readonly status?: RowStatusState | RowStatus | StatusMessageValue;
  readonly kind?: RowKind;
  readonly author?: PersonValue;
  readonly time?: TimeValue;
  readonly contextLines?: readonly RowContextLine[];
  readonly actions?: readonly ActionValue[];
  readonly selected?: boolean;
  readonly sizing?: "fill" | "content";
  readonly treeItem?: RowTreeItem;
}

export type RowProps = GeneralRowProps | CompactRowProps;

function rowMessage(status: GeneralRowProps["status"]): StatusMessageValue | undefined {
  if (status === undefined) return undefined;
  if (typeof status === "object" && !("state" in status)) return status;
  const [fallback, tone] = STATES[typeof status === "string" ? status : status.state];
  const word = typeof status === "string" ? fallback : (status.word ?? fallback);
  if (word === undefined) return undefined;
  const detail = typeof status === "string" ? undefined : status.detail;
  return detail === undefined ? { word, tone } : { word, tone, detail };
}

function Mark({ mark, foldExpanded }: { readonly mark: RowMark; readonly foldExpanded?: boolean }) {
  if ("bullet" in mark) {
    return (
      <svg aria-hidden="true" className="size-4 shrink-0 text-text-muted" viewBox="0 0 16 16">
        {foldExpanded === false && <circle className="fill-border" cx="8" cy="8" r="7.5" />}
        <circle cx="8" cy="8" fill="currentColor" r="3.5" />
      </svg>
    );
  }
  if ("domain" in mark) return <Status value={mark} />;
  return (
    <span aria-label={mark.word} className="inline-flex" role="img">
      <Kind markOnly value={mark} />
    </span>
  );
}

const BULLET_MARK = { bullet: true } as const;

const GENERAL_LINE = "flex min-h-9 items-center md:min-h-7 md:any-pointer-coarse:min-h-9";

/** Draws the typed places inside the host's list or outline. No navigation or writes live here. */
export function Row(props: RowProps) {
  if (props.layout === "compact") return <CompactRow {...props} />;
  const {
    layout = "general",
    title,
    href,
    depth = 0,
    mark,
    fold,
    status,
    kind,
    author,
    time,
    contextLines,
    actions,
    selected,
    sizing = "fill",
    treeItem,
    className,
    children,
    ...host
  } = props;
  const message = rowMessage(status);
  const typedMark = mark !== undefined && !("bullet" in mark);
  const hasHeading =
    title !== undefined ||
    mark !== undefined ||
    fold !== undefined ||
    status !== undefined ||
    kind !== undefined ||
    author !== undefined ||
    time !== undefined ||
    (actions?.length ?? 0) > 0 ||
    (contextLines?.length ?? 0) > 0;
  return (
    <div
      {...host}
      className={`min-w-0 rounded-md data-selected:bg-surface-hover data-selected:shadow-[0_0_0_1px_var(--color-border),inset_3px_0_0_var(--color-text-muted)] ${sizing === "content" ? "w-fit max-w-full" : ""} ${className ?? ""}`}
      data-design-focus=""
      data-row-layout={layout}
      data-selected={selected ? "" : undefined}
      {...(treeItem === undefined
        ? {}
        : {
            role: "treeitem",
            "aria-level": treeItem.level,
            "aria-expanded": treeItem.expanded,
            "aria-current": treeItem.current,
          })}
    >
      {hasHeading && (
        <div
          className="grid min-w-0 grid-cols-[18px_minmax(0,1fr)_fit-content(40%)] items-start gap-x-2 max-[768px]:gap-x-1.5 max-[761px]:grid-cols-[16px_minmax(0,1fr)]"
          data-row-heading=""
          style={{ paddingInlineStart: `${rowIndentPx(depth)}px` }}
        >
          <div
            className={`${GENERAL_LINE} col-start-1 row-start-1 justify-center`}
            data-row-part="mark"
          >
            {fold === undefined ? (
              mark !== undefined && <Mark mark={mark} />
            ) : (
              <>
                {/* On a phone the target reaches left of the mark column, not into the words. */}
                <button
                  aria-expanded={fold.expanded}
                  aria-label={fold.label}
                  className="flex h-6 w-[18px] shrink-0 cursor-pointer items-center justify-center rounded-sm max-[761px]:w-6"
                  data-design-focus=""
                  onClick={fold.onToggle}
                  type="button"
                >
                  <span
                    aria-hidden="true"
                    className={
                      typedMark && !fold.expanded
                        ? "inline-flex rounded-full shadow-[0_0_0_4px_var(--color-border)]"
                        : "inline-flex"
                    }
                  >
                    <Mark foldExpanded={fold.expanded} mark={mark ?? BULLET_MARK} />
                  </span>
                </button>
                {typedMark && (
                  <span className="sr-only">
                    <Mark mark={mark} />
                  </span>
                )}
              </>
            )}
          </div>
          <div className="col-start-2 row-start-1 min-w-0">
            <div className={`${GENERAL_LINE} min-w-0 text-sm leading-prose`} data-row-part="words">
              <span className="min-w-0 wrap-anywhere">
                {href === undefined ? title : <Link href={href}>{title}</Link>}
              </span>
            </div>
            {contextLines !== undefined && contextLines.length > 0 && (
              <div
                className="min-w-0 text-xs wrap-anywhere text-text-muted"
                data-row-part="context"
              >
                {contextLines.map((line) => (
                  <p data-row-context={line.id} key={line.id}>
                    {line.label !== undefined && <span>{line.label} </span>}
                    {line.text}
                  </p>
                ))}
              </div>
            )}
            {actions !== undefined && actions.length > 0 && (
              <div
                className={`${GENERAL_LINE} min-w-0 flex-wrap gap-2 [&>button]:max-w-full [&>button]:wrap-anywhere [&>button]:whitespace-normal`}
                data-row-part="actions"
              >
                <PlaceActions actions={actions} />
              </div>
            )}
          </div>
          {/* The issue outline's margin is right of the words, or under them on a phone. The
              action line belongs to the words column, independently of the margin's status. */}
          <div className="col-start-3 row-start-1 min-w-0 wrap-anywhere max-[761px]:col-start-2 max-[761px]:row-start-2 max-[761px]:flex max-[761px]:flex-wrap max-[761px]:items-baseline max-[761px]:gap-x-1.5">
            <div
              className="flex min-h-4 min-w-0 flex-wrap items-baseline gap-x-1.5 min-[761px]:justify-end"
              data-row-part="attribution"
            >
              {kind !== undefined && <Kind value={kind} />}
              {author !== undefined && <Person value={author} />}
              {time !== undefined && <Time value={time} />}
            </div>
            <div
              className="flex min-h-4 min-w-0 flex-wrap items-baseline gap-1 min-[761px]:ms-auto min-[761px]:w-45 min-[761px]:max-w-full min-[761px]:justify-end"
              data-row-part="status"
            >
              {message !== undefined && <PlaceStatusMessage message={message} />}
            </div>
          </div>
        </div>
      )}
      {children}
    </div>
  );
}
