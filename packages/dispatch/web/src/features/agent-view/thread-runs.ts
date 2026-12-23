import type { AgentStreamSubagentState, AgentStreamToolStatus } from "@legion/contracts";

import { AGENT_EVENT_PART, type AgentEventData, type AgentToolArtifact } from "./conversation";
import { type KeyedMessage, messageKey } from "./dispatch-marks";
import { TOOL_STATUS_WORDS } from "./parts/status-words";
import { SUBAGENT_STATE_WORDS } from "./plan-subagents";

export const RUN_KINDS = [
  "read",
  "edit",
  "search",
  "execute",
  "fetch",
  "other",
  "subagent",
] as const;

export type RunKind = (typeof RUN_KINDS)[number];

export type RunMember = `call:${string}` | `turn:${string}`;

export function callMember(toolCallId: string): RunMember {
  return `call:${toolCallId}`;
}

export function turnMember(key: string): RunMember {
  return `turn:${key}`;
}

export interface Run {
  readonly kind: RunKind;
  readonly members: readonly RunMember[];
  readonly boxIds: readonly string[];
  readonly calls: number;
  readonly statuses: readonly AgentStreamToolStatus[];
  readonly childStates: readonly AgentStreamSubagentState[];
  readonly started: number;
  readonly notices: readonly string[];
}

export interface RunPlace {
  readonly run: Run;
  readonly index: number;
}

export interface ThreadRuns {
  readonly members: ReadonlyMap<RunMember, RunPlace>;
  readonly continued: ReadonlyMap<string, RunMember>;
  readonly starters: ReadonlyMap<string, RunMember>;
}

export const NO_RUNS: ThreadRuns = {
  continued: new Map(),
  members: new Map(),
  starters: new Map(),
};

interface OpenRun {
  readonly kind: RunKind;
  readonly members: RunMember[];
  readonly statuses: AgentStreamToolStatus[];
  readonly childStates: AgentStreamSubagentState[];
  readonly childIds: Set<string>;
  readonly notices: string[];
  readonly continued: string[];
  calls: number;
  started: number;
}

type Part = Exclude<KeyedMessage["content"], string>[number];

function startedBy(artifact: AgentToolArtifact): number {
  return (artifact.children?.length ?? 0) + (artifact.childrenOmitted ?? 0);
}

function runKind(artifact: AgentToolArtifact): RunKind | undefined {
  if (artifact.question !== undefined) return undefined;
  const kind = RUN_KINDS.find((each) => each === artifact.kind);
  return kind === "subagent" && startedBy(artifact) === 0 ? undefined : kind;
}

function noticeOf(parts: readonly Part[]): AgentEventData | undefined {
  for (const part of parts) {
    if (part.type === "data" && part.name === AGENT_EVENT_PART) {
      const data = part.data as AgentEventData;
      return data.kind === "notice" ? data : undefined;
    }
  }
  return undefined;
}

