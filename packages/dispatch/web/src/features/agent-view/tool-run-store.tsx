import { useAuiState } from "@assistant-ui/react";
import type { AgentStreamToolKind } from "@legion/contracts/agent-stream-tools";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { focusLost } from "../../components/focus-place";
import type { ToolFields } from "./conversation";
import { readDispatchMarks, turnKey } from "./dispatch-marks";

export const RUN_WORDS: Readonly<Record<AgentStreamToolKind, (count: number) => string>> = {
  edit: (count) => `Made ${count} edits`,
  execute: (count) => `Ran ${count} commands`,
  fetch: (count) => `Fetched ${count} times`,
  other: (count) => `Made ${count} tool calls`,
  plan: (count) => `Updated the to-do list ${count} times`,
  question: (count) => `Asked questions ${count} times`,
  read: (count) => `Read files ${count} times`,
  search: (count) => `Searched ${count} times`,
  subagent: (count) => `Started subagents ${count} times`,
};

export const RUN_PREFIX = "group-run-";

export const GONE_PREFIX = "group-gone-";

export type RunKey = `group-run-${string}` | `group-gone-${string}` | `group-call-${string}`;

type KindedTool = ToolFields & { readonly kind: AgentStreamToolKind };

export interface RunMember {
  readonly id: string;
  readonly message: number;
  readonly part: number;
  readonly title?: string | undefined;
  readonly tool: KindedTool;
  readonly toolName: string;
}

export interface ToolRunView {
  readonly kind: AgentStreamToolKind;
  readonly members: readonly RunMember[];
  readonly message: number;
}

export interface MessageRuns {
  readonly folded: boolean;
  readonly keys: ReadonlyMap<string, RunKey>;
  readonly runs: ReadonlyMap<string, ToolRunView>;
  readonly signature: string;
}

export interface LaidPart {
  readonly text?: string;
  readonly title?: string;
  readonly tool?: ToolFields;
  readonly toolCallId?: string;
  readonly toolName?: string;
  readonly type: string;
}

export interface LaidMessage {
  readonly content: readonly LaidPart[];
  readonly id: string;
  readonly metadata?: { readonly custom?: Readonly<Record<string, unknown>> };
  readonly role: string;
  readonly status?: { readonly type: string };
}

const NO_RUNS: MessageRuns = { folded: false, keys: new Map(), runs: new Map(), signature: "" };

interface FocusMark {
  readonly id: string;
  readonly index: number;
  readonly run: boolean;
  readonly tag: string;
}

function foldableTool(part: LaidPart): KindedTool | undefined {
  const { tool } = part;
  const kind = tool?.kind;
  if (part.type !== "tool-call" || tool === undefined || kind === undefined) return undefined;
  return tool.status === "pending" || tool.status === "in_progress" ? undefined : { ...tool, kind };
}

function drawsNothing(part: LaidPart): boolean {
  return part.type === "text" && (part.text ?? "").trim() === "";
}

function repliesByTool(message: LaidMessage): boolean {
  return (
    message.role === "assistant" &&
    readDispatchMarks(message.metadata?.custom ?? {}).dispatch !== true
  );
}

