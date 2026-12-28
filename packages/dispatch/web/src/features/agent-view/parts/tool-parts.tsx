import { type ToolCallMessagePartProps, useAuiState } from "@assistant-ui/react";
import type { AgentStreamToolKind } from "@legion/contracts";
import { type ReactNode, useContext, useMemo } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";
import type { AgentToolArtifact } from "../conversation";
import { turnKey } from "../dispatch-marks";
import { callQuestions } from "../native-question";
import { callMember, type RunMember, type RunsStore } from "../thread-runs";
import { type Held, XS_LINE_PX } from "../turn-frames";
import {
  CALL_BOX_WORDS_INDENT,
  PlanRow,
  planRowWords,
  ROW_WORDS_INDENT,
  SubagentCall,
  type SubagentRows,
  subagentCallWords,
  subagentRows,
} from "./activity-rows";
import { AgentReadsContext } from "./agent-reads";
import { CodeDiff } from "./code-diff";
import { LeftOut } from "./left-out";
import { FormWords } from "./question-form";
import { TerminalBlock } from "./terminal-block";
import { ToolApproval } from "./tool-approval";
import { ToolFallback, ToolFallbackResult } from "./tool-fallback";
import { HELD_RUN_LINE, RunMemberBox } from "./tool-group";

export const KIND_WORDS: Readonly<Record<AgentStreamToolKind, string>> = {
  edit: "Edit",
  execute: "Run",
  fetch: "Fetch",
  other: "Tool",
  plan: "To-do",
  question: "Question from the agent",
  read: "Read",
  search: "Search",
  subagent: "Subagent",
};

const NO_ARTIFACT: AgentToolArtifact = Object.freeze({ isError: false, status: "pending" });

function artifactOf(artifact: unknown): AgentToolArtifact {
  return (artifact as AgentToolArtifact | undefined) ?? NO_ARTIFACT;
}

function callLabel(artifact: AgentToolArtifact, toolName: string): string {
  return artifact.kind === undefined ? toolName : KIND_WORDS[artifact.kind];
}

function callTitle(artifact: AgentToolArtifact, toolName: string): string | undefined {
  return artifact.kind === undefined ? artifact.title : (artifact.title ?? toolName);
}

type CallChoice =
  | { readonly kind: "edit" | "execute" | "fallback" | "plan" | "question" }
  | { readonly kind: "subagent"; readonly rows: SubagentRows };

function callChoice(artifact: AgentToolArtifact): CallChoice {
  if (artifact.question !== undefined) return { kind: "question" };
  switch (artifact.kind) {
    case "edit":
    case "execute":
    case "plan":
      return { kind: artifact.kind };
    case "subagent": {
      const rows = subagentRows(artifact);
      return rows.listed.length + rows.omitted === 0
        ? { kind: "fallback" }
        : { kind: "subagent", rows };
    }
    default:
      return { kind: "fallback" };
  }
}

const HELD_CALL_LINE = { className: "my-1", down: 8 } as const;

function HeldToolPart({
  artifact: raw,
  member,
  toolName,
}: Pick<ToolCallMessagePartProps, "artifact" | "toolName"> & { member: RunMember }): ReactNode {
  const opens = useContext(AgentReadsContext)?.openSubagent !== undefined;
  const artifact = artifactOf(raw);
  const choice = callChoice(artifact);
  const label = callLabel(artifact, toolName);
  const title = callTitle(artifact, toolName);
  const words =
    choice.kind === "plan"
      ? `${label} · ${planRowWords(artifact)}`
      : choice.kind === "subagent"
        ? subagentCallWords(toolName, choice.rows, opens)
        : title === undefined || title === ""
          ? label
          : `${label} · ${title}`;
  const indent =
    choice.kind === "plan" || choice.kind === "subagent" ? ROW_WORDS_INDENT : CALL_BOX_WORDS_INDENT;
  return (
    <RunMemberBox held member={member}>
      <p className={`${HELD_CALL_LINE.className} ${indent} truncate text-xs ${textMutedOnCanvas}`}>
        {words}
      </p>
    </RunMemberBox>
  );
}

