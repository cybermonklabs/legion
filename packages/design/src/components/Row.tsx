import type { AriaAttributes, ComponentPropsWithRef, ReactNode } from "react";
import { SIZES } from "../theme/tokens";
import { Button } from "./Button";
import {
  type CardHeaderAction,
  type CardHeaderStatusTone,
  HeaderActions,
  HeaderStatusMessage,
} from "./CardHeader";
import { Kind } from "./forms/Kind";
import { Link } from "./forms/Link";
import { Person } from "./forms/Person";
import { Status } from "./forms/Status";
import { Time } from "./forms/Time";
import type { KindValue, PersonValue, StatusValue, TimeValue } from "./forms/types";
import { FOCUS_RING_CLASS } from "./recipes";

/** After six levels the indent stops growing. */
export const ROW_MAX_DEPTH = 6;

/** The row's indent: 28 px a level, from level 0 to level 6. */
export function rowIndentPx(depth: number): number {
  const level = Number.isNaN(depth) ? 0 : Math.min(Math.max(0, Math.floor(depth)), ROW_MAX_DEPTH);
  return level * SIZES.indent;
}

export type RowStatusState = "idle" | "pending" | "saving" | "saved" | "failed" | "conflict";

/** What the row's write or editor is doing; `detail` keeps a long failure readable. */
export interface RowStatus {
  readonly state: RowStatusState;
  readonly word?: string;
  readonly detail?: string;
}

/** A decision line, "Constrained by", another parent: a meta line under the words. */
export interface RowContextLine {
  readonly id: string;
  readonly label?: string;
  readonly text: string;
}

/** The 16 px mark: the node's state mark, its kind's mark, or a bullet. */
export type RowMark = StatusValue | KindValue | { readonly bullet: true };

export interface RowFold {
  readonly expanded: boolean;
  readonly label: string;
  readonly onToggle: () => void;
}

/** Tree semantics only; navigation, focus and folding remain with the host's outline. */
export interface RowTreeItem {
  readonly level: number;
  readonly expanded?: boolean;
  readonly current?: AriaAttributes["aria-current"];
}

export interface RowProps
  extends Omit<
    ComponentPropsWithRef<"div">,
    "title" | "children" | "aria-level" | "aria-expanded" | "aria-current"
  > {
  readonly title?: string;
  readonly href?: string;
  readonly depth?: number;
  readonly mark?: RowMark;
  readonly fold?: RowFold;
  readonly status?: RowStatus;
  readonly kind?: KindValue;
  readonly author?: PersonValue;
  readonly time?: TimeValue;
  readonly contextLines?: readonly RowContextLine[];
  readonly actions?: readonly CardHeaderAction[];
  readonly selected?: boolean;
  /** Content rows keep intrinsic width instead of establishing an inline-size query container. */
  readonly sizing?: "fill" | "content";
  readonly treeItem?: RowTreeItem;
  readonly className?: string;
  /** Rich row content, below the typed heading when one is supplied. */
  readonly children?: ReactNode;
}

const STATUS_WORDS: Readonly<Record<RowStatusState, string | undefined>> = {
  idle: undefined,
  pending: "Pending",
  saving: "Saving…",
  saved: "Saved",
  failed: "Could not save.",
  conflict: "Changed elsewhere",
};

const STATUS_TONES: Readonly<Record<RowStatusState, CardHeaderStatusTone>> = {
  idle: "muted",
  pending: "muted",
  saving: "muted",
  saved: "muted",
  failed: "danger",
  conflict: "danger",
};

/** A first-line part keeps the control's height, so a state that brings a control moves nothing. */
const LINE_CLASS =
  "flex min-h-[var(--size-control-fine)] items-center pointer-coarse:min-h-[var(--size-control-coarse)]";

function MarkView({ mark }: { mark: RowMark }) {
  if ("bullet" in mark)
    return (
      <svg aria-hidden="true" className="size-4 shrink-0 text-text-muted" viewBox="0 0 16 16">
        <circle cx="8" cy="8" r="2" fill="currentColor" stroke="none" />
      </svg>
    );
  if ("domain" in mark) return <Status value={mark} compact />;
  // The kind's word stays the mark's name; the row draws its glyph alone.
  return (
    <span className="inline-flex [&>span>span]:sr-only">
      <Kind value={mark} />
    </span>
  );
}

export interface RowGridProps extends ComponentPropsWithRef<"div"> {
  readonly depth?: number;
}

export type RowPartProps = ComponentPropsWithRef<"div">;

export type RowFoldControlProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "dangerouslySetInnerHTML" | "onToggle" | "aria-label" | "aria-expanded" | "type"
> & {
  readonly fold?: RowFold;
};

/** The one row grid, with the sheet's capped indent; the host keeps its semantic row root. */
export function RowGrid({ depth = 0, className, style, ...props }: RowGridProps) {
  return (
    <div
      {...props}
      className={["design-row relative", className].filter(Boolean).join(" ")}
      style={{ ...style, paddingInlineStart: `${rowIndentPx(depth)}px` }}
    />
  );
}

