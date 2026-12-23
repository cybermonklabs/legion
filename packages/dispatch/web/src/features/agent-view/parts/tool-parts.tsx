import type { ToolCallMessagePartProps } from "@assistant-ui/react";
import type { AgentStreamQuestion, AgentStreamToolKind } from "@legion/contracts";
import { type ReactNode, useMemo } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";
import { textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { MODE_LABELS } from "../../conversation/delivery";
import type { AgentToolArtifact } from "../conversation";
import { callQuestions, type QuestionForm } from "../native-question";
import { callMember } from "../thread-runs";
import {
  PlanRow,
  planRowWords,
  SubagentCall,
  subagentCallWords,
  subagentRows,
} from "./activity-rows";
import { CodeDiff } from "./code-diff";
import { LeftOut } from "./left-out";
import { TerminalBlock } from "./terminal-block";
import { ToolFallback, ToolFallbackResult } from "./tool-fallback";
import { RunMemberBox } from "./tool-group";
import { keyedByWords } from "./word-keys";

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

/** What `ToolCall` draws a call as: the question it puts, its kind's own row, or the generic
 *  call, which a subagent call with no row to draw is too. */
type CallChoice = "edit" | "execute" | "fallback" | "plan" | "question" | "subagent";

function callChoice(artifact: AgentToolArtifact): CallChoice {
  if (artifact.question !== undefined) return "question";
  switch (artifact.kind) {
    case "edit":
    case "execute":
    case "plan":
      return artifact.kind;
    case "subagent": {
      const { listed, omitted } = subagentRows(artifact);
      return listed.length + omitted === 0 ? "fallback" : "subagent";
    }
    default:
      return "fallback";
  }
}

/** The class a held call's line stands in (`HeldToolPart`), and the px it takes down the turn
 *  besides its line. */
export const HELD_CALL_LINE = { className: "my-1", down: 8 } as const;

/** A call in its held form: one muted line, cut to the line, of the words its row shows but its
 *  status, at the indent its row's words stand at - a to-do or subagent row's after its kind's
 *  glyph, a call box's inside its border too - in its run's box where it is a member of one. */
export function HeldToolPart({
  artifact: raw,
  toolCallId,
  toolName,
}: Pick<ToolCallMessagePartProps, "artifact" | "toolCallId" | "toolName">): ReactNode {
  const artifact = artifactOf(raw);
  const choice = callChoice(artifact);
  const label = callLabel(artifact, toolName);
  const title = callTitle(artifact, toolName);
  const words =
    choice === "plan"
      ? `${label} · ${planRowWords(artifact)}`
      : choice === "subagent"
        ? subagentCallWords(toolName, artifact)
        : title === undefined || title === ""
          ? label
          : `${label} · ${title}`;
  const indent = choice === "plan" || choice === "subagent" ? "pl-6" : "pl-9";
  return (
    <RunMemberBox member={callMember(toolCallId)}>
      <p className={`${HELD_CALL_LINE.className} ${indent} truncate text-xs ${textMutedOnCanvas}`}>
        {words}
      </p>
    </RunMemberBox>
  );
}

function QuestionWords({ question }: { question: AgentStreamQuestion }): ReactNode {
  return (
    <>
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question.question}</p>
      {question.choices.length === 0 ? null : (
        <ul className="list-disc pl-6">
          {keyedByWords(question.choices, (choice) => choice).map(([key, choice]) => (
            <li key={key}>{choice}</li>
          ))}
        </ul>
      )}
      <LeftOut count={question.omitted} item={["choice", "choices"]} />
    </>
  );
}

/** A form's questions, in its order, and how many more its publisher left out. */
function FormWords({ form }: { form: QuestionForm }): ReactNode {
  return (
    <>
      {keyedByWords(form.questions, (question) => question.question).map(([key, question]) => (
        <QuestionWords key={key} question={question} />
      ))}
      <LeftOut count={form.omitted} item={["question", "questions"]} />
    </>
  );
}

/** A question that waits for the person in the session's own terminal, and how to answer it
 *  from here. `titled` where the call's header does not already say it is a question. */
function QuestionNotice({ form, titled }: { form: QuestionForm; titled: boolean }): ReactNode {
  return (
    <div className="space-y-2 pt-2 pb-1" data-testid="agent-native-question">
      {titled ? <p className="text-xs font-semibold">Question from the agent</p> : null}
      <FormWords form={form} />
      <p className={`text-xs ${textSecondaryOnCanvas}`}>
        Reply in the message box with Delivery mode set to <strong>{MODE_LABELS.steer}</strong>. If
        this question stays here after your message is sent, the form is still open, and the agent
        reads your message only once the form is answered or closed where the session runs.
      </p>
    </div>
  );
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
      body={
        <>
          {form === undefined || waiting ? null : <FormWords form={form} />}
          <ToolFallbackResult output={artifact.output} />
        </>
      }
      label={label}
      notice={waiting && form !== undefined ? <QuestionNotice form={form} titled={byName} /> : null}
    />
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
  switch (callChoice(artifact)) {
    case "question":
      return <QuestionCall call={call} label={label} />;
    case "execute":
      return <ToolFallback {...call} body={<ExecuteBody artifact={artifact} />} label={label} />;
    case "edit":
      return <ToolFallback {...call} body={<EditBody artifact={artifact} />} label={label} />;
    case "plan":
      return <PlanRow argsText={argsText} artifact={artifact} toolCallId={toolCallId} />;
    case "subagent":
      return <SubagentCall call={{ argsText, artifact, toolCallId }} toolName={toolName} />;
    case "fallback":
      return <ToolFallback {...call} label={label} />;
  }
}
