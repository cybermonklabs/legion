import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { issueRing } from "@legion/design/forms";
import { DisclosureButton } from "@legion/design/ui";

import {
  pageGanttPlanned,
  pageMarkBg,
  pageTimelineLate,
  pageTimelineUsed,
} from "../../../theme/classes";
import { actorLabelText } from "../../refs/AgentName";
import { pageChrome } from "../page-marks";
import { iso } from "../plan-filter/GanttTimeMarks";
import { MINUTE } from "../plan-filter/gantt-time";
import type { MilestoneStanding } from "./milestone-standing";
import { type Frame, type RowParts, share } from "./TimelineRows";
import { hoursWords, instant, type Span } from "./timeline-arithmetic";
import type { MilestoneItem } from "./timeline-milestone-rows";
import { TIMELINE_WORDS } from "./timeline-words";

const FACTS = "block text-xs text-page-muted";
const INK = "text-page-ink";
const BAR = "absolute top-[14px] block h-2.5 rounded-xs max-[761px]:top-1";
export const MILESTONE_WORKED_LOOK = pageTimelineUsed;
export const MILESTONE_EXPECTED_LOOK = `border-[1.5px] border-solid ${pageGanttPlanned}`;
export const MILESTONE_LATE_WORKED_LOOK = pageTimelineLate;
export const MILESTONE_LATE_EXPECTED_LOOK =
  "border-[1.5px] border-solid border-page-failed bg-page-paper forced-colors:border-[Highlight]";
export const MILESTONE_DUE_LOOK =
  "rotate-45 rounded-xs border-[1.5px] border-page-ink bg-page-paper";

function dueDayOf(standing: MilestoneStanding, frame: Frame): string | undefined {
  return standing.due === undefined ? undefined : frame.day(standing.due - 1);
}

function lateAfterDue(standing: MilestoneStanding): boolean {
  return standing.state.kind === "open";
}

export function milestoneWords(standing: MilestoneStanding, frame: Frame): string {
  const due = dueDayOf(standing, frame);
  const state = standing.state;
  switch (state.kind) {
    case "done":
      return TIMELINE_WORDS.milestone_done(frame.day(state.at), state.daysLate);
    case "finished":
      return TIMELINE_WORDS.milestone_finished;
    case "empty":
      return TIMELINE_WORDS.milestone_empty;
    case "open": {
      const finish = state.finish;
      const lead =
        due === undefined
          ? TIMELINE_WORDS.milestone_no_due
          : finish?.lateness === "late"
            ? TIMELINE_WORDS.milestone_late(due)
            : finish?.lateness === "may_be_late"
              ? TIMELINE_WORDS.milestone_may_be_late(due)
              : TIMELINE_WORDS.milestone_due(due);
      return (
        lead +
        (finish === undefined
          ? TIMELINE_WORDS.milestone_no_end(standing.unseen)
          : TIMELINE_WORDS.milestone_expected(frame.day(finish.at)))
      );
    }
  }
}

function Facts({ standing, frame }: { standing: MilestoneStanding; frame: Frame }) {
  const words = milestoneWords(standing, frame);
  const state = standing.state;
  const late = state.kind === "open" && state.finish?.lateness === "late";
  const due = dueDayOf(standing, frame);
  if (late && due !== undefined) {
    const lead = TIMELINE_WORDS.milestone_late(due);
    return (
      <span className={FACTS} data-timeline-milestone-facts="" {...pageChrome}>
        <span className="whitespace-nowrap text-page-failed">{lead}</span>
        {words.slice(lead.length)}
      </span>
    );
  }
  const ink =
    state.kind === "finished" ||
    (state.kind === "done" && state.daysLate > 0) ||
    (state.kind === "open" && state.finish?.lateness === "may_be_late");
  return (
    <span className={`${FACTS} ${ink ? INK : ""}`} data-timeline-milestone-facts="" {...pageChrome}>
      {words}
    </span>
  );
}

