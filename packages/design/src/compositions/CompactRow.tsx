import type { ComponentPropsWithRef, ReactNode } from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person, PersonAvatar } from "../forms/Person";
import { Priority, Urgency } from "../forms/Priority";
import { Status } from "../forms/Status";
import { Time } from "../forms/Time";
import type { KindValue, PersonValue, PriorityValue, StatusValue, TimeValue } from "../forms/types";
import { Checkbox, type CheckboxProps } from "../ui/Checkbox";

export type RowKind = KindValue & {
  readonly kind:
    | "question"
    | "decision"
    | "approval"
    | "agent"
    | "comment"
    | "thread"
    | "message"
    | "requirement"
    | "check"
    | "document"
    | "file";
};

export type RowFrameProps = Omit<
  ComponentPropsWithRef<"div">,
  "title" | "dangerouslySetInnerHTML" | "aria-level" | "aria-expanded" | "aria-current"
>;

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
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

export interface CompactRowProps extends RowFrameProps {
  readonly layout: "compact";
  readonly writer: PersonValue;
  readonly kind?: RowKind;
  readonly unread?: boolean;
  readonly reference?: RowReference;
  /** A host-owned reference control, including navigation or hover behavior. */
  readonly referenceContent?: ReactNode;
  readonly title?: string;
  readonly titleHref?: string;
  readonly titleContent?: ReactNode;
  readonly priority?: PriorityValue;
  readonly priorityDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly approval?: RowApproval;
  readonly time: TimeValue;
  /** Some lists keep the time beside the title rather than the preview. */
  readonly timeLine?: "one" | "two";
  readonly timeTabIndex?: number;
  readonly selection?: RowSelection;
  readonly contextContent?: ReactNode;
  readonly actions?: ReactNode;
  readonly lineOneDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly lineTwoDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  /** The full preview, including any rich text supplied as ordinary children. */
  readonly previewText: string;
  /** A reply includes the writer before its preview in the split arrangement. */
  readonly prefixWriter?: boolean;
}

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
const HIDE_FACE =
  "lg:group-hover/compact:invisible lg:group-focus-within/compact:invisible lg:group-data-[reveal-selection]/compact:invisible lg:any-pointer-coarse:visible!";

export function CompactRow({
  layout,
  writer,
  kind,
  unread,
  reference,
  referenceContent,
  title,
  titleHref,
  titleContent,
  priority,
  priorityDataAttributes,
  approval,
  time,
  timeLine = "two",
  timeTabIndex,
  selection,
  contextContent,
  actions,
  lineOneDataAttributes,
  lineTwoDataAttributes,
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
      data-reveal-selection={selection?.reveal || selection?.checked ? "" : undefined}
      data-row-layout={layout}
    >
      <div
        {...lineOneDataAttributes}
        className="flex min-w-0 items-center gap-1 text-sm"
        data-row-part="line-one"
      >
        <span className="relative flex w-5 shrink-0 items-center lg:w-9 lg:translate-y-2.5 lg:any-pointer-coarse:w-15 lg:any-pointer-coarse:gap-2">
          <span
            className={`relative z-10 flex size-4 shrink-0 items-center [&>[data-checkbox]>label]:ps-4 [&>[data-checkbox]>label]:text-[0px] [&>[data-checkbox]>button]:before:absolute [&>[data-checkbox]>button]:before:top-1/2 [&>[data-checkbox]>button]:before:left-1/2 [&>[data-checkbox]>button]:before:size-11 [&>[data-checkbox]>button]:before:-translate-1/2 max-lg:[&>[data-checkbox]>button]:before:left-auto! max-lg:[&>[data-checkbox]>button]:before:-end-2.5 max-lg:[&>[data-checkbox]>button]:before:w-[46px] max-lg:[&>[data-checkbox]>button]:before:translate-x-0! lg:absolute lg:start-2.5 lg:opacity-0 lg:any-pointer-coarse:static ${REVEAL_CHECK}`}
            data-row-part="selection"
          >
            {selection !== undefined && (
              <Checkbox
                aria-label={selection.label}
                checked={selection.checked}
                disabled={selection.disabled ?? false}
                label={selection.label}
                onCheckedChange={selection.onCheckedChange}
              />
            )}
          </span>
          <span
            aria-hidden="true"
            className={`pointer-events-none relative hidden size-9 shrink-0 items-center justify-center lg:flex ${HIDE_FACE}`}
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
        {kind !== undefined && (
          <span {...kind.dataAttributes} aria-label={kind.word} className="sr-only" role="img" />
        )}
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
        {(referenceWords !== undefined || referenceContent !== undefined) && (
          <span
            className={
              reference?.kind === "document"
                ? "min-w-0 max-w-1/3 truncate text-text-muted"
                : "shrink-0 whitespace-nowrap text-text-muted"
            }
            data-row-part="key"
            title={referenceLabel}
          >
            {referenceContent ??
              (reference?.href === undefined ? (
                referenceWords
              ) : (
                <Link aria-label={referenceLabel} className="text-inherit!" href={reference.href}>
                  {referenceWords}
                </Link>
              ))}
          </span>
        )}
        {title === undefined && titleContent === undefined ? (
          <span className="hidden flex-1 lg:block" />
        ) : (
          <span
            className={`hidden font-medium lg:block ${CLIP}`}
            data-row-part="title"
            title={title}
          >
            <span className={CLIP_WORDS} data-row-clip-words="">
              {titleContent ??
                (titleHref === undefined ? (
                  title
                ) : (
                  <Link className="text-inherit!" href={titleHref}>
                    {title}
                  </Link>
                ))}
            </span>
          </span>
        )}
        <span
          {...priorityDataAttributes}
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
        {timeLine === "one" && (
          <Time
            className="shrink-0 whitespace-nowrap"
            compact
            data-row-part="age"
            tabIndex={timeTabIndex}
            value={time}
          />
        )}
      </div>
      <div
        {...lineTwoDataAttributes}
        className="flex min-w-0 items-center gap-2 ps-6 text-xs leading-4 text-text-muted lg:ps-10 lg:any-pointer-coarse:ps-16"
        data-row-part="line-two"
      >
        {approval !== undefined && (
          <span
            {...approval.dataAttributes}
            className="shrink-0 font-medium whitespace-nowrap"
            data-row-part="approval"
          >
            <span className={APPROVAL_TONE[approval.tone]}>{approval.words}</span>
            {approval.qualification !== undefined && <span> · {approval.qualification}</span>}
          </span>
        )}
        {contextContent}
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
        {timeLine === "two" && (
          <span className="shrink-0 whitespace-nowrap" data-row-part="age">
            <Time compact tabIndex={timeTabIndex} value={time} />
          </span>
        )}
        {actions}
      </div>
    </div>
  );
}
