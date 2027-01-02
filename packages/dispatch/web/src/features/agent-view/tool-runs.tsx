import {
  type DataMessagePartComponent,
  MessageByIndexProvider,
  MessagePrimitive,
  type ReasoningMessagePartComponent,
  type TextMessagePartComponent,
} from "@assistant-ui/react";
import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";
import { type ComponentType, type ReactNode, useCallback, useContext, useMemo } from "react";

import { type GroupedToolCount, ToolGroup } from "./assistant-ui/tool-group";
import type { ToolFields } from "./conversation";
import { RememberedSubagents } from "./subagent-memory";
import { foldedWords, TOOL_STATUS_LOOKS, type ToolPartProps } from "./tool-parts";
import {
  GONE_PREFIX,
  type LaidPart,
  RUN_PREFIX,
  RUN_WORDS,
  type RunKey,
  type ToolRunView,
  useMessageRuns,
  useRunFocus,
  useRunOpen,
  useRunStore,
} from "./tool-run-store";

const SHOWN_ENDS = ["failed", "incomplete"] as const satisfies readonly AgentStreamToolStatus[];

function runCounts(tools: readonly ToolFields[]): GroupedToolCount[] {
  const counts = SHOWN_ENDS.flatMap((status) => {
    const count = tools.filter((tool) => tool.status === status).length;
    const look = TOOL_STATUS_LOOKS[status];
    return count === 0
      ? []
      : [{ count, word: look.word, ...(look.tone ? { tone: look.tone } : {}) }];
  });
  return counts.length > 0 ? counts : [{ count: 0, word: TOOL_STATUS_LOOKS.completed.word }];
}

function ToolRun({
  children,
  run,
  Tool,
}: {
  children: ReactNode;
  run: ToolRunView;
  Tool: ComponentType<ToolPartProps>;
}): ReactNode {
  const store = useRunStore();
  const ids = useMemo(() => run.members.map((member) => member.id), [run]);
  const open = useRunOpen(ids);
  const group = useRunFocus(ids, open);
  const setOpen = useCallback(
    (next: boolean, found?: Element) => {
      store?.setRunOpen(ids, next);
      const call = found instanceof HTMLElement ? found.dataset.toolCallId : undefined;
      if (call !== undefined) store?.setRowOpen(call, "result", true);
    },
    [ids, store]
  );
  const parts = useMemo(() => ({ tools: { Fallback: Tool } }), [Tool]);
  const subagents = useContext(RememberedSubagents);
  const folded = useMemo(
    () =>
      run.members.map((member) => ({
        id: member.id,
        words: foldedWords(member, member.tool, subagents?.get(member.id)),
      })),
    [run, subagents]
  );
  return (
    <ToolGroup
      counts={runCounts(run.members.map((member) => member.tool))}
      folded={folded}
      kind={run.kind}
      label={RUN_WORDS[run.kind](run.members.length)}
      onOpenChange={setOpen}
      open={open}
      ref={group}
    >
      {children}
      {run.members
        .filter((member) => member.message !== run.message)
        .map((member) => (
          <MessageByIndexProvider index={member.message} key={member.id}>
            <MessagePrimitive.PartByIndex components={parts} index={member.part} />
          </MessageByIndexProvider>
        ))}
    </ToolGroup>
  );
}

export function ToolRunParts({
  components: { data, Reasoning, Text, Tool },
}: {
  components: {
    data: { readonly by_name: Readonly<Record<string, DataMessagePartComponent>> };
    Reasoning: ReasoningMessagePartComponent;
    Text: TextMessagePartComponent;
    Tool: ComponentType<ToolPartProps>;
  };
}): ReactNode {
  const { keys, runs } = useMessageRuns();
  const groupBy = useMemo(
    () =>
      (part: LaidPart): readonly RunKey[] | null =>
        part.type !== "tool-call" || part.toolCallId === undefined
          ? null
          : [keys.get(part.toolCallId) ?? `group-call-${part.toolCallId}`],
    [keys]
  );
  return (
    <MessagePrimitive.GroupedParts groupBy={groupBy} indicator="never">
      {({ children, part }) => {
        switch (part.type) {
          case "text":
            return <Text {...part} />;
          case "reasoning":
            return <Reasoning {...part} />;
          case "tool-call":
            return <Tool {...part} />;
          case "data": {
            const Data = data.by_name[part.name];
            return Data === undefined ? null : <Data {...part} />;
          }
          case "audio":
          case "file":
          case "generative-ui":
          case "image":
          case "indicator":
          case "source":
            return null;
          default: {
            if (!("indices" in part) || part.type.startsWith(GONE_PREFIX)) return null;
            const run = part.type.startsWith(RUN_PREFIX)
              ? runs.get(part.type.slice(RUN_PREFIX.length))
              : undefined;
            return run === undefined ? (
              children
            ) : (
              <ToolRun run={run} Tool={Tool}>
                {children}
              </ToolRun>
            );
          }
        }
      }}
    </MessagePrimitive.GroupedParts>
  );
}