function Details({
  frame,
  milestone,
  standing,
}: {
  frame: Frame;
  milestone: MilestoneRead;
  standing: MilestoneStanding;
}) {
  const state = standing.state;
  const setAt = instant(milestone.due_date_set_at);
  return (
    <span className={FACTS} data-timeline-milestone-details="" {...pageChrome}>
      <span className="block">
        {TIMELINE_WORDS.milestone_tasks(standing.done, standing.found.length + standing.unseen)}
        {standing.unseen > 0 ? TIMELINE_WORDS.milestone_unseen(standing.unseen) : null}
        {standing.missing > 0 ? TIMELINE_WORDS.milestone_missing(standing.missing) : null}.
      </span>
      <span className="block">
        {TIMELINE_WORDS.milestone_hours(
          hoursWords(standing.used),
          hoursWords(standing.expected * MINUTE)
        )}
        {standing.unestimated > 0
          ? TIMELINE_WORDS.milestone_unestimated(standing.unestimated)
          : null}
        .
      </span>
      {state.kind === "open" &&
      state.finish !== undefined &&
      state.finish.early < state.finish.last ? (
        <span className="block">
          {TIMELINE_WORDS.milestone_range(
            frame.day(state.finish.early),
            frame.day(state.finish.last)
          )}
        </span>
      ) : null}
      {milestone.due_date_by === null || setAt === undefined ? null : (
        <span className="block">
          {TIMELINE_WORDS.milestone_set_by(actorLabelText(milestone.due_date_by), frame.day(setAt))}
        </span>
      )}
    </span>
  );
}

function spanPlace(frame: Frame, span: Span) {
  const from = Math.max(span.from, frame.axis.from);
  const to = Math.min(span.to, frame.axis.to);
  if (to < from) return undefined;
  return {
    left: `${share(frame.axis, from)}%`,
    width: `${share(frame.axis, to) - share(frame.axis, from)}%`,
  };
}

function parts(
  span: Span | undefined,
  due: number | undefined
): readonly [Span | undefined, Span | undefined] {
  if (span === undefined) return [undefined, undefined];
  if (due === undefined || span.to <= due) return [span, undefined];
  if (span.from >= due) return [undefined, span];
  return [
    { from: span.from, to: due },
    { from: due, to: span.to },
  ];
}

function Piece({
  frame,
  look,
  mark,
  span,
}: {
  frame: Frame;
  look: string;
  mark: string;
  span: Span | undefined;
}) {
  const place = span === undefined ? undefined : spanPlace(frame, span);
  if (span === undefined || place === undefined) return null;
  return (
    <span
      aria-hidden="true"
      className={`${BAR} ${look}`}
      data-from={iso(span.from)}
      data-plan-actual=""
      data-timeline-milestone-part={mark}
      data-to={iso(span.to)}
      style={{ ...place, minWidth: "2px" }}
    />
  );
}

function Bar({ frame, item, open }: { frame: Frame; item: MilestoneItem; open: boolean }) {
  const { standing, spans } = item;
  const due = lateAfterDue(standing) ? standing.due : undefined;
  const [worked, workedLate] = parts(spans.worked, due);
  const [expected, expectedLate] = parts(spans.expected, due);
  const state = standing.state;
  const range =
    open &&
    state.kind === "open" &&
    state.finish !== undefined &&
    state.finish.early < state.finish.last
      ? spanPlace(frame, { from: state.finish.early, to: state.finish.last })
      : undefined;
  return (
    <>
      <Piece frame={frame} look={MILESTONE_WORKED_LOOK} mark="worked" span={worked} />
      <Piece frame={frame} look={MILESTONE_LATE_WORKED_LOOK} mark="worked-late" span={workedLate} />
      <Piece frame={frame} look={MILESTONE_EXPECTED_LOOK} mark="expected" span={expected} />
      <Piece
        frame={frame}
        look={MILESTONE_LATE_EXPECTED_LOOK}
        mark="expected-late"
        span={expectedLate}
      />
      {range === undefined ? null : (
        <span
          aria-hidden="true"
          className="absolute top-[29px] block h-px bg-page-ink max-[761px]:top-[19px]"
          data-timeline-milestone-range=""
          style={range}
        />
      )}
    </>
  );
}

