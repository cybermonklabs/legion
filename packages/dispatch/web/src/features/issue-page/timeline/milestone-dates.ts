import { openMilestoneWaitLabels } from "../milestone-waits";
import type { MilestoneStanding } from "./milestone-standing";
import type { Frame } from "./TimelineRows";
import type { MilestoneItem } from "./timeline-milestone-rows";
import { TIMELINE_WORDS } from "./timeline-words";

export type MilestoneFrame = Pick<Frame, "day" | "now" | "sameDay">;

function dueDayOf(standing: MilestoneStanding, frame: MilestoneFrame): string | undefined {
  return standing.due === undefined ? undefined : frame.day(standing.due - 1);
}

export function lateAfterDue(standing: MilestoneStanding): boolean {
  return standing.state.kind === "open" || standing.state.kind === "empty";
}

export interface WordPiece {
  readonly silent?: true;
  readonly text: string;
  readonly tone?: "blocked" | "failed" | "quiet";
}

function certainForecast(
  item: MilestoneItem
): { readonly at: number; readonly sooner: boolean } | undefined {
  const state = item.standing.state;
  return state.kind === "open" && state.finish?.lateness === "late" ? state.finish : undefined;
}

export function pastDue(item: MilestoneItem, now: number): boolean {
  const due = item.standing.due;
  if (due === undefined || !lateAfterDue(item.standing)) return false;
  return (
    now >= due ||
    (item.estimate !== undefined && item.estimate.at >= due) ||
    certainForecast(item) !== undefined
  );
}

export function milestonePieces(item: MilestoneItem, frame: MilestoneFrame): readonly WordPiece[] {
  const pieces = datePieces(item, frame);
  if (item.sign.kind !== "blocked") return pieces;
  const reason = TIMELINE_WORDS.milestone_blocked_reason(item.sign.note);
  const [first, ...rest] = pieces;
  return [
    {
      silent: true,
      text: TIMELINE_WORDS.milestone_blocked_lead(reason !== undefined),
      tone: "blocked",
    },
    ...(reason === undefined ? [] : [{ text: ` ${reason}`, tone: "blocked" as const }]),
    ...(first === undefined ? [] : [{ ...first, text: ` ${first.text.trimStart()}` }]),
    ...rest,
  ];
}

export function datePieces(item: MilestoneItem, frame: MilestoneFrame): readonly WordPiece[] {
  const { estimate, standing } = item;
  const state = standing.state;
  if (state.kind === "done") {
    return [{ text: TIMELINE_WORDS.milestone_done(frame.day(state.at), state.daysLate) }];
  }
  if (state.kind === "finished") {
    return [
      {
        text:
          state.from === "issues"
            ? TIMELINE_WORDS.milestone_issues_closed
            : TIMELINE_WORDS.milestone_finished,
      },
    ];
  }
  if (
    state.kind === "empty" &&
    estimate === undefined &&
    item.members.length === 0 &&
    item.membersMore === 0 &&
    item.waitsForIssues.length === 0 &&
    item.waitsForMilestones.length === 0 &&
    item.waitsMore === 0 &&
    standing.due === undefined
  ) {
    const waits = item.milestone.waits_for;
    if (
      (waits?.omitted_milestones ?? 0) > 0 ||
      openMilestoneWaitLabels(waits).some((label) => label.issueKey !== undefined)
    ) {
      return [];
    }
    return [{ text: TIMELINE_WORDS.milestone_empty }];
  }
  const due = dueDayOf(standing, frame);
  const lead: WordPiece =
    due === undefined
      ? { text: TIMELINE_WORDS.milestone_no_due }
      : pastDue(item, frame.now)
        ? { text: TIMELINE_WORDS.milestone_late(due), tone: "failed" }
        : { text: TIMELINE_WORDS.milestone_due(due) };
  const forecast = certainForecast(item);
  const pieces = ((): readonly WordPiece[] => {
    if (estimate === undefined) return [lead, { text: TIMELINE_WORDS.milestone_no_estimate }];
    const day = frame.day(estimate.at);
    if (estimate.at <= frame.now) {
      return [lead, { text: TIMELINE_WORDS.milestone_expected_passed(day), tone: "failed" }];
    }
    const firstAt = estimate.firstAt;
    return firstAt === undefined || frame.sameDay(firstAt, estimate.at)
      ? [lead, { text: TIMELINE_WORDS.milestone_expected(day) }]
      : [
          lead,
          { text: TIMELINE_WORDS.milestone_expected_moved(day) },
          { text: TIMELINE_WORDS.milestone_first_said(frame.day(firstAt)), tone: "quiet" },
        ];
  })();
  return forecast === undefined
    ? pieces
    : [
        ...pieces,
        {
          text: TIMELINE_WORDS.milestone_forecast_late(frame.day(forecast.at), forecast.sooner),
          tone: "failed",
        },
      ];
}