export function layoutRuns(
  messages: readonly LaidMessage[],
  breaks?: ReadonlyMap<string, unknown>
): Map<string, MessageRuns> {
  const runs: { kind: AgentStreamToolKind; members: RunMember[] }[] = [];
  let current: (typeof runs)[number] | undefined;
  messages.forEach((message, index) => {
    if (
      !repliesByTool(message) ||
      breaks?.has(turnKey(message.metadata?.custom ?? {}, message.id))
    ) {
      current = undefined;
    }
    if (!repliesByTool(message)) return;
    message.content.forEach((part, at) => {
      const tool = foldableTool(part);
      if (tool === undefined || part.toolCallId === undefined) {
        if (!drawsNothing(part)) current = undefined;
        return;
      }
      if (current?.kind !== tool.kind) {
        current = { kind: tool.kind, members: [] };
        runs.push(current);
      }
      current.members.push({
        id: part.toolCallId,
        message: index,
        part: at,
        title: part.title,
        tool,
        toolName: part.toolName ?? "",
      });
    });
  });
  const keys = new Map<number, Map<string, RunKey>>();
  const heads = new Map<number, Map<string, ToolRunView>>();
  for (const { kind, members } of runs) {
    const [first] = members;
    if (first === undefined || members.length < 2) continue;
    const view: ToolRunView = { kind, members, message: first.message };
    heads.set(first.message, (heads.get(first.message) ?? new Map()).set(first.id, view));
    for (const member of members) {
      const key: RunKey =
        member.message === first.message ? `${RUN_PREFIX}${first.id}` : `${GONE_PREFIX}${first.id}`;
      keys.set(member.message, (keys.get(member.message) ?? new Map()).set(member.id, key));
    }
  }
  const laid = new Map<string, MessageRuns>();
  for (const [index, messageKeys] of keys) {
    const message = messages[index];
    if (message === undefined) continue;
    const messageRuns = heads.get(index) ?? new Map<string, ToolRunView>();
    const folded =
      message.status?.type !== "running" &&
      message.content.every((part) =>
        part.toolCallId === undefined
          ? drawsNothing(part)
          : messageKeys.get(part.toolCallId)?.startsWith(GONE_PREFIX) === true
      );
    const signature = JSON.stringify([
      folded,
      [...messageKeys],
      [...messageRuns].map(([head, run]) => [
        head,
        run.kind,
        run.members.map((member) => [
          member.id,
          member.message,
          member.part,
          member.title,
          member.tool.status,
        ]),
      ]),
    ]);
    laid.set(message.id, { folded, keys: messageKeys, runs: messageRuns, signature });
  }
  return laid;
}

type RowPart = "others" | "result";

class ToolRunStore {
  private focus: FocusMark | undefined;
  private layout: ReadonlyMap<string, MessageRuns>;
  private opened: ReadonlySet<string> = new Set();
  private rows: Readonly<Record<RowPart, ReadonlyMap<string, boolean>>> = {
    others: new Map(),
    result: new Map(),
  };
  private readonly listeners = new Set<() => void>();

  constructor(layout: ReadonlyMap<string, MessageRuns>) {
    this.layout = layout;
  }

  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  runsOf(id: string): MessageRuns {
    return this.layout.get(id) ?? NO_RUNS;
  }

  isOpen(id: string): boolean {
    return this.opened.has(id);
  }

  rowOpen(id: string, part: RowPart): boolean | undefined {
    return this.rows[part].get(id);
  }

  setLayout(next: Map<string, MessageRuns>): void {
    let changed = next.size !== this.layout.size;
    for (const [id, runs] of next) {
      const before = this.layout.get(id);
      if (before?.signature === runs.signature) next.set(id, before);
      else changed = true;
    }
    if (!changed) return;
    this.layout = next;
    this.emit();
  }

  setRunOpen(ids: readonly string[], open: boolean): void {
    this.opened = changed(this.opened, ids, open);
    this.emit();
  }

  setRowOpen(id: string, part: RowPart, open: boolean): void {
    this.rows = { ...this.rows, [part]: new Map(this.rows[part]).set(id, open) };
    if (!this.folds(id)) {
      const anyOpen = this.rows.others.get(id) === true || this.rows.result.get(id) === true;
      this.opened = changed(this.opened, [id], anyOpen);
    }
    this.emit();
  }

  folds(id: string): boolean {
    return [...this.layout.values()].some((runs) => runs.keys.has(id));
  }

  keepFocus(id: string, root: Element, run: boolean): void {
    const active = document.activeElement;
    if (active === null || !(run ? active === headerButton(root) : root.contains(active))) return;
    const mark: FocusMark = {
      id,
      index: [...root.getElementsByTagName(active.tagName)].indexOf(active),
      run,
      tag: active.tagName,
    };
    this.focus = mark;
    queueMicrotask(() => {
      if (this.focus === mark) this.focus = undefined;
    });
  }

