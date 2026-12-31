import { Icon } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { DisplayMenu } from "../../components/DisplayMenu";
import { SegmentedControl } from "../../components/SegmentedControl";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
} from "../../theme/shell-classes";

export type RunLevel = "deep" | "fast" | "standard";

export type ApprovalMode = "ask" | "auto_review";

export interface RunControlsModel {
  readonly level: RunLevel;
  readonly mode: ApprovalMode;
  readonly setLevel: (level: RunLevel) => void;
  readonly setMode: (mode: ApprovalMode) => void;
}

interface LevelBound {
  readonly calls: number;
  readonly effort: string;
  readonly gives: string;
  readonly label: string;
  readonly level: RunLevel;
}

export const LEVEL_BOUNDS: readonly [LevelBound, LevelBound, LevelBound] = [
  {
    calls: 6,
    effort: "low",
    gives: "a quick answer from a few reads",
    label: "Fast",
    level: "fast",
  },
  {
    calls: 24,
    effort: "medium",
    gives: "reads more before it answers",
    label: "Standard",
    level: "standard",
  },
  {
    calls: 80,
    effort: "high",
    gives: "reads the most and thinks longest, for hard questions",
    label: "Deep",
    level: "deep",
  },
];

function boundOf(level: RunLevel): LevelBound {
  return LEVEL_BOUNDS.find((one) => one.level === level) ?? LEVEL_BOUNDS[1];
}

export function levelWords(level: RunLevel): string {
  const bound = boundOf(level);
  return `${bound.label}: ${bound.gives}.`;
}

export function levelBounds(level: RunLevel): string {
  const bound = boundOf(level);
  return `Up to ${bound.calls} model calls, ${bound.effort} reasoning effort.`;
}

const MODE_LABELS: Readonly<Record<ApprovalMode, string>> = {
  ask: "Ask",
  auto_review: "Auto-review",
};

const MODE_DETAILS: Readonly<Record<ApprovalMode, string>> = {
  ask: "Every plan waits for you to approve it.",
  auto_review:
    "A review model reads your words and the plan, never what the tools read. A change it judges inside your request runs; the others wait for you.",
};

const WAITS_IN_BOTH = [
  "An approval or a review, in your name.",
  "An answer to an ask, or a decline of one, in your name.",
  "A decision that you keep.",
  "A check result in your name.",
  "A change to Dispatch's settings.",
  "A change that Dispatch delivers to a live agent session, so that it starts or interrupts that session's work: for example a message to a session, a comment that mentions one, or a priority change on an issue that a live agent works on.",
];

const ALSO_WAITS_IN_AUTO_REVIEW = ["Any change that writes text that others read."];

const MODES: readonly ApprovalMode[] = ["ask", "auto_review"];

const TRIGGER = `inline-flex min-h-11 items-center gap-1 rounded-lg border px-2 text-sm whitespace-nowrap sm:min-h-8 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

function WhatWaits(): ReactNode {
  return (
    <div className="max-w-md px-2 pt-2 pb-1 text-sm" data-testid="run-mode-waits">
      <p className="font-semibold">Waits in both modes</p>
      <ul className="list-disc pl-5">
        {WAITS_IN_BOTH.map((one) => (
          <li key={one}>{one}</li>
        ))}
      </ul>
      <div className="mt-2 rounded border px-2 py-1 text-xs">
        <p className="font-semibold">Also waits in Auto-review</p>
        <ul className="list-disc pl-5">
          {ALSO_WAITS_IN_AUTO_REVIEW.map((one) => (
            <li key={one}>{one}</li>
          ))}
        </ul>
      </div>
      <p className={`mt-2 text-xs ${textMutedOnCanvas}`}>Reads never wait.</p>
    </div>
  );
}

export function RunControls({
  controls,
  end,
}: {
  readonly controls: RunControlsModel;
  readonly end?: ReactNode;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <div className="mt-2" data-testid="run-controls">
      <div className="flex flex-wrap items-center gap-2">
        <DisplayMenu
          closeOnChoice
          footer={<WhatWaits />}
          label="Approvals for this conversation"
          onOpenChange={setOpen}
          open={open}
          openOnArrow
          sections={[
            {
              id: "mode",
              label: "Approvals for this conversation",
              onChange: (value) => {
                const mode = MODES.find((one) => one === value);
                if (mode !== undefined) controls.setMode(mode);
              },
              options: MODES.map((mode) => ({
                detail: MODE_DETAILS[mode],
                label: MODE_LABELS[mode],
                value: mode,
              })),
              value: controls.mode,
            },
          ]}
          trigger={
            <>
              Approvals: {MODE_LABELS[controls.mode]}
              <Icon name="chevron-down" />
            </>
          }
          triggerClassName={TRIGGER}
        />
        <SegmentedControl
          label="Level"
          onChange={(value) => {
            const level = LEVEL_BOUNDS.find((one) => one.level === value)?.level;
            if (level !== undefined) controls.setLevel(level);
          }}
          parts={[
            { label: LEVEL_BOUNDS[0].label, value: LEVEL_BOUNDS[0].level },
            { label: LEVEL_BOUNDS[1].label, value: LEVEL_BOUNDS[1].level },
            { label: LEVEL_BOUNDS[2].label, value: LEVEL_BOUNDS[2].level },
          ]}
          size="compact"
          value={controls.level}
        />
        {end === undefined ? null : <div className="ml-auto">{end}</div>}
      </div>
      <p
        className={`mt-1 text-xs ${textMutedOnSurface}`}
        data-testid="run-level-words"
        title={levelBounds(controls.level)}
      >
        {levelWords(controls.level)}
      </p>
    </div>
  );
}
