import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { DisclosureButton } from "@legion/design/ui";

import { actorLabelText } from "../../refs/AgentName";
import { pageChrome } from "../page-marks";
import { MINUTE } from "../plan-filter/gantt-time";
import type { MilestoneStanding } from "./milestone-standing";
import { type Frame, type RowParts, share } from "./TimelineRows";
import { hoursWords, instant } from "./timeline-arithmetic";
import { TIMELINE_WORDS } from "./timeline-words";

const FACTS = "block text-xs text-page-muted";
const INK = "text-page-ink";

function dueDayOf(standing: MilestoneStanding, frame: Frame): string | undefined {
  return standing.due === undefined ? undefined : frame.day(standing.due - 1);
}

export function milestoneWords(standing: MilestoneStanding, frame: Frame): string {
  const due = dueDayOf(standing, frame);
  const state = standing.state;
  switch (state.kind) {
    case "done":
      return TIMELINE_WORDS.milestone_done(frame.day(state.at), state.daysLate, due);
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

function Diamond({
  frame,
  milestone,
  standing,
}: {
  frame: Frame;
  milestone: MilestoneRead;
  standing: MilestoneStanding;
}) {
  const due = standing.due;
  if (due === undefined) return null;
  const place = share(frame.axis, due);
  if (place < 0 || place > 100) return null;
  const state = standing.state;
  const late = state.kind === "open" && state.finish?.lateness === "late";
  return (
    <span aria-hidden="true" className="absolute inset-y-0 block" style={{ left: `${place}%` }}>
      <span
        className={`absolute top-1/2 block size-2.5 -translate-x-1/2 -translate-y-1/2 rotate-45 rounded-xs border-[1.5px] ${
          late ? "border-page-failed bg-page-failed" : "border-page-ink bg-page-paper"
        }`}
        data-timeline-milestone-due=""
        title={TIMELINE_WORDS.milestone_diamond(milestone.name, frame.day(due - 1))}
      />
    </span>
  );
}

export function milestoneParts({
  frame,
  milestone,
  onToggle,
  open,
  standing,
}: {
  frame: Frame;
  milestone: MilestoneRead;
  onToggle: () => void;
  open: boolean;
  standing: MilestoneStanding;
}): RowParts {
  return {
    details: open ? <Details frame={frame} milestone={milestone} standing={standing} /> : null,
    facts: <Facts frame={frame} standing={standing} />,
    label: (
      <span className="min-w-0 font-semibold" data-timeline-milestone-name="" {...pageChrome}>
        <DisclosureButton dense onClick={onToggle} open={open} tabIndex={-1}>
          {milestone.name}
        </DisclosureButton>
      </span>
    ),
    track: <Diamond frame={frame} milestone={milestone} standing={standing} />,
  };
}