  takeFocus(wants: (mark: FocusMark) => boolean): FocusMark | undefined {
    const mark = this.focus;
    if (mark === undefined || !wants(mark)) return undefined;
    this.focus = undefined;
    return focusLost() ? mark : undefined;
  }

  private emit(): void {
    for (const listener of this.listeners) listener();
  }
}

function headerButton(root: Element): HTMLButtonElement | null {
  return root.querySelector("button");
}

function changed(set: ReadonlySet<string>, ids: readonly string[], add: boolean): Set<string> {
  const next = new Set(set);
  for (const id of ids) {
    if (add) next.add(id);
    else next.delete(id);
  }
  return next;
}

const RunsContext = createContext<ToolRunStore | null>(null);

const noSubscribe = () => () => {};

export function useRunStore(): ToolRunStore | null {
  return useContext(RunsContext);
}

export function useMessageRuns(): MessageRuns {
  const store = useContext(RunsContext);
  const id = useAuiState((state) => state.message.id);
  return useSyncExternalStore(store?.subscribe ?? noSubscribe, () => store?.runsOf(id) ?? NO_RUNS);
}

export function useRunOpen(ids: readonly string[]): boolean {
  const store = useContext(RunsContext);
  return useSyncExternalStore(
    store?.subscribe ?? noSubscribe,
    () => store !== null && ids.some((id) => store.isOpen(id))
  );
}

export function useToolRowOpen(
  id: string,
  part: RowPart = "result"
): readonly [boolean | undefined, (open: boolean) => void] {
  const store = useContext(RunsContext);
  const [local, setLocal] = useState<boolean>();
  const shared = useSyncExternalStore(store?.subscribe ?? noSubscribe, () =>
    store?.rowOpen(id, part)
  );
  const setShared = useCallback(
    (open: boolean) => store?.setRowOpen(id, part, open),
    [id, part, store]
  );
  return store === null ? [local, setLocal] : [shared, setShared];
}

export function useRowFocus(id: string): RefObject<HTMLDivElement | null> {
  const store = useContext(RunsContext);
  const row = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const root = row.current;
    if (store === null || root === null) return undefined;
    const mark = store.takeFocus((kept) => kept.id === id && !(kept.run && store.folds(id)));
    if (mark !== undefined) {
      const held = mark.run ? null : root.getElementsByTagName(mark.tag).item(mark.index);
      if (held instanceof HTMLElement) held.focus({ preventScroll: true });
      if (focusLost()) headerButton(root)?.focus({ preventScroll: true });
    }
    return () => store.keepFocus(id, root, false);
  }, [id, store]);
  return row;
}

export function useRunFocus(
  ids: readonly string[],
  open: boolean
): RefObject<HTMLDivElement | null> {
  const store = useContext(RunsContext);
  const group = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const root = group.current;
    const [first] = ids;
    if (store === null || root === null || first === undefined) return undefined;
    if (store.takeFocus((kept) => ids.includes(kept.id) && (kept.run || !open)) !== undefined) {
      headerButton(root)?.focus({ preventScroll: true });
    }
    return () => store.keepFocus(first, root, true);
  }, [ids, open, store]);
  return group;
}

export function ToolRunsProvider({
  breaks,
  children,
}: {
  breaks: ReadonlyMap<string, unknown> | undefined;
  children: ReactNode;
}): ReactNode {
  const messages = useAuiState((state) => state.thread.messages) as readonly LaidMessage[];
  const [store] = useState(() => new ToolRunStore(layoutRuns(messages, breaks)));
  useLayoutEffect(() => {
    store.setLayout(layoutRuns(messages, breaks));
  }, [breaks, messages, store]);
  return <RunsContext.Provider value={store}>{children}</RunsContext.Provider>;
}
