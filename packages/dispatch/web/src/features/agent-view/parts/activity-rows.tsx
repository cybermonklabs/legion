import type { AgentStreamPlanChange, AgentStreamToolCallView } from "@legion/contracts";
import { Row } from "@legion/design/compositions";
import { type ReactNode, useContext, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import { dangerText, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import type { AgentToolArtifact, CallChild } from "../conversation";
import { progressWords, SUBAGENT_STATE_WORDS } from "../plan-subagents";
import { AgentReadsContext } from "./agent-reads";
import { KindIcon } from "./kind-icon";
import { LeftOut, leftOutWords } from "./left-out";
import { PLAN_STATUS_WORDS, TOOL_STATUS_WORDS } from "./status-words";
import { SubagentState } from "./subagent-state";
import { ToolFallbackOpened } from "./tool-fallback";
import { keyedByWords } from "./word-keys";

interface CallProps {
  readonly argsText: string;
  readonly artifact: AgentToolArtifact;
  readonly toolCallId: string;
}

/** What one to-do update changed, in the pinned list's status words: "Created 4 tasks" where it
 *  only added entries, else each change in the update's order, an entry it added or removed
 *  said so, and one whose status moved said in its new status. */
export function planChangeWords(
  changes: readonly AgentStreamPlanChange[],
  omitted: number | undefined
): string {
  const more =
    omitted === undefined || omitted === 0
      ? ""
      : ` · ${omitted} more ${omitted === 1 ? "change" : "changes"}`;
  if (changes.length === 0) return `No change${more}`;
  if (changes.every((change) => change.from === undefined && change.to !== undefined)) {
    const count = changes.length + (omitted ?? 0);
    return `Created ${count} ${count === 1 ? "task" : "tasks"}`;
  }
  const said = changes.map(({ content, from, to }) => {
    if (to === undefined) return `"${content}" removed`;
    if (from === undefined) return `"${content}" added`;
    return `"${content}" ${PLAN_STATUS_WORDS[to]}`;
  });
  return `${said.join(" · ")}${more}`;
}

/** What a to-do row says: the update's changes where its publisher sent them; from an older
 *  publisher, which sends none, how far the list stood after it; and while no result has come,
 *  the call's status. */
export function planRowWords(artifact: AgentToolArtifact): string {
  const result = artifact.resultView?.kind === "plan" ? artifact.resultView : undefined;
  if (result?.changes !== undefined) return planChangeWords(result.changes, result.changesOmitted);
  const plan = result?.plan ?? (artifact.view?.kind === "plan" ? artifact.view.plan : undefined);
  return plan === undefined ? TOOL_STATUS_WORDS[artifact.status] : progressWords(plan);
}

/** The element a row of the transcript stands in for its call, found by the call's id as every
 *  call's is, and drawn as a row with no box of its own. */
function CallRowRoot({
  artifact,
  children,
  toolCallId,
}: {
  artifact: AgentToolArtifact;
  children: ReactNode;
  toolCallId: string;
}): ReactNode {
  return (
    <div
      className="my-1 min-w-0"
      data-kind={artifact.kind}
      data-status={artifact.status}
      data-testid="agent-tool-call"
      data-tool-call-id={toolCallId}
    >
      {children}
    </div>
  );
}

/** A call's result folded under a control of its own, `result`: the toggle, and what it opens. */
function useResultFold(call: CallProps): { toggle: ReactNode; opened: ReactNode } {
  const [open, setOpen] = useState(false);
  const id = useId();
  return {
    opened: open ? (
      <ToolFallbackOpened argsText={call.argsText} artifact={call.artifact} id={id} />
    ) : null,
    toggle: (
      <DisclosureToggle
        controls={open ? id : undefined}
        expanded={open}
        label="result"
        onToggle={() => setOpen((shown) => !shown)}
        testId="agent-tool-result-toggle"
      />
    ),
  };
}

/**
 * A to-do update: one row where it happened, "To-do · "Read the notes" done", in the pinned
 * list's words, as Paseo's timeline draws an update. A failed update says so, with what the tool
 * answered under its `result` control.
 */
export function PlanRow(call: CallProps): ReactNode {
  const { artifact, toolCallId } = call;
  const fold = useResultFold(call);
  const words = planRowWords(artifact);
  return (
    <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
      <div
        className={`flex min-h-11 flex-wrap items-center gap-x-2 text-xs ${textSecondaryOnCanvas}`}
        data-testid="agent-plan-row"
      >
        <KindIcon kind="plan" />
        <span className="shrink-0">
          <span className="font-semibold">To-do</span> ·
        </span>{" "}
        {artifact.status === "failed" ? (
          <>
            <span className={`shrink-0 ${dangerText}`}>{TOOL_STATUS_WORDS.failed}</span>{" "}
            {fold.toggle}
          </>
        ) : (
          <TruncatedText className="min-w-0 flex-1" title={words}>
            {words}
          </TruncatedText>
        )}
      </div>
      {fold.opened}
    </CallRowRoot>
  );
}

/** A task a call asked for, while no child of it is known: its words and its kind of agent. */
interface AskedTask {
  readonly title: string;
  readonly agent?: string;
}

/** A subagent's kind of agent and its state as one mark and one word, which its row says under
 *  its title wherever the view shows it, in the transcript and in the pins. */
export function SubagentFacts({ child }: { child: CallChild }): ReactNode {
  return (
    <>
      {child.agent === undefined ? null : (
        <>
          <span className={`max-w-1/3 shrink-0 truncate text-xs ${textMutedOnCanvas}`}>
            {child.agent}
          </span>{" "}
        </>
      )}
      <SubagentState state={child.state} />
    </>
  );
}

/** What a subagent's row says where its runtime records no transcript of it or the view opens
 *  none. */
const NO_TRANSCRIPT = "no transcript recorded";

/** A subagent's row: its title, the link that opens its own page in the view, where its runtime
 *  records a transcript of it and the view opens one (`onOpen`), else its title and a line that
 *  says none is recorded; `children` stand under the title. */
export function SubagentOpener({
  child,
  children,
  onOpen,
}: {
  child: CallChild;
  children: ReactNode;
  onOpen: ((child: CallChild) => void) | undefined;
}): ReactNode {
  const open = child.transcript === undefined ? undefined : onOpen;
  return (
    <Row
      // The page opens in place, over the transcript: the link names the subagent, and its
      // press is taken here rather than followed.
      href={open === undefined ? undefined : `#subagent-${child.id}`}
      onClick={
        open === undefined
          ? undefined
          : (event) => {
              if (!(event.target instanceof Element) || event.target.closest("a") === null) return;
              event.preventDefault();
              open(child);
            }
      }
      title={child.title}
    >
      {/* The spaces keep the row's words apart in its text, which its boxes do not. */} {children}
      {open === undefined ? (
        <>
          {" "}
          <p className={`text-xs ${textMutedOnCanvas}`}>{NO_TRANSCRIPT}</p>
        </>
      ) : null}
    </Row>
  );
}

/** What a subagent's row in the transcript is headed by. */
const SUBAGENT = "Subagent";

/** What the row of a task a call asked for says, while no child of it is known: its kind, its
 *  words and its kind of agent. */
function AskedTaskWords({ task }: { task: AskedTask }): ReactNode {
  return (
    <>
      <KindIcon kind="subagent" />
      <span className="shrink-0 font-semibold">{SUBAGENT}</span>{" "}
      <TruncatedText className="min-w-0 flex-1" title={task.title}>
        {task.title}
      </TruncatedText>{" "}
      {task.agent === undefined ? null : (
        <span className={`max-w-1/3 shrink-0 truncate text-xs ${textMutedOnCanvas}`}>
          {task.agent}
        </span>
      )}
    </>
  );
}

const ROW = `flex min-h-11 min-w-0 flex-1 items-center gap-2 text-left text-sm ${textSecondaryOnCanvas}`;

/** One subagent's row in the transcript: its title opens its own transcript in the view's main
 *  column, and one whose runtime records no transcript says so. `children` stand at the end of
 *  the line under the title. */
function SubagentRow({ child, children }: { child: CallChild; children?: ReactNode }): ReactNode {
  const reads = useContext(AgentReadsContext);
  return (
    <div
      className="min-w-0"
      data-state={child.state}
      data-subagent-id={child.id}
      data-testid="agent-subagent-row"
    >
      <SubagentOpener child={child} onOpen={reads?.openSubagent}>
        <div
          className={`flex min-w-0 flex-wrap items-center gap-x-2 text-sm ${textSecondaryOnCanvas}`}
        >
          <KindIcon kind="subagent" />
          <span className="shrink-0 font-semibold">{SUBAGENT}</span> <SubagentFacts child={child} />
          {children === undefined ? null : <> {children}</>}
        </div>
      </SubagentOpener>
    </div>
  );
}

type SubagentView = Extract<AgentStreamToolCallView, { kind: "subagent" }>;

/** The tasks a subagent call asked for, while it names no child and can still start them: a call
 *  that failed or ended incomplete starts none of them. */
function askedTasks(artifact: AgentToolArtifact): SubagentView | undefined {
  return artifact.children === undefined &&
    artifact.childrenOmitted === undefined &&
    artifact.view?.kind === "subagent" &&
    artifact.status !== "failed" &&
    artifact.status !== "incomplete"
    ? artifact.view
    : undefined;
}

/** The rows a call that starts subagents draws: the children it started, or the tasks it asked
 *  for while no child of it is known (`asked`), each keyed, and how many of them its publisher
 *  left out. */
export interface SubagentRows {
  readonly asked: boolean;
  readonly listed: readonly (readonly [key: string, each: CallChild | AskedTask])[];
  readonly omitted: number;
}

export function subagentRows(artifact: AgentToolArtifact): SubagentRows {
  const asked = askedTasks(artifact);
  return {
    asked: asked !== undefined,
    listed: [
      ...(artifact.children ?? []).map((child): [string, CallChild] => [child.id, child]),
      ...keyedByWords(asked?.tasks ?? [], (task) => task.title),
    ],
    omitted: artifact.childrenOmitted ?? asked?.omitted ?? 0,
  };
}

/** A subagent row's words as its row shows them: its kind, its title and kind of agent, its
 *  state's word, and, where the view opens no page of it (`opens`), the line that says so. */
function subagentRowWords(each: CallChild | AskedTask, opens: boolean): string {
  return [
    SUBAGENT,
    each.title,
    ...(each.agent === undefined ? [] : [each.agent]),
    ...("state" in each ? [SUBAGENT_STATE_WORDS[each.state]] : []),
    ...("id" in each && (each.transcript === undefined || !opens) ? [NO_TRANSCRIPT] : []),
  ].join(" ");
}

/** What one items `SubagentRows` counts are called. */
function rowItem(asked: boolean): readonly [one: string, many: string] {
  return asked ? ["task", "tasks"] : ["subagent", "subagents"];
}

/** A subagent call's `rows` in one line of the words `SubagentCall` draws, but for the call's own
 *  status: one row's own words, else the call's line, each row's words and what its publisher
 *  left out. `opens` is whether the view opens a subagent's own page. */
export function subagentCallWords(
  toolName: string,
  { asked, listed, omitted }: SubagentRows,
  opens: boolean
): string {
  const named = listed.map(([, each]) => subagentRowWords(each, opens));
  if (listed.length === 1 && omitted === 0) return named.join("");
  const count = listed.length + omitted;
  return [
    `${toolName} · ${asked ? "asks for" : "started"} ${count} ${count === 1 ? "subagent" : "subagents"}`,
    ...named,
    ...(omitted === 0 ? [] : [leftOutWords(omitted, rowItem(asked))]),
  ].join(" · ");
}

/**
 * A call that starts subagents, drawn as their rows rather than as a card (`subagentRows`), which
 * a call with none to draw is not (`ToolCall`). A call that started one is that subagent's row,
 * the call's result folded under its own `result` control at the row's end. A call that started
 * several has a row of its own above its children's rows, "task · started 2 subagents", with the
 * result folded under it, so one call's result shows once. While no child of it is known, its
 * rows are the tasks it asked for, with no state, unless it failed or ended incomplete, since
 * none of them will start.
 */
export function SubagentCall({
  call,
  rows: { asked, listed, omitted },
  toolName,
}: {
  call: CallProps;
  rows: SubagentRows;
  toolName: string;
}): ReactNode {
  const { artifact, toolCallId } = call;
  const fold = useResultFold(call);
  const rows = listed.length;
  const row = (after: ReactNode) => (key: string, each: CallChild | AskedTask) =>
    "id" in each ? (
      <SubagentRow child={each} key={key}>
        {after}
      </SubagentRow>
    ) : (
      <div
        className="flex min-w-0 flex-wrap items-center gap-x-2"
        data-testid="agent-subagent-row"
        key={key}
      >
        <div className={ROW}>
          <AskedTaskWords task={each} />
        </div>
        {after === undefined ? null : <> {after}</>}
      </div>
    );
  const [only] = listed;
  if (only !== undefined && rows === 1 && omitted === 0) {
    return (
      <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
        {row(fold.toggle)(...only)}
        {fold.opened}
      </CallRowRoot>
    );
  }
  const count = rows + omitted;
  return (
    <CallRowRoot artifact={artifact} toolCallId={toolCallId}>
      <div
        className={`flex min-h-11 flex-wrap items-center gap-x-2 text-xs ${textSecondaryOnCanvas}`}
        data-testid="agent-subagent-call"
      >
        <KindIcon kind="subagent" />
        <span className="min-w-0">
          <span className="font-semibold">{toolName}</span> · {asked ? "asks for" : "started"}{" "}
          {count} {count === 1 ? "subagent" : "subagents"}
        </span>{" "}
        {artifact.status === "failed" ? (
          <>
            <span className={`shrink-0 ${dangerText}`}>{TOOL_STATUS_WORDS.failed}</span>{" "}
          </>
        ) : null}
        {fold.toggle}
      </div>
      {fold.opened}
      <div className={`flex flex-col ${ROW_WORDS_INDENT}`}>
        {listed.map((entry) => row(undefined)(...entry))}
        <LeftOut count={omitted} item={rowItem(asked)} />
      </div>
    </CallRowRoot>
  );
}

/** Where a row's words stand after its kind's glyph (`KindIcon`'s 16 px and the row's 8 px gap),
 *  and a call box's after its padding as well. */
export const ROW_WORDS_INDENT = "pl-6";
export const CALL_BOX_WORDS_INDENT = `ml-3 ${ROW_WORDS_INDENT}`;
