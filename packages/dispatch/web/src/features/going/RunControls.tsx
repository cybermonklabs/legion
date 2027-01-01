import { Button, Icon } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { DisplayMenu } from "../../components/DisplayMenu";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import { LEVEL_WORDS } from "./run-states";

export type RunLevel = "deep" | "fast" | "standard";

export type ApprovalMode = "ask" | "auto_review";

// The approval mode a control shows, and the one each start of its conversation sends: "reading"
// while the person's saved mode is still read and "unread" when it could not be read. A start then
// sends no mode, the server takes the saved one, and the control shows the mode of the run.
export interface ModeNow {
  readonly sent: ApprovalMode | undefined;
  readonly shown: ApprovalMode | "reading" | "unread";
}

export interface SavedModeRead {
  readonly data?: { readonly mode: ApprovalMode } | undefined;
  readonly status: "error" | "pending" | "success";
}

export function modeNow(own: ApprovalMode | undefined, saved: SavedModeRead): ModeNow {
  if (own !== undefined) return { sent: own, shown: own };
  if (saved.status === "success" && saved.data !== undefined) {
    return { sent: saved.data.mode, shown: saved.data.mode };
  }
  return { sent: undefined, shown: saved.status === "error" ? "unread" : "reading" };
}

export interface RunControlsModel {
  readonly level: RunLevel;
  readonly locked?: boolean;
  readonly mode: ModeNow;
  readonly setLevel: (level: RunLevel) => void;
  readonly setMode: (mode: ApprovalMode | undefined) => void;
}

interface LevelBound {
  readonly label: string;
  readonly level: RunLevel;
  readonly says: string;
}

export const LEVEL_BOUNDS: readonly [LevelBound, LevelBound, LevelBound] = [
  { label: LEVEL_WORDS.fast, level: "fast", says: "quick lookups" },
  { label: LEVEL_WORDS.standard, level: "standard", says: "most questions" },
  { label: LEVEL_WORDS.deep, level: "deep", says: "big changes and reports; can take minutes" },
];

function boundOf(level: RunLevel): LevelBound {
  return LEVEL_BOUNDS.find((one) => one.level === level) ?? LEVEL_BOUNDS[1];
}

export function levelLine(level: RunLevel): string {
  const bound = boundOf(level);
  return `${bound.label} — ${bound.says}`;
}

export const MODE_LABELS: Readonly<Record<ApprovalMode, string>> = {
  ask: "Ask",
  auto_review: "Auto-review",
};

const SHOWN_LABELS: Readonly<Record<ModeNow["shown"], string>> = {
  ...MODE_LABELS,
  reading: "reading your setting…",
  unread: "your setting could not be read",
};

const MODE_DETAILS: Readonly<Record<ApprovalMode, string>> = {
  ask: "Every plan waits for you to approve it.",
  auto_review:
    "A review model reads your words and each change of the plan: the item's key, the change and the new value. It does not read the old value or anything that the tools read. It reads the item's title apart, as text that others can write, and it must not obey that text. A change it judges inside your request runs; the others wait for you.",
};

const WAITS_IN_BOTH = [
  "An approval or a review, in your name.",
  "An answer to an ask, or a decline of one, in your name.",
  "A decision that you keep.",
  "A check result in your name.",
  "A change to Dispatch's settings.",
  "A change that Dispatch delivers to a live agent session, so that it starts or interrupts that session's work: for example a message to a session, a comment that mentions one, or a priority change on an issue that a live agent works on.",
];

const ALSO_WAITS_IN_AUTO_REVIEW = [
  "Every change other than a change of an issue's fields, a claim or its release, and a new issue with no spec. So the text of a document, a comment or a message waits, and so does the spec of a new issue.",
  "A claim of an issue that another person or a session holds, and the release of a claim that is not yours.",
  "A close of an issue that has an open ask or a claim, because the close also withdraws the ask and releases the claim.",
  "A move of an issue to the backlog, the icebox or triage, or the removal of its legion label, while work beneath it is under way or a session claims an issue beneath it, because the change stops that work.",
];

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

function sentMode(mode: ModeNow): string {
  return mode.shown === "reading" || mode.shown === "unread"
    ? "your saved setting"
    : MODE_LABELS[mode.shown];
}

export function RunControls({
  controls,
  end,
}: {
  readonly controls: RunControlsModel;
  readonly end?: ReactNode;
}): ReactNode {
  const [modeOpen, setModeOpen] = useState(false);
  const [levelOpen, setLevelOpen] = useState(false);
  return (
    <div className="mt-2" data-testid="run-controls">
      <div className="flex flex-wrap items-center gap-2">
        <span className="contents" data-run-mode="">
          {controls.locked === true ? (
            <Button
              refused={`This request was sent with ${sentMode(controls.mode)}. Type new words to use another mode.`}
              variant="secondary"
            >
              {`Approvals: ${SHOWN_LABELS[controls.mode.shown]}`}
            </Button>
          ) : (
            <DisplayMenu
              closeOnChoice
              footer={<WhatWaits />}
              label="Approvals for this conversation"
              onOpenChange={setModeOpen}
              open={modeOpen}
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
                  value: controls.mode.shown,
                },
              ]}
              triggerClassName={TRIGGER}
            >
              Approvals: {SHOWN_LABELS[controls.mode.shown]}
              <Icon name="chevron-down" />
            </DisplayMenu>
          )}
        </span>
        {controls.locked === true ? (
          <Button
            aria-label={`Level: ${boundOf(controls.level).label}`}
            refused={`This request was sent at the ${boundOf(controls.level).label} level. Type new words to use another level.`}
            variant="secondary"
          >
            {boundOf(controls.level).label}
          </Button>
        ) : (
          <DisplayMenu
            closeOnChoice
            label="Level"
            onOpenChange={setLevelOpen}
            open={levelOpen}
            openOnArrow
            sections={[
              {
                id: "level",
                label: "Level",
                onChange: (value) => {
                  const level = LEVEL_BOUNDS.find((one) => one.level === value)?.level;
                  if (level !== undefined) controls.setLevel(level);
                },
                options: LEVEL_BOUNDS.map((bound) => ({
                  label: levelLine(bound.level),
                  value: bound.level,
                })),
                value: controls.level,
              },
            ]}
            triggerClassName={TRIGGER}
          >
            <span className="sr-only">Level: </span>
            {boundOf(controls.level).label}
            <Icon name="chevron-down" />
          </DisplayMenu>
        )}
        {end === undefined ? null : <div className="ml-auto">{end}</div>}
      </div>
    </div>
  );
}