/** The empty fold place stays reserved; native callbacks and refs belong to its real button. */
export function RowFoldControl({ fold, ...props }: RowFoldControlProps) {
  return (
    <span
      className={`design-row-fold ${LINE_CLASS} min-w-[var(--size-control-fine)] pointer-coarse:min-w-[var(--size-control-coarse)]`}
      data-row-part="fold"
    >
      {fold !== undefined && (
        <Button
          {...props}
          variant="ghost"
          iconOnly
          aria-label={fold.label}
          aria-expanded={fold.expanded}
          onPress={fold.onToggle}
        >
          <svg
            aria-hidden="true"
            className="size-4 shrink-0"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <path d={fold.expanded ? "m4 6 4 4 4-4" : "m6 4 4 4-4 4"} />
          </svg>
        </Button>
      )}
    </span>
  );
}

/** The fixed mark place, separate from the fold control. */
export function RowMarkPart({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={[`design-row-mark ${LINE_CLASS} justify-center`, className]
        .filter(Boolean)
        .join(" ")}
      data-row-part="mark"
    />
  );
}

/** Plain or rich words keep their own children, refs and measurements in the words place. */
export function RowWords({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={[
        "design-row-words flex min-h-[var(--size-control-fine)] flex-col justify-center pointer-coarse:min-h-[var(--size-control-coarse)]",
        className,
      ]
        .filter(Boolean)
        .join(" ")}
      data-row-part="words"
    />
  );
}

/** The reserved status place carries independent record, wording and write facts. */
export function RowState({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={[`design-row-status ${LINE_CLASS} flex-wrap gap-1`, className]
        .filter(Boolean)
        .join(" ")}
      data-row-part="status"
    />
  );
}

/** Kind, author and time share the sheet's attribution place, including when it is empty. */
export function RowMetadata({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={[`design-row-attribution ${LINE_CLASS} flex-wrap gap-2`, className]
        .filter(Boolean)
        .join(" ")}
      data-row-part="attribution"
    />
  );
}

export function RowActions({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={[`design-row-actions ${LINE_CLASS} gap-2`, className].filter(Boolean).join(" ")}
      data-row-part="actions"
    />
  );
}

/** Additional content stands below the row's places, on the words' left edge. */
export function RowBody({ className, ...props }: RowPartProps) {
  return (
    <div
      {...props}
      className={["design-row-body flex min-w-0 flex-col", className].filter(Boolean).join(" ")}
      data-row-part="body"
    />
  );
}

/**
 * One row of a list or an outline. Groups, in order: the fold, the 16 px mark, the words, then the
 * status place, the attribution (the kind's tag, the author and the time) and the actions at the
 * first line's right end, and the context lines under the words, on their left edge. Below a
 * 900 px frame (D11) the status and the attribution stand on their own reserved lines under the
 * words. Each level indents 28 px, up to six levels. The status place holds every state in the
 * same room, so a change of state moves no word. Rich content uses `children`; a row with only
 * rich content draws no empty heading above it. Native attributes and refs reach the frame, so
 * a host may keep that same root as its semantic row without a second focus or keyboard engine.
 * Hosts that need rich first-line content compose the same places through ordinary children.
 */
export function Row({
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
  selected = false,
  sizing = "fill",
  treeItem,
  className,
  children,
  ...props
}: RowProps) {
  const word = status === undefined ? undefined : (status.word ?? STATUS_WORDS[status.state]);
  const hasHeading =
    title !== undefined ||
    mark !== undefined ||
    fold !== undefined ||
    status !== undefined ||
    kind !== undefined ||
    author !== undefined ||
    time !== undefined ||
    (actions !== undefined && actions.length > 0) ||
    (contextLines !== undefined && contextLines.length > 0);
  return (
    <div
      {...props}
      className={[`design-row-frame rounded-control ${FOCUS_RING_CLASS}`, className]
        .filter(Boolean)
        .join(" ")}
      data-selected={selected || undefined}
      data-row-sizing={sizing === "content" ? "content" : undefined}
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
        <RowGrid depth={depth}>
          <RowFoldControl fold={fold} />
          <RowMarkPart>{mark !== undefined && <MarkView mark={mark} />}</RowMarkPart>
          <RowWords>
            <span className="min-w-0 break-words type-prose text-text">
              {href !== undefined ? <Link href={href}>{title}</Link> : title}
            </span>
          </RowWords>
          <RowState>
            {status !== undefined && word !== undefined && (
              <HeaderStatusMessage
                message={{ word, tone: STATUS_TONES[status.state], detail: status.detail }}
              />
            )}
          </RowState>
          <RowMetadata>
            {kind !== undefined && <Kind value={kind} />}
            {author !== undefined && <Person value={author} />}
            {time !== undefined && <Time value={time} />}
          </RowMetadata>
          {actions !== undefined && actions.length > 0 && (
            <RowActions>
              <HeaderActions actions={actions} />
            </RowActions>
          )}
          {contextLines !== undefined && contextLines.length > 0 && (
            <div className="design-row-context flex flex-col" data-row-part="context">
              {contextLines.map((line) => (
                <p key={line.id} className="type-meta text-text-muted" data-row-context={line.id}>
                  {line.label !== undefined && <span>{line.label} </span>}
                  {line.text}
                </p>
              ))}
            </div>
          )}
        </RowGrid>
      )}
      {children}
    </div>
  );
}

/** The item row: the same composition under the name the sheet gives it. */
export const ItemRow = Row;
