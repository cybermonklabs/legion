import { ChipText, PaletteScope } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import type { LegionIssueResponse } from "../../api/types";
import { useReadAgainFocus } from "../../components/read-again-focus";
import { pageStateText } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, PHASE_WORDS } from "../issue-page/page-words";
import { buildIssuePath } from "../refs/page-routes";
import { PartHeading } from "./PartHeading";
import { phaseTrack, TRACK_STEPS, type TrackStep } from "./phase-track";
import { type RoundHandoff, roundCounts, type StepRounds } from "./round-counts";

export function PhaseTrack({
  handoffs,
  issueKey,
  legion,
}: {
  handoffs: readonly RoundHandoff[] | undefined;
  issueKey: string;
  legion: LegionIssueResponse | undefined;
}): ReactNode {
  const heading = useRef<HTMLHeadingElement>(null);
  const steps = useRef<HTMLOListElement>(null);
  const focus = useReadAgainFocus({
    attribute: "data-track-step",
    holder: heading,
    readingAgain: handoffs === undefined,
    rows: steps,
  });
  const track = phaseTrack(legion);
  if (track === undefined) return null;
  const rounds: Readonly<Partial<Record<TrackStep, StepRounds>>> = roundCounts(handoffs);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.phase} className="space-y-2">
      <PartHeading ref={heading}>{DASHBOARD_WORDS.parts.phase}</PartHeading>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <PaletteScope name="page">
          <ol className="flex flex-wrap gap-1" {...focus} ref={steps}>
            {TRACK_STEPS.map((step) => {
              const marked = track.marked === step;
              const tone = marked ? "current" : "muted";
              const round = rounds[step];
              if (round === undefined) {
                return (
                  <li
                    aria-current={marked ? "step" : undefined}
                    className="flex"
                    data-track-step={step}
                    key={step}
                    {...pageChrome}
                  >
                    <ChipText label={PHASE_WORDS.steps[step]} tone={tone} />
                  </li>
                );
              }
              return (
                <li
                  aria-current={marked ? "step" : undefined}
                  className="flex"
                  data-track-step={step}
                  key={step}
                >
                  <Link
                    className="flex rounded-xl"
                    to={buildIssuePath({
                      handoffId: round.latestId,
                      key: issueKey,
                      kind: "handoff",
                    })}
                    {...pageChrome}
                  >
                    <ChipText linked tone={tone}>
                      {PHASE_WORDS.steps[step]}{" "}
                      <span className={`tabular-nums ${pageQuietText}`} {...authorText}>
                        {round.count}
                      </span>
                    </ChipText>
                  </Link>
                </li>
              );
            })}
          </ol>
        </PaletteScope>
        {track.words === undefined ? null : (
          <p className={`text-sm font-medium ${pageStateText.waiting}`} {...pageChrome}>
            {track.words}
          </p>
        )}
      </div>
    </section>
  );
}
