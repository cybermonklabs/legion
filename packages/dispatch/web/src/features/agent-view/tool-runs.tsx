import {
  MessagePrimitive,
  type ReasoningMessagePartComponent,
  type TextMessagePartComponent,
  useAuiState,
} from "@assistant-ui/react";
import type {
  AgentStreamToolKind,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { type ComponentType, type ReactNode, useState } from "react";

import { type GroupedToolCount, ToolGroup } from "./assistant-ui/tool-group";
import type { ToolFields } from "./conversation";
import { TOOL_STATUS_LOOKS, type ToolPartProps } from "./tool-parts";

const RUN_WORDS: Readonly<Partial<Record<AgentStreamToolKind, (count: number) => string>>> = {
  edit: (count) => `Made ${count} edits`,
  execute: (count) => `Ran ${count} commands`,
  fetch: (count) => `Fetched ${count} times`,
  other: (count) => `Made ${count} tool calls`,
  plan: (count) => `Updated the to-do list ${count} times`,
  read: (count) => `Read files ${count} times`,
  search: (count) => `Searched ${count} times`,
};

const RUN_PREFIX = "group-run-";

const SHOWN_ENDS = ["failed", "incomplete"] as const satisfies readonly AgentStreamToolStatus[];

type KindedTool = ToolFields & { readonly kind: AgentStreamToolKind };

type RunKey = `group-run-${AgentStreamToolKind}` | `group-call-${string}`;

interface RunnablePart {
  readonly type: string;
  readonly toolCallId?: string;
  readonly tool?: ToolFields;
}

function finishedTool(part: RunnablePart): KindedTool | undefined {
  const { tool } = part;
  const kind = tool?.kind;
  if (part.type !== "tool-call" || tool === undefined || kind === undefined) return undefined;
  if (RUN_WORDS[kind] === undefined) return undefined;
  return tool.status === "pending" || tool.status === "in_progress" ? undefined : { ...tool, kind };
}

function runKey(part: RunnablePart): readonly RunKey[] | null {
  if (part.type !== "tool-call" || part.toolCallId === undefined) return null;
  const tool = finishedTool(part);
  return [tool === undefined ? `group-call-${part.toolCallId}` : `${RUN_PREFIX}${tool.kind}`];
}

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
  indices,
  kind,
  opened,
  setOpened,
}: {
  children: ReactNode;
  indices: readonly number[];
  kind: AgentStreamToolKind | undefined;
  opened: ReadonlySet<string>;
  setOpened: (update: (opened: ReadonlySet<string>) => ReadonlySet<string>) => void;
}): ReactNode {
  const parts = useAuiState((state) => state.message.parts) as readonly RunnablePart[];
  const calls = indices.flatMap((index) => {
    const part = parts[index];
    const tool = part === undefined ? undefined : finishedTool(part);
    return part?.toolCallId === undefined || tool === undefined
      ? []
      : [{ id: part.toolCallId, tool }];
  });
  const words = kind === undefined ? undefined : RUN_WORDS[kind];
  if (kind === undefined || words === undefined || calls.length < 2) return children;
  const open = calls.some((call) => opened.has(call.id));
  return (
    <ToolGroup
      counts={runCounts(calls.map((call) => call.tool))}
      kind={kind}
      label={words(calls.length)}
      onOpenChange={(next) =>
        setOpened((shown) => {
          const changed = new Set(shown);
          for (const call of calls) {
            if (next) changed.add(call.id);
            else changed.delete(call.id);
          }
          return changed;
        })
      }
      open={open}
    >
      {children}
    </ToolGroup>
  );
}

export function ToolRunParts({
  components: { Reasoning, Text, Tool },
}: {
  components: {
    Reasoning: ReasoningMessagePartComponent;
    Text: TextMessagePartComponent;
    Tool: ComponentType<ToolPartProps>;
  };
}): ReactNode {
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => new Set());
  return (
    <MessagePrimitive.GroupedParts groupBy={runKey} indicator="never">
      {({ children, part }) => {
        switch (part.type) {
          case "text":
            return <Text {...part} />;
          case "reasoning":
            return <Reasoning {...part} />;
          case "tool-call":
            return <Tool {...part} />;
          default:
            return "indices" in part ? (
              <ToolRun
                indices={part.indices}
                kind={
                  part.type.startsWith(RUN_PREFIX)
                    ? (part.type.slice(RUN_PREFIX.length) as AgentStreamToolKind)
                    : undefined
                }
                opened={opened}
                setOpened={setOpened}
              >
                {children}
              </ToolRun>
            ) : null;
        }
      }}
    </MessagePrimitive.GroupedParts>
  );
}
