import { milestoneForecastWords } from "./milestone-forecast";
import { type MilestoneSign, signLook } from "./milestone-sign";
import type { MilestoneStanding } from "./milestone-standing";
import type { Frame } from "./TimelineRows";
import { type MilestoneItem, milestoneRed } from "./timeline-milestone-rows";
import { TIMELINE_WORDS } from "./timeline-words";

function dueDayOf(standing: MilestoneStanding, frame: MilestoneDays): string | undefined {
  return standing.due === undefined ? undefined : frame.day(standing.due - 1);
}

export interface MilestonePiece {
  readonly forecast?: "dated" | "missing";
  readonly silent?: true;
  readonly text: string;
  readonly tone?: "blocked" | "failed" | "quiet";
}

export type MilestoneDays = Pick<Frame, "day" | "now" | "sameDay">;

const TONES = {
  failed: "inline-block max-w-full text-page-failed",
  quiet: "text-page-quiet",
} as const;

export function pieceLook(piece: MilestonePiece, sign: MilestoneSign): string {
  if (piece.tone === undefined) return "";
  return piece.tone === "blocked" ? `${signLook(sign).tone} wrap-anywhere` : TONES[piece.tone];
}

export function milestonePieces(
  item: MilestoneItem,
  frame: MilestoneDays
): readonly MilestonePiece[] {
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

export function datePieces(item: MilestoneItem, frame: MilestoneDays): readonly MilestonePiece[] {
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
  const forecast = milestoneForecastWords(item.forecast, frame.day);
  const forecastKind =
    item.forecast !== undefined && "missing" in item.forecast ? "missing" : "dated";
  if (
    state.kind === "empty" &&
    estimate === undefined &&
    item.members.length === 0 &&
    item.membersMore === 0 &&
    item.waitsForIssues.length === 0 &&
    item.waitsForMilestones.length === 0 &&
    (item.milestone.waits_for?.milestones.length ?? 0) === 0 &&
    (item.milestone.waits_for?.omitted_milestones ?? 0) === 0 &&
    item.waitsMore === 0 &&
    standing.due === undefined
  ) {
    if (forecast !== undefined) return [{ forecast: forecastKind, text: `${forecast}.` }];
    return [{ text: TIMELINE_WORDS.milestone_empty }];
  }
  const due = dueDayOf(standing, frame);
  const red = milestoneRed(item, frame.now);
  const lead: MilestonePiece =
    due === undefined
      ? { text: TIMELINE_WORDS.milestone_no_due }
      : red.late
        ? { text: TIMELINE_WORDS.milestone_late(due), tone: "failed" }
        : { text: TIMELINE_WORDS.milestone_due(due) };
  const owner = ((): readonly MilestonePiece[] => {
    if (estimate === undefined) return [{ text: TIMELINE_WORDS.milestone_no_estimate }];
    const tone = red.expected ? ({ tone: "failed" } as const) : {};
    const day = frame.day(estimate.at);
    if (estimate.at <= frame.now) {
      return [{ text: TIMELINE_WORDS.milestone_expected_passed(day), ...tone }];
    }
    const firstAt = estimate.firstAt;
    return firstAt === undefined || frame.sameDay(firstAt, estimate.at)
      ? [{ text: TIMELINE_WORDS.milestone_expected(day), ...tone }]
      : [
          { text: TIMELINE_WORDS.milestone_expected_moved(day), ...tone },
          { text: TIMELINE_WORDS.milestone_first_said(frame.day(firstAt)), tone: "quiet" },
        ];
  })();
  return [
    lead,
    ...owner,
    ...(forecast === undefined
      ? []
      : [
          {
            forecast: forecastKind,
            text: ` ${forecast}.`,
            ...(red.forecast ? ({ tone: "failed" } as const) : {}),
          } satisfies MilestonePiece,
        ]),
  ];
}

export function milestoneWords(item: MilestoneItem, frame: Frame): string {
  return milestonePieces(item, frame)
    .map((piece) => piece.text)
    .join("");
}