function Diamond({ frame, item }: { frame: Frame; item: MilestoneItem }) {
  const { milestone, standing } = item;
  const due = standing.due;
  if (due === undefined) return null;
  const place = share(frame.axis, due);
  if (place < 0 || place > 100) return null;
  const state = standing.state;
  const late = state.kind === "open" && state.finish?.lateness === "late";
  const day = frame.day(due - 1);
  return (
    <>
      <span aria-hidden="true" className="absolute inset-y-0 block" style={{ left: `${place}%` }}>
        <span
          className={`absolute top-[19px] block size-2.5 -translate-x-1/2 -translate-y-1/2 max-[761px]:top-[9px] ${MILESTONE_DUE_LOOK} ${
            late ? "border-page-failed! bg-page-failed!" : ""
          }`}
          data-timeline-milestone-due=""
          title={TIMELINE_WORDS.milestone_diamond(milestone.name, day)}
        />
      </span>
      <span
        className="relative hidden pt-6 text-xs text-page-ink max-[761px]:grid"
        style={{ gridTemplateColumns: `${place}% minmax(0, 1fr)` }}
      >
        <span
          className={`min-w-0 max-w-full font-semibold break-words ${pageMarkBg}`}
          data-timeline-milestone-due-label=""
          style={{ gridColumn: place < 50 ? 2 : 1, justifySelf: place < 50 ? "start" : "end" }}
          {...pageChrome}
        >
          {TIMELINE_WORDS.milestone_phone_due(day)}
        </span>
      </span>
    </>
  );
}

export function milestoneParts({
  frame,
  item,
  onToggle,
  open,
}: {
  frame: Frame;
  item: MilestoneItem;
  onToggle: () => void;
  open: boolean;
}): RowParts {
  const { milestone, standing } = item;
  return {
    details: open ? <Details frame={frame} milestone={milestone} standing={standing} /> : null,
    facts: <Facts frame={frame} standing={standing} />,
    label: (
      <span className="min-w-0 font-semibold" data-timeline-milestone-name="" {...pageChrome}>
        <DisclosureButton dense onClick={onToggle} open={open} tabIndex={-1}>
          {standing.state.kind === "done" ? (
            <svg
              aria-hidden="true"
              className="mr-2 inline-block size-[15px] align-[-3px] text-issue-ring-done"
              data-timeline-milestone-done=""
              viewBox="0 0 16 16"
            >
              {issueRing("done")}
            </svg>
          ) : null}
          {milestone.name}
        </DisclosureButton>
      </span>
    ),
    track: (
      <span className="absolute inset-0 block max-[761px]:relative max-[761px]:inset-auto">
        <Bar frame={frame} item={item} open={open} />
        <Diamond frame={frame} item={item} />
      </span>
    ),
  };
}

export function headingParts(): RowParts {
  return {
    details: null,
    facts: null,
    label: (
      <span
        className="font-semibold text-page-muted"
        data-timeline-milestone-outside=""
        {...pageChrome}
      >
        {TIMELINE_WORDS.milestone_outside}
      </span>
    ),
    track: null,
  };
}

export function milestoneKeyEntries(
  items: readonly MilestoneItem[],
  frame: Frame
): readonly { readonly look: string; readonly shown: boolean; readonly words: string }[] {
  const onAxis = (at: number | undefined) =>
    at !== undefined && at >= frame.axis.from && at <= frame.axis.to;
  const afterDue = items.some((item) => {
    const due = item.standing.due;
    if (!lateAfterDue(item.standing) || due === undefined) return false;
    return [item.spans.worked, item.spans.expected].some(
      (span) => span !== undefined && span.to > due && onAxis(Math.max(due, span.from))
    );
  });
  return [
    {
      look: `w-2.5! h-2.5! ${MILESTONE_DUE_LOOK}`,
      shown: items.some((item) => onAxis(item.standing.due)),
      words: TIMELINE_WORDS.milestone_due_key,
    },
    {
      look: MILESTONE_LATE_EXPECTED_LOOK,
      shown: afterDue,
      words: TIMELINE_WORDS.milestone_after_due_key,
    },
  ];
}

export function milestonesExpect(items: readonly MilestoneItem[]): boolean {
  return items.some((item) => item.spans.expected !== undefined);
}