export function heldCall(
  turn: string,
  part: Pick<ToolCallMessagePartProps, "artifact" | "toolCallId" | "toolName">,
  runs: RunsStore
): Held {
  const member = callMember(turn, part.toolCallId);
  const view = runs.view(member);
  const line = view?.first === true ? HELD_RUN_LINE.down : 0;
  const own = view?.open === false ? 0 : HELD_CALL_LINE.down + XS_LINE_PX;
  return { children: <HeldToolPart {...part} member={member} />, height: line + own };
}

interface CallProps {
  readonly argsText: string;
  readonly artifact: AgentToolArtifact;
  readonly title: string | undefined;
  readonly toolCallId: string;
}

function QuestionCall({ call, label }: { call: CallProps; label: string }): ReactNode {
  const { argsText, artifact } = call;
  const { view } = artifact;
  const byName = artifact.question?.byName === true;
  const waiting = artifact.question?.waiting === true;
  const form = useMemo(
    () => (!byName || waiting ? callQuestions({ argsText, byName, view }) : undefined),
    [argsText, byName, view, waiting]
  );
  return (
    <ToolFallback
      {...call}
      label={label}
      question={waiting && form !== undefined ? { form, titled: byName } : undefined}
    >
      {form === undefined || waiting ? null : <FormWords form={form} />}
      <ToolFallbackResult output={artifact.output} />
    </ToolFallback>
  );
}

function ExecuteBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const view = artifact.view?.kind === "execute" ? artifact.view : undefined;
  const result = artifact.resultView?.kind === "execute" ? artifact.resultView : undefined;
  return (
    <TerminalBlock
      command={view?.command}
      cwd={view?.cwd}
      done={artifact.status !== "pending" && artifact.status !== "in_progress"}
      exitCode={result?.exitCode}
      output={artifact.output}
    />
  );
}

function EditBody({ artifact }: { artifact: AgentToolArtifact }): ReactNode {
  const diff =
    artifact.resultView?.kind === "edit"
      ? artifact.resultView.diff
      : artifact.view?.kind === "edit"
        ? artifact.view.diff
        : undefined;
  return (
    <>
      {diff?.files.map((file) => (
        <CodeDiff file={file} key={file.path} />
      ))}
      <LeftOut count={diff?.omitted} item={["diff line", "diff lines"]} />
      {diff === undefined || artifact.isError ? (
        <ToolFallbackResult output={artifact.output} />
      ) : null}
    </>
  );
}

export function ToolPart(
  props: Pick<ToolCallMessagePartProps, "argsText" | "artifact" | "toolCallId" | "toolName">
): ReactNode {
  const reads = useContext(AgentReadsContext);
  const turn = useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
  const approvals = artifactOf(props.artifact).approvals;
  return (
    <RunMemberBox member={callMember(turn, props.toolCallId)}>
      <ToolCall {...props} />
      {approvals?.map((approval) => (
        <ToolApproval
          approval={approval}
          key={`${approval.turnId}:${approval.id}`}
          sessionId={reads?.sessionId}
        />
      ))}
    </RunMemberBox>
  );
}

function ToolCall({
  argsText,
  artifact: raw,
  toolCallId,
  toolName,
}: Pick<ToolCallMessagePartProps, "argsText" | "artifact" | "toolCallId" | "toolName">): ReactNode {
  const artifact = artifactOf(raw);
  const call: CallProps = { argsText, artifact, title: callTitle(artifact, toolName), toolCallId };
  const label = callLabel(artifact, toolName);
  const choice = callChoice(artifact);
  switch (choice.kind) {
    case "question":
      return <QuestionCall call={call} label={label} />;
    case "execute":
      return (
        <ToolFallback {...call} label={label}>
          <ExecuteBody artifact={artifact} />
        </ToolFallback>
      );
    case "edit":
      return (
        <ToolFallback {...call} label={label}>
          <EditBody artifact={artifact} />
        </ToolFallback>
      );
    case "plan":
      return <PlanRow argsText={argsText} artifact={artifact} toolCallId={toolCallId} />;
    case "subagent":
      return (
        <SubagentCall
          call={{ argsText, artifact, toolCallId }}
          rows={choice.rows}
          toolName={toolName}
        />
      );
    case "fallback":
      return <ToolFallback {...call} label={label} />;
  }
}
