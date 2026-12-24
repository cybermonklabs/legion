import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { LegionIssueResponse } from "../../api/types";
import { pageHairBorder, pageInkBorder, pageRowHoverBg, pageStateText } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, PHASE_WORDS } from "../issue-page/page-words";
import { buildIssuePath } from "../refs/page-routes";
import { phaseTrack, TRACK_STEPS, type TrackStep } from "./phase-track";
import { type RoundHandoff, roundCounts, type StepRounds } from "./round-counts";

function pillClasses(marked: boolean): string {
  return `inline-flex items-center gap-1.5 rounded-full border px-2.5 text-xs leading-6 ${
    marked ? `${pageInkBorder} font-semibold ${pageInkText}` : `${pageHairBorder} ${pageMutedText}`
  }`;
}

export function PhaseTrack({
  handoffs,
  issueKey,
  legion,
}: {
  handoffs: readonly RoundHandoff[] | undefined;
  issueKey: string;
  legion: LegionIssueResponse | undefined;
}): ReactNode {
  const track = phaseTrack(legion);
  if (track === undefined) return null;
  const rounds: Readonly<Partial<Record<TrackStep, StepRounds>>> = roundCounts(handoffs);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.phase} className="space-y-2">
      <h2
        className={`text-xs font-semibold tracking-wide uppercase ${pageQuietText}`}
        {...pageChrome}
      >
        {DASHBOARD_WORDS.parts.phase}
      </h2>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <ol className="flex flex-wrap gap-1.5">
          {TRACK_STEPS.map((step) => {
            const marked = track.marked === step;
            const round = rounds[step];
            if (round === undefined) {
              return (
                <li
                  aria-current={marked ? "step" : undefined}
                  className={pillClasses(marked)}
                  key={step}
                  {...pageChrome}
                >
                  {PHASE_WORDS.steps[step]}
                </li>
              );
            }
            return (
              <li aria-current={marked ? "step" : undefined} className="flex" key={step}>
                <Link
                  className={`${pillClasses(marked)} ${pageRowHoverBg} hover:underline`}
                  to={buildIssuePath({ handoffId: round.latestId, key: issueKey, kind: "handoff" })}
                  {...pageChrome}
                >
                  {PHASE_WORDS.steps[step]}{" "}
                  <span className={`tabular-nums ${pageQuietText}`} {...authorText}>
                    {round.count}
                  </span>
                </Link>
              </li>
            );
          })}
        </ol>
        {track.words === undefined ? null : (
          <p className={`text-sm font-medium ${pageStateText.waiting}`} {...pageChrome}>
            {track.words}
          </p>
        )}
      </div>
    </section>
  );
}