export function threadRuns(
  messages: readonly KeyedMessage[],
  breaks: ReadonlySet<string> = new Set(),
  boxPrefix = "run"
): ThreadRuns {
  const members = new Map<RunMember, RunPlace>();
  const continued = new Map<string, RunMember>();
  const starters = new Map<string, RunMember>();
  // Written as a widened null: `close` resets it from inside a closure, which narrowing never sees.
  let current = null as OpenRun | null;
  let boxes = 0;
  const close = () => {
    const run = current;
    current = null;
    if (run === null || run.calls < 2) return;
    const boxIds = run.members.map(() => `${boxPrefix}-${boxes++}`);
    const done: Run = {
      boxIds,
      calls: run.calls,
      childStates: run.childStates,
      kind: run.kind,
      members: run.members,
      notices: run.notices,
      started: run.started,
      statuses: run.statuses,
    };
    run.members.forEach((member, index) => {
      members.set(member, { index, run: done });
    });
    const [first] = run.members;
    if (first !== undefined) for (const key of run.continued) continued.set(key, first);
  };
  for (const message of messages) {
    const key = messageKey(message);
    if (breaks.has(key)) close();
    const parts = typeof message.content === "string" ? [] : message.content;
    if (message.role === "user") {
      const notice = noticeOf(parts);
      const run: OpenRun | null = current;
      if (
        notice !== undefined &&
        run !== null &&
        run.kind === "subagent" &&
        notice.subagentIds?.some((id) => run.childIds.has(id)) === true
      ) {
        run.members.push(turnMember(key));
        run.notices.push(notice.source);
        run.continued.push(key);
      } else {
        close();
      }
      continue;
    }
    if (message.role !== "assistant") {
      close();
      continue;
    }
    let later = 0;
    let shown = 0;
    for (const part of parts) {
      if (part.type === "text" && part.text.trim() === "") continue;
      shown += 1;
      if (part.type !== "tool-call") {
        close();
        continue;
      }
      const artifact = (part.artifact ?? {}) as AgentToolArtifact;
      for (const child of artifact.children ?? []) {
        if (!starters.has(child.id)) starters.set(child.id, callMember(part.toolCallId ?? ""));
      }
      const kind = runKind(artifact);
      if (kind === undefined) {
        close();
        continue;
      }
      if (current?.kind === kind) {
        later += 1;
      } else {
        close();
        current = {
          calls: 0,
          childIds: new Set(),
          childStates: [],
          continued: [],
          kind,
          members: [],
          notices: [],
          started: 0,
          statuses: [],
        };
      }
      const run: OpenRun = current;
      run.members.push(callMember(part.toolCallId ?? ""));
      run.calls += 1;
      run.statuses.push(artifact.status);
      if (kind === "subagent") {
        run.started += startedBy(artifact);
        for (const child of artifact.children ?? []) {
          run.childIds.add(child.id);
          run.childStates.push(child.state);
        }
      }
    }
    const run: OpenRun | null = current;
    if (run !== null && shown > 0 && later === shown) run.continued.push(key);
  }
  close();
  return { continued, members, starters };
}

const RUN_WORDS: Readonly<Record<RunKind, (count: number) => string>> = {
  edit: (count) => `Made ${count} edits`,
  execute: (count) => `Ran ${count} commands`,
  fetch: (count) => `Fetched ${count} pages`,
  other: (count) => `Called ${count} tools`,
  read: (count) => `Read ${count} files`,
  search: (count) => `Ran ${count} searches`,
  subagent: (count) => `Started ${count} subagents`,
};

export function runLabel(run: Run): string {
  const did = RUN_WORDS[run.kind](run.kind === "subagent" ? run.started : run.calls);
  if (run.notices.length === 0) return did;
  const senders = [...new Set(run.notices.map((source) => source.trim().replace(/:$/u, "")))].join(
    ", "
  );
  const count = run.notices.length;
  return `${did} · ${count} ${count === 1 ? "notice" : "notices"} from ${senders}`;
}

const STATUS_ORDER: readonly AgentStreamToolStatus[] = [
  "failed",
  "in_progress",
  "pending",
  "incomplete",
  "completed",
];

const STATE_ORDER: readonly AgentStreamSubagentState[] = [
  "failed",
  "running",
  "pending",
  "incomplete",
  "completed",
];

export function runSummary(run: Run): string {
  const counted = <T extends string>(
    order: readonly T[],
    values: readonly T[],
    words: Readonly<Record<T, string>>
  ) =>
    order
      .flatMap((value) => {
        const count = values.filter((each) => each === value).length;
        return count === 0 ? [] : [`${count} ${words[value]}`];
      })
      .join(" · ");
  return run.kind === "subagent" && run.childStates.length > 0
    ? counted(STATE_ORDER, run.childStates, SUBAGENT_STATE_WORDS)
    : counted(STATUS_ORDER, run.statuses, TOOL_STATUS_WORDS);
}

export interface MemberView {
  readonly first: boolean;
  readonly open: boolean;
  readonly boxId: string;
  readonly label: string;
  readonly counts: string;
  readonly controls: string;
  readonly toggle: () => void;
}

interface RunShape {
  readonly label: string;
  readonly counts: string;
  readonly controls: string;
}

