import type {
  AriaAttributes,
  ComponentPropsWithRef,
  MouseEvent,
  MouseEventHandler,
  ReactNode,
} from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person, PersonAvatar } from "../forms/Person";
import { Priority, Urgency } from "../forms/Priority";
import { Status } from "../forms/Status";
import { Time } from "../forms/Time";
import type { KindValue, PersonValue, PriorityValue, StatusValue, TimeValue } from "../forms/types";
import { Checkbox, type CheckboxProps } from "../ui/Checkbox";
import {
  type ActionValue,
  PlaceActions,
  PlaceStatusMessage,
  type StatusMessageValue,
  type StatusTone,
} from "./places";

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

export type RowKind = KindValue & {
  readonly kind:
    | "question"
    | "decision"
    | "approval"
    | "thread"
    | "message"
    | "requirement"
    | "check"
    | "document"
    | "file";
};

export interface RowFold {
  /** The id of the content the fold opens, while it is open. */
  readonly controls?: string | undefined;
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

type RowFrameProps = Omit<
  ComponentPropsWithRef<"div">,
  "title" | "dangerouslySetInnerHTML" | "aria-level" | "aria-expanded" | "aria-current"
>;

export interface GeneralRowProps extends RowFrameProps {
  readonly layout?: "general";
  readonly title?: string;
  readonly href?: string;
  /** A press on the title link, which the host may take in place of following `href`. */
  readonly onNavigate?: MouseEventHandler<HTMLAnchorElement>;
  /** Words that stand on the title's line, after it: the title is cut to keep the line, and the
   *  words wrap under it only on a line under 24rem, where the title would get less than its 6rem
   *  beside them. */
  readonly words?: ReactNode;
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

/** The host owns the current value, ranges, and marking mode. */
export interface RowSelection {
  readonly label: string;
  readonly checked: boolean;
  readonly reveal?: boolean;
  readonly disabled?: boolean;
  readonly onCheckedChange: NonNullable<CheckboxProps["onCheckedChange"]>;
}

/** An issue key never shortens. A document can instead have a longer name and an accessible label. */
export type RowReference =
  | {
      readonly kind?: "issue";
      readonly key: string;
      readonly href?: string;
      readonly status?: StatusValue;
    }
  | {
      readonly kind: "document";
      readonly name: string;
      readonly label?: string;
      readonly href?: string;
    };

export interface RowApproval {
  readonly words: string;
  readonly tone: "attention" | "muted" | "success";
  /** An approved version can carry a separate, muted qualification. */
  readonly qualification?: string;
}

export interface CompactRowProps extends RowFrameProps {
  readonly layout: "compact";
  readonly writer: PersonValue;
  readonly kind?: RowKind;
  readonly unread?: boolean;
  readonly reference?: RowReference;
  readonly title?: string;
  readonly titleHref?: string;
  readonly priority?: PriorityValue;
  readonly approval?: RowApproval;
  readonly time: TimeValue;
  readonly selection: RowSelection;
  /** The full preview, including any rich text supplied as ordinary children. */
  readonly previewText: string;
  /** A reply includes the writer before its preview in the split arrangement. */
  readonly prefixWriter?: boolean;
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

const APPROVAL_TONE: Readonly<Record<RowApproval["tone"], string>> = {
  attention: "text-text",
  muted: "text-text-muted",
  success: "text-success",
};
const CLIP = "@container/row-clip min-w-0 flex-1";
// The query reads the actual room left after the fixed facts, not the width of the list.
const CLIP_WORDS = "block truncate lg:@max-[40px]/row-clip:invisible";
const REVEAL_CHECK =
  "lg:group-hover/compact:opacity-100 lg:group-focus-within/compact:opacity-100 lg:group-data-[reveal-selection]/compact:opacity-100 lg:any-pointer-coarse:opacity-100";
const REACH_CHECK =
  "lg:group-hover/compact:pointer-events-auto lg:group-focus-within/compact:pointer-events-auto lg:group-data-[reveal-selection]/compact:pointer-events-auto lg:any-pointer-coarse:pointer-events-auto";
const HIDE_FACE =
  "lg:group-hover/compact:invisible lg:group-focus-within/compact:invisible lg:group-data-[reveal-selection]/compact:invisible lg:any-pointer-coarse:visible!";

function CompactContent({
  layout,
  writer,
  kind,
  unread,
  reference,
  title,
  titleHref,
  priority,
  approval,
  time,
  selection,
  previewText,
  prefixWriter,
  children,
  className,
  ...host
}: CompactRowProps) {
  const issue = reference?.kind !== "document" ? reference : undefined;
  const referenceWords = reference?.kind === "document" ? reference.name : reference?.key;
  const referenceLabel =
    reference?.kind === "document" ? (reference.label ?? reference.name) : undefined;
  return (
    <div
      {...host}
      className={`group/compact grid h-14 min-w-0 grid-rows-[20px_16px] content-center gap-y-1 lg:px-2 ${className ?? ""}`}
      data-reveal-selection={selection.reveal || selection.checked ? "" : undefined}
      data-row-layout={layout}
    >
      <div className="flex min-w-0 items-center gap-1 text-sm" data-row-part="line-one">
        <span className="relative flex w-5 shrink-0 items-center lg:w-9 lg:translate-y-2.5 lg:any-pointer-coarse:w-15 lg:any-pointer-coarse:gap-2">
          <span
            className={`relative flex size-4 shrink-0 items-center [&>label]:gap-0 [&>label]:text-[0px] max-lg:[&>label]:before:left-auto! max-lg:[&>label]:before:-end-2 max-lg:[&>label]:before:translate-x-0! lg:pointer-events-none lg:absolute lg:start-2.5 lg:opacity-0 lg:any-pointer-coarse:static ${REVEAL_CHECK} ${REACH_CHECK}`}
            data-row-part="selection"
          >
            <Checkbox
              aria-label={selection.label}
              checked={selection.checked}
              disabled={selection.disabled ?? false}
              label={selection.label}
              onCheckedChange={selection.onCheckedChange}
            />
          </span>
          <span
            aria-hidden="true"
            className={`relative hidden size-9 shrink-0 items-center justify-center lg:flex ${HIDE_FACE}`}
            data-row-part="avatar"
          >
            {writer.kind !== "unknown" && <PersonAvatar value={writer} />}
            {kind !== undefined && (
              <span
                className="absolute end-0 bottom-0 grid size-5 place-items-center rounded-sm bg-surface-hover text-text-muted"
                data-row-part="kind-badge"
              >
                <Kind markOnly value={kind} />
              </span>
            )}
          </span>
        </span>
        {kind !== undefined && <span aria-label={kind.word} className="sr-only" role="img" />}
        <span className="min-w-0 flex-1 truncate font-semibold lg:hidden" data-row-part="writer">
          <Person avatar={false} className="text-sm! text-text!" truncate value={writer} />
        </span>
        {unread && (
          <span
            aria-label="Unread"
            className="sr-only shrink-0 rounded-full bg-accent lg:not-sr-only lg:size-2"
            data-row-part="unread"
            role="img"
          />
        )}
        {issue?.status !== undefined && (
          <span className="flex size-4 shrink-0" data-row-part="issue-status">
            <Status value={issue.status} />
          </span>
        )}
        {referenceWords !== undefined && (
          <span
            className={
              reference?.kind === "document"
                ? "min-w-0 max-w-1/3 truncate text-text-muted"
                : "shrink-0 whitespace-nowrap text-text-muted"
            }
            data-row-part="key"
            title={referenceLabel}
          >
            {reference?.href === undefined ? (
              referenceWords
            ) : (
              <Link aria-label={referenceLabel} className="text-inherit!" href={reference.href}>
                {referenceWords}
              </Link>
            )}
          </span>
        )}
        {title === undefined ? (
          <span className="hidden flex-1 lg:block" />
        ) : (
          <span
            className={`hidden font-medium lg:block ${CLIP}`}
            data-row-part="title"
            title={title}
          >
            <span className={CLIP_WORDS} data-row-clip-words="">
              {titleHref === undefined ? (
                title
              ) : (
                <Link className="text-inherit!" href={titleHref}>
                  {title}
                </Link>
              )}
            </span>
          </span>
        )}
        <span
          className="flex w-9 shrink-0 items-center self-stretch text-xs"
          data-row-part="priority"
        >
          {priority !== undefined && priority.level !== null && (
            <Priority compact value={priority} />
          )}
        </span>
        <span
          className="flex w-14 shrink-0 items-center self-stretch text-xs"
          data-row-part="urgency"
        >
          {priority?.urgency !== undefined && (
            <Urgency dataAttributes={priority.urgencyDataAttributes} value={priority.urgency} />
          )}
        </span>
      </div>
      <div
        className="flex min-w-0 items-center gap-2 ps-6 text-xs leading-4 text-text-muted lg:ps-10 lg:any-pointer-coarse:ps-16"
        data-row-part="line-two"
      >
        {approval !== undefined && (
          <span className="shrink-0 font-medium whitespace-nowrap" data-row-part="approval">
            <span className={APPROVAL_TONE[approval.tone]}>{approval.words}</span>
            {approval.qualification !== undefined && <span> · {approval.qualification}</span>}
          </span>
        )}
        <span className={CLIP} data-row-part="preview" title={previewText}>
          <span className={CLIP_WORDS} data-row-clip-words="">
            {prefixWriter && (
              <span className="hidden font-medium lg:inline">
                {writer.name ?? "Unknown writer"}:{" "}
              </span>
            )}
            {children ?? previewText}
          </span>
        </span>
        <span className="shrink-0 whitespace-nowrap" data-row-part="age">
          <Time compact value={time} />
        </span>
      </div>
    </div>
  );
}

// CardHeader's accent words take the same pair. The Link draws the theme's accent, which reads
// 2.6:1 on a light row, under the 4.5:1 a title needs; the `!` wins over the Link's own class.
// The link stands above the fold's target, which runs under its first letters.
const TITLE_LINK = "relative z-1 text-primary! dark:text-accent!";

// The fold's target runs 44 px from the mark and is as tall as the row's line, so it stays inside
// the row: a press near the edge of a row stacked on another reaches that row. Its end lies under
// the words, which fold the row too.
const FOLD_TARGET = "before:absolute before:inset-y-0 before:left-0 before:w-11";

const WORDS_CONTROL =
  "a[href], button, input, select, textarea, summary, [role='button'], [tabindex]";

/** A press on the words folds the row as one on the fold does, unless it lands on a control in
 *  the words or ends a selection of them. */
function foldFromWords(event: MouseEvent<HTMLDivElement>, fold: RowFold) {
  const control = event.target instanceof Element ? event.target.closest(WORDS_CONTROL) : null;
  if (control !== null && event.currentTarget.contains(control)) return;
  if (window.getSelection()?.isCollapsed === false) return;
  fold.onToggle();
}

function WordsLine({
  children,
  className = "",
  fold,
}: {
  readonly children: ReactNode;
  readonly className?: string;
  readonly fold: RowFold | undefined;
}) {
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the words hand a press to the fold, which takes the keys.
    // biome-ignore lint/a11y/useKeyWithClickEvents: the fold beside the words takes the keys.
    <div
      className={`${GENERAL_LINE} min-w-0 text-sm leading-prose ${className}`}
      data-row-part="words"
      onClick={fold === undefined ? undefined : (event) => foldFromWords(event, fold)}
    >
      {children}
    </div>
  );
}

/** Draws the typed places inside the host's list or outline. No navigation or writes live here. */
export function Row(props: RowProps) {
  if (props.layout === "compact") return <CompactContent {...props} />;
  const {
    layout = "general",
    title,
    href,
    onNavigate,
    words,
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
  const attributed = kind !== undefined || author !== undefined || time !== undefined;
  const margin = status !== undefined || attributed;
  const hasHeading =
    title !== undefined ||
    words !== undefined ||
    mark !== undefined ||
    fold !== undefined ||
    margin ||
    (actions?.length ?? 0) > 0 ||
    (contextLines?.length ?? 0) > 0;
  const linked = (text: ReactNode, className: string) =>
    href === undefined ? (
      text
    ) : (
      <Link className={`${className} ${TITLE_LINK}`} href={href} onClick={onNavigate}>
        {text}
      </Link>
    );
  const titleLine =
    words === undefined ? (
      <WordsLine fold={fold}>
        <span className="min-w-0 wrap-anywhere" data-row-part="title">
          {linked(title, "")}
        </span>
      </WordsLine>
    ) : (
      <div className="@container/row-line">
        <WordsLine className="gap-x-2 @max-[24rem]/row-line:flex-wrap" fold={fold}>
          <span className="flex min-w-0 max-w-max flex-[1000_1_6rem]" data-row-part="title">
            {linked(
              <span className="block truncate" title={title}>
                {title}
              </span>,
              "min-w-0"
            )}
          </span>{" "}
          <span className="flex flex-auto items-center gap-x-2">{words}</span>
        </WordsLine>
      </div>
    );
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
          className={`grid min-w-0 ${margin ? "grid-cols-[18px_minmax(0,1fr)_fit-content(40%)]" : "grid-cols-[18px_minmax(0,1fr)]"} items-start gap-x-2 max-[768px]:gap-x-1.5 max-[761px]:grid-cols-[16px_minmax(0,1fr)]`}
          data-row-heading=""
          style={{ paddingInlineStart: `${rowIndentPx(depth)}px` }}
        >
          {/* A host's floor can widen the fold past the mark column: it grows to the right, into
              the row, with its glyph kept at the column's centre. */}
          <div
            className={`${GENERAL_LINE} relative col-start-1 row-start-1 ${fold === undefined ? "justify-center" : "justify-start"}`}
            data-row-part="mark"
          >
            {fold === undefined ? (
              mark !== undefined && <Mark mark={mark} />
            ) : (
              <>
                <button
                  aria-controls={fold.expanded ? fold.controls : undefined}
                  aria-expanded={fold.expanded}
                  aria-label={fold.label}
                  className={`${FOLD_TARGET} flex h-6 w-[18px] shrink-0 cursor-pointer items-center justify-start rounded-sm max-[761px]:w-4`}
                  data-design-focus=""
                  onClick={fold.onToggle}
                  type="button"
                >
                  <span
                    aria-hidden="true"
                    className={`inline-flex ms-px max-[761px]:ms-0 ${
                      typedMark && !fold.expanded
                        ? "rounded-full shadow-[0_0_0_4px_var(--color-border)]"
                        : ""
                    }`}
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
            {titleLine}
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
          {margin && (
            /* The issue outline's margin is right of the words, or under them on a phone. The
               action line belongs to the words column, independently of the margin's status. */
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
          )}
        </div>
      )}
      {children}
    </div>
  );
}
