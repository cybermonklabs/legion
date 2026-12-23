import type { ToolCallMessagePartProps } from "@assistant-ui/react";
import type { AgentStreamToolKind } from "@legion/contracts";
import { type ReactNode, useContext, useMemo } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";
import type { AgentToolArtifact } from "../conversation";
import { callQuestions } from "../native-question";
import { callMember, type RunsStore } from "../thread-runs";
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
import { ToolFallback, ToolFallbackResult } from "./tool-fallback";
import { HELD_RUN_LINE, RunMemberBox } from "./tool-group";

/** What each kind is called in a call's header. */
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

/** What a part that `toThreadMessages` did not make carries: no kind and no status known. */
const NO_ARTIFACT: AgentToolArtifact = Object.freeze({ isError: false, status: "pending" });

/** A call's artifact: `toThreadMessages` writes every call's as an `AgentToolArtifact`. */
function artifactOf(artifact: unknown): AgentToolArtifact {
  return (artifact as AgentToolArtifact | undefined) ?? NO_ARTIFACT;
}

/** What a call's header names it by: its kind's words, or its tool's name where its publisher
 *  sent no kind. */
function callLabel(artifact: AgentToolArtifact, toolName: string): string {
  return artifact.kind === undefined ? toolName : KIND_WORDS[artifact.kind];
}

/** The one line after the label: the call's title, or its tool's name where a publisher that
 *  sent a kind sent no title. */
function callTitle(artifact: AgentToolArtifact, toolName: string): string | undefined {
  return artifact.kind === undefined ? artifact.title : (artifact.title ?? toolName);
}

/** What `ToolCall` draws a call as: the question it puts, its kind's own row, its subagents' rows
 *  (`rows`), or the generic call, which a subagent call with no row to draw is too. */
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

/** The class a held call's line stands in, and the px it takes down the turn besides its line. */
const HELD_CALL_LINE = { className: "my-1", down: 8 } as const;

/** A call in its held form: one muted line, cut to the line, of the words its row shows but its
 *  status, at the indent its row's words stand at, in its run's box where it is a member of
 *  one. */
function HeldToolPart({
  artifact: raw,
  toolCallId,
  toolName,
}: Pick<ToolCallMessagePartProps, "artifact" | "toolCallId" | "toolName">): ReactNode {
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
    <RunMemberBox held member={callMember(toolCallId)}>
      <p className={`${HELD_CALL_LINE.className} ${indent} truncate text-xs ${textMutedOnCanvas}`}>
        {words}
      </p>
    </RunMemberBox>
  );
}

/** A call `part` in its turn's held form (`HeldToolPart`): one line, under its run's line where it
 *  is the first of a run, and none where its run is folded, which hides it until found; by the
 *  thread's `runs` (`useHeldRuns`). */
export function heldCall(
  part: Pick<ToolCallMessagePartProps, "artifact" | "toolCallId" | "toolName">,
  runs: RunsStore
): Held {
  const view = runs.view(callMember(part.toolCallId));
  const line = view?.first === true ? HELD_RUN_LINE.down : 0;
  const own = view?.open === false ? 0 : HELD_CALL_LINE.down + XS_LINE_PX;
  return { height: line + own, node: <HeldToolPart {...part} /> };
}

interface CallProps {
  readonly argsText: string;
  readonly artifact: AgentToolArtifact;
  readonly title: string | undefined;
  readonly toolCallId: string;
}

/** A call that puts a question to the person (`AgentToolArtifact.question`): while it waits, the
 *  form stands under the header; once answered it is the generic call, its form one press away
 *  where it holds one. */
function QuestionCall({ call, label }: { call: CallProps; label: string }): ReactNode {
  const { argsText, artifact } = call;
  const { view } = artifact;
  const byName = artifact.question?.byName === true;
  const waiting = artifact.question?.waiting === true;
  // An older plugin's form is read from its arguments only while it waits, as before kinds.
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

/** What an execute call ran and printed, with its exit code once it ended. */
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

/** An edit's diff, the applied one from its result, else the one its arguments ask for, and what
 *  the tool answered where it applied none or failed. */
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

/**
 * One call, drawn by its kind (`AgentToolArtifact.kind`), never by its tool's name: the terminal
 * for execute, the diff for edit, a to-do row for plan, its subagents' rows for subagent, the
 * question for question, and the generic tool view for every other kind and for a call with
 * none. Its header names the kind and then the call's title, or its tool's name where an older
 * publisher sent no title; a call with no kind is headed by its tool's name. The one name read
 * for what to draw is `ask`, an older Oh My Pi plugin's question, which sends no kind
 * (`AgentToolArtifact.question`). A call that is a member of a run draws in the run's box
 * (`RunMemberBox`).
 */
export function ToolPart(
  props: Pick<ToolCallMessagePartProps, "argsText" | "artifact" | "toolCallId" | "toolName">
): ReactNode {
  return (
    <RunMemberBox member={callMember(props.toolCallId)}>
      <ToolCall {...props} />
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
