import type {
  AgentStreamSubagent,
  AgentStreamSubagentsFrame,
  AgentStreamToolResult,
} from "@legion/contracts";
import { readAgentStreamToolResultView } from "@legion/contracts/agent-stream-tools";
import { createContext } from "react";

interface RememberedSubagent {
  readonly seq: number;
  readonly subagent: AgentStreamSubagent;
}

export interface CallSubagents {
  readonly children: ReadonlyMap<string, RememberedSubagent>;
  readonly named: number;
}

export type SubagentMemory = ReadonlyMap<string, CallSubagents>;

const UNLOADED_CALLS_MAX = 256;

export const RememberedSubagents = createContext<SubagentMemory | undefined>(undefined);

function sameLine(left: AgentStreamSubagent, right: AgentStreamSubagent): boolean {
  return (
    left.state === right.state &&
    left.title === right.title &&
    left.agent === right.agent &&
    left.transcriptCursor === right.transcriptCursor
  );
}

function listedByCall(
  list: AgentStreamSubagentsFrame | undefined
): ReadonlyMap<string, readonly AgentStreamSubagent[]> {
  const byCall = new Map<string, AgentStreamSubagent[]>();
  for (const subagent of list?.subagents ?? []) {
    if (subagent.toolCallId === undefined) continue;
    const listed = byCall.get(subagent.toolCallId);
    if (listed === undefined) byCall.set(subagent.toolCallId, [subagent]);
    else listed.push(subagent);
  }
  return byCall;
}

function withEntries(
  held: CallSubagents | undefined,
  entries: readonly RememberedSubagent[],
  named = 0
): CallSubagents {
  const children = new Map(held?.children);
  for (const entry of entries) children.set(entry.subagent.id, entry);
  return { children, named: Math.max(held?.named ?? 0, named) };
}

export function rememberResults(
  memory: SubagentMemory | undefined,
  list: AgentStreamSubagentsFrame | undefined,
  read: Iterable<readonly [toolCallId: string, call: CallSubagents | undefined]>
): SubagentMemory | undefined {
  const listed = listedByCall(list);
  const listSeq = list?.seq ?? 0;
  let next: Map<string, CallSubagents> | undefined;
  for (const [toolCallId, call] of read) {
    if (call === undefined) continue;
    const held = (next ?? memory)?.get(toolCallId);
    const stays = new Set(listed.get(toolCallId)?.map(({ id }) => id));
    const newer = [...call.children].flatMap(([id, entry]) => {
      const last = held?.children.get(id);
      const lastNamed = Math.max(last?.seq ?? 0, stays.has(id) ? listSeq : 0);
      return last !== undefined && entry.seq <= lastNamed ? [] : [entry];
    });
    if (newer.length === 0 && call.named <= (held?.named ?? 0)) continue;
    next ??= new Map(memory);
    next.set(toolCallId, withEntries(held, newer, call.named));
  }
  return next ?? memory;
}

export function resultSubagents(result: AgentStreamToolResult): CallSubagents | undefined {
  if (result.view?.kind !== "subagent") return undefined;
  const view = readAgentStreamToolResultView(result.view);
  if (view?.kind !== "subagent") return undefined;
  return withEntries(
    undefined,
    view.children.map(({ seq, ...subagent }) => ({ seq, subagent })),
    view.children.length + (view.omitted ?? 0)
  );
}

export function withoutSubagents(result: AgentStreamToolResult): AgentStreamToolResult {
  if (result.view?.kind !== "subagent") return result;
  const { view: _remembered, ...rest } = result;
  return rest;
}

export function rememberList(
  memory: SubagentMemory | undefined,
  previous: AgentStreamSubagentsFrame | undefined,
  list: AgentStreamSubagentsFrame,
  isLoaded: (toolCallId: string) => boolean
): SubagentMemory | undefined {
  const listed = listedByCall(list);
  const next = new Map(memory);
  let changed = false;
  const keepLast = (toolCallId: string, entries: readonly RememberedSubagent[]) => {
    const call = withEntries(next.get(toolCallId), entries);
    next.delete(toolCallId);
    next.set(toolCallId, call);
    changed = true;
  };
  for (const [toolCallId, subagents] of listed) {
    const held = next.get(toolCallId)?.children;
    const entries = subagents.flatMap((subagent) => {
      const last = held?.get(subagent.id);
      const said = last !== undefined && sameLine(last.subagent, subagent);
      return said ? [] : [{ seq: list.seq, subagent }];
    });
    if (entries.length > 0) keepLast(toolCallId, entries);
  }
  const leftAt = previous?.seq ?? 0;
  for (const [toolCallId, subagents] of listedByCall(previous)) {
    const held = next.get(toolCallId)?.children;
    const stays = new Set(listed.get(toolCallId)?.map(({ id }) => id));
    const entries = subagents.flatMap(({ id }) => {
      const last = held?.get(id);
      return last === undefined || stays.has(id) || last.seq >= leftAt
        ? []
        : [{ ...last, seq: leftAt }];
    });
    const left = held !== undefined && !listed.has(toolCallId);
    if (left || entries.length > 0) keepLast(toolCallId, entries);
  }
  const unloaded = [...next.keys()].filter((id) => !listed.has(id) && !isLoaded(id));
  for (const toolCallId of unloaded.slice(0, Math.max(0, unloaded.length - UNLOADED_CALLS_MAX))) {
    changed = next.delete(toolCallId);
  }
  return changed ? next : memory;
}

export function rememberedAfter(
  memory: SubagentMemory | undefined,
  list: AgentStreamSubagentsFrame | undefined,
  boundary: number,
  hasResult: (toolCallId: string) => boolean
): SubagentMemory | undefined {
  const listed = listedByCall(list);
  const next = new Map<string, CallSubagents>();
  for (const [toolCallId, { children, named }] of memory ?? []) {
    const stays = new Set(listed.get(toolCallId)?.map(({ id }) => id));
    const kept = [...children].filter(
      ([id, { seq }]) => (stays.has(id) ? (list?.seq ?? 0) : seq) > boundary
    );
    if (kept.length === 0) continue;
    next.set(toolCallId, {
      children: new Map(kept),
      named: hasResult(toolCallId) ? named : 0,
    });
  }
  return next.size === 0 ? undefined : next;
}