interface HeldView {
  readonly index: number;
  readonly open: boolean;
  readonly shape: RunShape;
  readonly view: MemberView;
}

export class RunsStore {
  #runs: ThreadRuns = NO_RUNS;
  readonly #opened = new Set<RunMember>();
  readonly #listeners = new Set<() => void>();
  #placeTurn: string | undefined;
  #starting: string | undefined;
  readonly #shapes = new WeakMap<Run, RunShape>();
  #openRuns = new WeakMap<Run, boolean>();
  readonly #lastShapes = new Map<RunMember, RunShape>();
  readonly #views = new Map<RunMember, HeldView>();

  constructor(placeTurn?: string) {
    this.#placeTurn = placeTurn;
  }

  take(runs: ThreadRuns, messages: readonly KeyedMessage[]): void {
    if (runs !== this.#runs) {
      this.#runs = runs;
      for (const member of this.#lastShapes.keys()) {
        if (runs.members.get(member)?.index !== 0) this.#lastShapes.delete(member);
      }
      for (const member of this.#views.keys()) {
        if (!runs.members.has(member)) this.#views.delete(member);
      }
    }
    const starter = this.#starting === undefined ? undefined : runs.starters.get(this.#starting);
    if (starter !== undefined) {
      this.#starting = undefined;
      this.#add(starter);
    }
    const turn = this.#placeTurn;
    if (turn === undefined) return;
    const member = runs.continued.get(turn);
    if (member !== undefined) {
      this.#placeTurn = undefined;
      this.#add(member);
    } else if (messages.some((message) => messageKey(message) === turn)) {
      this.#placeTurn = undefined;
    }
  }

  publish(): void {
    for (const listener of this.#listeners) listener();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  #add(member: RunMember): boolean {
    if (this.#opened.has(member)) return false;
    this.#opened.add(member);
    this.#openRuns = new WeakMap();
    return true;
  }

  open(member: RunMember): void {
    if (this.#add(member)) this.publish();
  }

  openStarter(childId: string): void {
    const starter = this.#runs.starters.get(childId);
    this.#starting = starter === undefined ? childId : undefined;
    if (starter !== undefined) this.open(starter);
  }

  #isOpen(run: Run): boolean {
    let open = this.#openRuns.get(run);
    if (open === undefined) {
      open = run.members.some((member) => this.#opened.has(member));
      this.#openRuns.set(run, open);
    }
    return open;
  }

  #toggle(member: RunMember): void {
    const run = this.#runs.members.get(member)?.run;
    if (run === undefined) return;
    const open = this.#isOpen(run);
    for (const each of run.members) {
      if (open) this.#opened.delete(each);
      else this.#opened.add(each);
    }
    this.#openRuns = new WeakMap();
    this.publish();
  }

  #shapeOf(run: Run): RunShape {
    const held = this.#shapes.get(run);
    if (held !== undefined) return held;
    const label = runLabel(run);
    const counts = runSummary(run);
    const controls = run.boxIds.join(" ");
    const [first] = run.members;
    const last = first === undefined ? undefined : this.#lastShapes.get(first);
    const shape =
      last?.label === label && last.counts === counts && last.controls === controls
        ? last
        : { controls, counts, label };
    if (first !== undefined) this.#lastShapes.set(first, shape);
    this.#shapes.set(run, shape);
    return shape;
  }

  view(member: RunMember): MemberView | undefined {
    const place = this.#runs.members.get(member);
    if (place === undefined) return undefined;
    const { index, run } = place;
    const shape = this.#shapeOf(run);
    const open = this.#isOpen(run);
    const held = this.#views.get(member);
    if (held?.shape === shape && held.open === open && held.index === index) return held.view;
    const first = index === 0;
    const view: MemberView = {
      boxId: run.boxIds[index] ?? "",
      controls: first ? shape.controls : "",
      counts: first ? shape.counts : "",
      first,
      label: first ? shape.label : "",
      open,
      toggle: () => this.#toggle(member),
    };
    this.#views.set(member, { index, open, shape, view });
    return view;
  }

  continued(key: string): boolean {
    return this.#runs.continued.has(key);
  }
}
