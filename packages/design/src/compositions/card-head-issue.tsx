import { type RefObject, useLayoutEffect, useRef } from "react";
import { Checkbox } from "../ui/Checkbox";
import { CONTROL_FACE, TOUCH_TARGET } from "../ui/control-size";
import { useTooltipsOn } from "../ui/TooltipsOff";
import type { CardHeaderIssue, CardHeaderMarks } from "./card-head-data";
import { type Drawn, type MovedPart, MUTED } from "./card-head-drawn";
import { useFittedTitle } from "./card-head-fit";

const MARK_PRESS =
  "md:any-pointer-coarse:[&_button]:before:absolute md:any-pointer-coarse:[&_button]:before:-inset-y-[15px] md:any-pointer-coarse:[&_button]:before:-left-[29px] md:any-pointer-coarse:[&_button]:before:right-0 md:any-pointer-coarse:[&_button]:before:content-['']";
const LINK = `${TOUCH_TARGET} flex ${CONTROL_FACE} min-w-0 flex-1 items-center rounded-sm text-sm hover:underline`;
const TEXT_LINK = "min-w-0 py-1 text-sm text-page-ink hover:underline";

const MOVED_CONTROL: Readonly<Record<MovedPart, string>> = {
  issue: "a[href]",
  mark: "button",
};

function useFocusThatMoves(
  part: MovedPart,
  box: RefObject<HTMLElement | null>,
  moved: RefObject<MovedPart | null>
): void {
  useLayoutEffect(() => {
    const own = box.current;
    if (own !== null && moved.current === part) {
      moved.current = null;
      own.querySelector<HTMLElement>(MOVED_CONTROL[part])?.focus({ preventScroll: true });
    }
    return () => {
      if (own === null || !own.contains(document.activeElement)) return;
      moved.current = part;
      queueMicrotask(() => {
        if (moved.current === part) moved.current = null;
      });
    };
  }, [box, moved, part]);
}

function FittedTitle({
  ink,
  title,
  withoutRoom,
}: {
  readonly ink: "text-page-ink" | "text-text";
  readonly title: string;
  readonly withoutRoom: "empty" | "keep";
}) {
  const { ref, shown } = useFittedTitle(title, withoutRoom);
  return (
    <span
      className={`w-0 min-w-0 flex-1 overflow-hidden whitespace-nowrap font-medium ${ink}`}
      data-card-issue-title=""
      ref={ref}
    >
      {shown}
    </span>
  );
}

export function CardHeaderIssueTitle({ title }: { readonly title: string }) {
  return <FittedTitle ink="text-text" title={title} withoutRoom="keep" />;
}

function timed(elementTiming: string | undefined) {
  return elementTiming === undefined ? {} : { elementtiming: elementTiming };
}

function IssueName({
  issue,
  marks,
}: {
  readonly issue: CardHeaderIssue;
  readonly marks: CardHeaderMarks;
}) {
  const tooltips = useTooltipsOn();
  const link = {
    ...marks.issueLink,
    "data-design-focus": "",
    onClick: issue.onFollow,
  };
  const timing = timed(issue.elementTiming);
  if (issue.kind === "issue") {
    const name = `${issue.issueKey} ${issue.title}`.trim();
    return (
      <a
        {...link}
        aria-label={name}
        className={LINK}
        data-design-dense=""
        href={issue.href}
        title={tooltips ? name : undefined}
      >
        <span className="flex w-full min-w-0 items-center overflow-hidden">
          <span
            {...marks.issueKey}
            {...timing}
            className={`shrink-0 pe-1 whitespace-nowrap ${MUTED}`}
            data-card-issue-key=""
          >
            {`${issue.issueKey}\u00a0`}
          </span>
          <FittedTitle ink="text-page-ink" title={issue.title} withoutRoom="empty" />
        </span>
      </a>
    );
  }
  if (issue.kind === "session") {
    return (
      <a
        {...link}
        {...timing}
        className="min-w-0 truncate text-sm font-semibold text-page-ink"
        href={issue.href}
        title={issue.name}
      >
        {issue.name}
      </a>
    );
  }
  return (
    <a
      {...link}
      {...(issue.tall ? timing : {})}
      className={issue.tall ? `${LINK} text-page-ink` : TEXT_LINK}
      data-design-dense={issue.tall ? "" : undefined}
      href={issue.href}
    >
      <span {...timing}>
        <span className={MUTED}>{issue.project}</span>
        {issue.name === undefined ? null : ` ${issue.name}`}
        <span className={MUTED}>{` · ${issue.note}`}</span>
      </span>
    </a>
  );
}

export function MarkPlace({ mark, marks, moved }: Pick<Drawn, "mark" | "marks" | "moved">) {
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves("mark", box, moved);
  return mark === undefined ? null : (
    <span className={`contents ${MARK_PRESS}`} data-place="mark" ref={box}>
      <Checkbox {...mark} {...marks.mark} labelHidden />
    </span>
  );
}

export function IssuePlace({
  inLine = false,
  issue,
  mark,
  marks,
  moved,
}: Pick<Drawn, "issue" | "mark" | "marks" | "moved"> & { readonly inLine?: boolean }) {
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves("issue", box, moved);
  return issue === undefined ? null : (
    <span
      {...marks.issue}
      className={`flex min-w-0 items-center gap-2 ${inLine ? "flex-1 md:@max-[24rem]/cardhead:basis-full" : ""}`}
      data-place="issue"
    >
      {inLine ? null : <MarkPlace mark={mark} marks={marks} moved={moved} />}
      <span className="contents" ref={box}>
        <IssueName issue={issue} marks={marks} />
      </span>
    </span>
  );
}
