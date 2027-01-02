import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { issueRing } from "@legion/design/forms";

import { issuesShow, type MilestoneStanding, type ShownState } from "./milestone-standing";
import { instant, type TaskState, taskState } from "./timeline-arithmetic";
import { TIMELINE_WORDS } from "./timeline-words";

type Actor = MilestoneRead["updated_by"];

export const RINGS: Readonly<Record<TaskState, readonly [string, string]>> = {
  done: ["done", "text-issue-ring-done"],
  not_started: ["backlog", "text-issue-ring-idle"],
  under_way: ["testing", "text-issue-ring-active"],
};

export interface SignFound {
  readonly from: "issues" | "nothing" | "tasks";
  readonly kind: ShownState;
}

export type MilestoneSign =
  | { readonly kind: "done" }
  | {
      readonly by: "derived";
      readonly found: SignFound;
      readonly kind: "not_started" | "under_way";
    }
  | {
      readonly by: "owner";
      readonly found: SignFound;
      readonly kind: "blocked" | "not_started" | "under_way";
      readonly note: string | null;
      readonly setAt: number | undefined;
      readonly setBy: Actor | undefined;
    };

export interface SignLook {
  readonly glyph: string;
  readonly state: string;
  readonly tone: string;
  readonly words: string | undefined;
}

const BLOCKED = "blocked";
const BLOCKED_TONE = "text-page-step";

function foundOf(milestone: MilestoneRead, standing: MilestoneStanding, now: number): SignFound {
  const state = standing.state;
  if (state.kind === "finished") return { from: state.from, kind: "done" };
  if (state.kind === "empty") {
    const shown = issuesShow(milestone);
    return shown === undefined
      ? { from: "nothing", kind: "not_started" }
      : { from: "issues", kind: shown };
  }
  const started = standing.found.some((task) => taskState(task, now) !== "not_started");
  return { from: "tasks", kind: started ? "under_way" : "not_started" };
}

export function milestoneSign(
  milestone: MilestoneRead,
  standing: MilestoneStanding,
  now: number
): MilestoneSign {
  if (standing.state.kind === "done") return { kind: "done" };
  const found = foundOf(milestone, standing, now);
  const read: Partial<MilestoneRead> = milestone;
  const status = read.status ?? null;
  if (status !== null) {
    return {
      by: "owner",
      found,
      kind: status,
      note: read.status_note ?? null,
      setAt: instant(read.status_set_at ?? null),
      setBy: read.status_set_by ?? undefined,
    };
  }
  return found.kind === "done" ? { kind: "done" } : { by: "derived", found, kind: found.kind };
}

export function waitsToStart(sign: MilestoneSign): boolean {
  return (
    sign.kind === "not_started" || (sign.kind === "blocked" && sign.found.kind === "not_started")
  );
}

export function signLook(sign: MilestoneSign): SignLook {
  if (sign.kind === "blocked") {
    return {
      glyph: BLOCKED,
      state: TIMELINE_WORDS.milestone_blocked_state,
      tone: BLOCKED_TONE,
      words: TIMELINE_WORDS.milestone_blocked(sign.note),
    };
  }
  const [glyph, tone] = RINGS[sign.kind];
  return { glyph, state: TIMELINE_WORDS.states[sign.kind], tone, words: undefined };
}

export function SignGlyph({ sign }: { sign: MilestoneSign }) {
  const look = signLook(sign);
  const className = `mr-2 inline-block size-[15px] align-[-2px] ${look.tone}`;
  if (look.glyph === BLOCKED) {
    return (
      <svg
        aria-hidden="true"
        className={className}
        data-timeline-milestone-state={sign.kind}
        fill="none"
        stroke="currentColor"
        strokeLinecap="round"
        strokeWidth="1.6"
        viewBox="0 0 16 16"
      >
        <circle cx="8" cy="8" r="6" />
        <path d="M3.8 12.2l8.4-8.4" />
      </svg>
    );
  }
  return (
    <svg
      aria-hidden="true"
      className={className}
      data-timeline-milestone-state={sign.kind}
      viewBox="0 0 16 16"
    >
      {issueRing(look.glyph)}
    </svg>
  );
}
