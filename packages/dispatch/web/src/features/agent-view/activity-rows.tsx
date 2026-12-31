import type { AgentStreamSubagent } from "@legion/contracts";
import type {
  AgentStreamPlanChange,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { DisclosureButton } from "@legion/design/ui";
import { memo, type ReactNode, useContext, useId } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { surfaceMutedHoverBg, textMutedOnCanvas } from "../../theme/classes";
import {
  focusVisibleRing,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { PLAN_LOOKS, StateMark, SUBAGENT_LOOKS } from "./ActivityLists";
import { SubagentOpener } from "./subagent-opener";
import { useRowFocus, useToolRowOpen } from "./tool-run-store";

function changeWords({ content, from, to }: AgentStreamPlanChange): string {
  if (to === undefined) return `"${content}" removed`;
  const word = PLAN_LOOKS[to].word.toLowerCase();
  if (from !== undefined) return `"${content}" ${word}`;
  return to === "pending" ? `"${content}" added` : `"${content}" added, ${word}`;
}

function changesWords(count: number): string {
  return `${count} ${count === 1 ? "change" : "changes"}`;
}

export function planChangeWords(changes: readonly AgentStreamPlanChange[], omitted = 0): string {
  if (changes.length === 0) return omitted === 0 ? "no change" : changesWords(omitted);
  const more = omitted === 0 ? "" : ` · ${omitted} more ${omitted === 1 ? "change" : "changes"}`;
  if (
    changes.length > 1 &&
    changes.every(({ from, to }) => from === undefined && to === "pending")
  ) {
    return `${changes.length} to-dos added${more}`;
  }
  return `${changes.map(changeWords).join(" · ")}${more}`;
}

export const TO_DO = "To-do";

export function PlanLine({
  changes,
  omitted,
  status,
  toolCallId,
}: {
  changes: readonly AgentStreamPlanChange[];
  omitted: number | undefined;
  status: AgentStreamToolStatus;
  toolCallId: string;
}): ReactNode {
  const words = planChangeWords(changes, omitted);
  return (
    <div
      className={`my-1 flex min-h-8 min-w-0 items-center text-xs ${textSecondaryOnCanvas}`}
      data-kind="plan"
      data-status={status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
    >
      <TruncatedText className="min-w-0" title={`${TO_DO} · ${words}`}>
        <span className={`font-semibold ${textPrimaryOnCanvas}`} data-testid="agent-plan-line">
          {TO_DO}
        </span>{" "}
        · {words}
      </TruncatedText>
    </div>
  );
}

function CallRoot({
  children,
  status,
  toolCallId,
}: {
  children: ReactNode;
  status: AgentStreamToolStatus;
  toolCallId: string;
}): ReactNode {
  const row = useRowFocus(toolCallId);
  return (
    <div
      className={`my-1 min-w-0 text-xs ${textSecondaryOnCanvas}`}
      data-kind="subagent"
      data-status={status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
      ref={row}
    >
      {children}
    </div>
  );
}

interface Fold {
  readonly flip: () => void;
  readonly id: string;
  readonly open: boolean;
}

function useFold(toolCallId: string, part?: "others"): Fold {
  const [toggled, setToggled] = useToolRowOpen(toolCallId, part);
  const id = useId();
  const open = toggled ?? false;
  return { flip: () => setToggled(!open), id, open };
}

function ResultToggle({ fold }: { fold: Fold }): ReactNode {
  return (
    <span
      className={`ml-auto flex shrink-0 items-center any-pointer-coarse:min-h-11 ${textMutedOnCanvas}`}
    >
      <DisclosureButton
        aria-controls={fold.id}
        data-testid="agent-tool-result-toggle"
        dense
        onClick={fold.flip}
        open={fold.open}
        tone="inherit"
      >
        result
      </DisclosureButton>
    </span>
  );
}

function Folded({ children, fold }: { children: ReactNode; fold: Fold }): ReactNode {
  return <div id={fold.id}>{fold.open ? children : null}</div>;
}

function Dot(): ReactNode {
  return <span className="shrink-0 whitespace-pre"> · </span>;
}

const SubagentLine = memo(function SubagentLine({
  subagent,
}: {
  subagent: AgentStreamSubagent;
}): ReactNode {
  const open = useContext(SubagentOpener);
  const { agent, state, title, transcriptCursor } = subagent;
  const look = SUBAGENT_LOOKS[state];
  const words = (
    <>
      <StateMark mark={look.mark} />
      <span className="flex min-w-0 items-center">
        <TruncatedText className={`min-w-0 ${textPrimaryOnCanvas}`} title={title}>
          {title}
        </TruncatedText>
        {agent === undefined ? null : (
          <>
            <Dot />
            <TruncatedText className="max-w-1/3 shrink-0" title={agent}>
              {agent}
            </TruncatedText>
          </>
        )}
        <Dot />
        <span className={`shrink-0 ${look.tone ?? ""}`}>{look.word}</span>
      </span>
    </>
  );
  return (
    <div
      className="flex min-h-8 min-w-0 items-center gap-2"
      data-state={state}
      data-testid="agent-subagent-line"
    >
      {open === null || transcriptCursor === undefined ? (
        <span className="flex min-w-0 items-center gap-2">{words}</span>
      ) : (
        // biome-ignore lint/plugin/native-control: the design's buttons take only a string child, so none can draw this subagent's mark and its words as one control
        <button
          className={`-mx-1 flex min-h-8 min-w-0 items-center gap-2 rounded-md px-1 text-left focus-visible:outline-none focus-visible:ring-2 ${focusVisibleRing} ${surfaceMutedHoverBg}`}
          onClick={(event) => open(subagent, event.currentTarget)}
          type="button"
        >
          {words}
        </button>
      )}
    </div>
  );
});

const LINES_SHOWN = 8;

function subagentsWords(count: number): string {
  return `${count} ${count === 1 ? "subagent" : "subagents"}`;
}

function moreWords(count: number): string {
  return `${count} more ${count === 1 ? "subagent" : "subagents"}`;
}

function drawn(subagents: readonly AgentStreamSubagent[]): ReactNode {
  return subagents.map((subagent) => <SubagentLine key={subagent.id} subagent={subagent} />);
}

export function SubagentLines({
  children,
  omitted,
  status,
  subagents,
  toolCallId,
  toolName,
}: {
  children?: ReactNode;
  omitted: number;
  status: AgentStreamToolStatus;
  subagents: readonly AgentStreamSubagent[];
  toolCallId: string;
  toolName: string;
}): ReactNode {
  const fold = useFold(toolCallId);
  const others = useFold(toolCallId, "others");
  const [only] = subagents;
  if (only !== undefined && subagents.length === 1 && omitted === 0) {
    return (
      <CallRoot status={status} toolCallId={toolCallId}>
        <div className="flex min-w-0 items-center gap-2">
          <SubagentLine subagent={only} />
          {children === undefined ? null : <ResultToggle fold={fold} />}
        </div>
        {children === undefined ? null : <Folded fold={fold}>{children}</Folded>}
      </CallRoot>
    );
  }
  const hidden = subagents.slice(LINES_SHOWN);
  const words = `${toolName} · started ${subagentsWords(subagents.length + omitted)}`;
  return (
    <CallRoot status={status} toolCallId={toolCallId}>
      <div className="flex min-h-8 min-w-0 items-center gap-2">
        <TruncatedText className="min-w-0" title={words}>
          <span data-testid="agent-subagents-started">{words}</span>
        </TruncatedText>
        {children === undefined ? null : <ResultToggle fold={fold} />}
      </div>
      {children === undefined ? null : <Folded fold={fold}>{children}</Folded>}
      <div className="pl-4">
        {drawn(subagents.slice(0, LINES_SHOWN))}
        {hidden.length === 0 ? null : (
          <>
            <div
              className={`flex min-h-8 min-w-0 items-center any-pointer-coarse:min-h-11 ${textMutedOnCanvas}`}
            >
              <DisclosureButton
                aria-controls={others.id}
                data-testid="agent-subagents-more"
                dense
                onClick={others.flip}
                open={others.open}
                tone="inherit"
              >
                {moreWords(hidden.length)}
              </DisclosureButton>
            </div>
            <Folded fold={others}>{drawn(hidden)}</Folded>
          </>
        )}
        {omitted === 0 ? null : (
          <p className={textMutedOnCanvas}>{`${moreWords(omitted)} not shown`}</p>
        )}
      </div>
    </CallRoot>
  );
}
