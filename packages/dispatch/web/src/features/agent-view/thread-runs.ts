import type {
  AgentStreamSubagentState,
  AgentStreamToolCallView,
  AgentStreamToolStatus,
} from "@legion/contracts";

import { AGENT_EVENT_PART, type AgentEventData, type AgentToolArtifact } from "./conversation";
import { type KeyedMessage, messageKey } from "./dispatch-marks";
import { TOOL_STATUS_WORDS } from "./parts/status-words";
import { SUBAGENT_STATE_WORDS } from "./plan-subagents";

/** The kinds whose consecutive calls fold into one run. A to-do update is one line already, and
 *  a question waiting for the person stays in view on its own. */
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

/** What a run holds, by kind: a call by its id, a notice by its turn's key. */
export type RunMember = `call:${string}` | `turn:${string}`;

/** The member the call `toolCallId` is. */
export function callMember(toolCallId: string): RunMember {
  return `call:${toolCallId}`;
}

/** The member the notice of the turn `key` is. */
export function turnMember(key: string): RunMember {
  return `turn:${key}`;
}

/** One run: consecutive calls of one kind, across the turns that hold them, and after a run of
 *  subagent calls each runtime notice that follows at once and names a child of the run. */
export interface Run {
  readonly kind: RunKind;
  readonly members: readonly RunMember[];
  /** Each member's element id, in `members`' order: what the run's line names as the boxes it
   *  opens and folds. */
  readonly boxIds: readonly string[];
  readonly calls: number;
  /** The statuses of its calls, in their order. */
  readonly statuses: readonly AgentStreamToolStatus[];
  /** The states of the children its subagent calls started, as their rows draw them. */
  readonly childStates: readonly AgentStreamSubagentState[];
  /** How many subagents its calls started. */
  readonly started: number;
  /** The sender line of each notice it holds, in its order. */
  readonly notices: readonly string[];
}

/** Where a member stands: its run, and its place in it. */
export interface RunPlace {
  readonly run: Run;
  readonly index: number;
}

/**
 * The runs of a thread, and each turn whose parts are all later members of a run, by the run's
 * first member, which draws with no gap and no heading of its own above them, so a folded run is
 * one line and an open one one block. No turn is merged, moved or dropped: each keeps its own
 * element and its key.
 */
export interface ThreadRuns {
  readonly members: ReadonlyMap<RunMember, RunPlace>;
  readonly continued: ReadonlyMap<string, RunMember>;
  /** The call that started each child, by the child's id: the first call that lists it. */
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
  /** The turns whose every part is a later member of this run. */
  readonly continued: string[];
  calls: number;
  started: number;
}

type Part = Exclude<KeyedMessage["content"], string>[number];

type SubagentView = Extract<AgentStreamToolCallView, { kind: "subagent" }>;

/** The tasks a subagent call asked for, while it names no child and can still start them: a call
 *  that failed or ended incomplete starts none of them. */
export function askedTasks(artifact: AgentToolArtifact): SubagentView | undefined {
  return artifact.children === undefined &&
    artifact.childrenOmitted === undefined &&
    artifact.view?.kind === "subagent" &&
    artifact.status !== "failed" &&
    artifact.status !== "incomplete"
    ? artifact.view
    : undefined;
}

/** How many subagents a call started: the children it names and those it left out. A call that
 *  asks for tasks names no child until one starts, and one that waits on, messages or resumes a
 *  subagent names none it started. */
function startedBy(artifact: AgentToolArtifact): number {
  return (artifact.children?.length ?? 0) + (artifact.childrenOmitted ?? 0);
}

/** The run a call can join. A call about subagents that starts none, such as a wait for them,
 *  joins none, since its run's line counts the subagents started. */
function runKind(artifact: AgentToolArtifact): RunKind | undefined {
  if (artifact.question !== undefined) return undefined;
  const kind = RUN_KINDS.find((each) => each === artifact.kind);
  return kind === "subagent" && startedBy(artifact) === 0 ? undefined : kind;
}

/** The notice a turn draws, where it is a runtime notice: its `agent-event` part's data. */
function noticeOf(parts: readonly Part[]): AgentEventData | undefined {
  for (const part of parts) {
    if (part.type === "data" && part.name === AGENT_EVENT_PART) {
      const data = part.data as AgentEventData;
      return data.kind === "notice" ? data : undefined;
    }
  }
  return undefined;
}

/**
 * The runs of `messages`, the thread in the order it draws. A run is two or more consecutive
 * calls of one of `RUN_KINDS` with nothing a reader sees between them, in one turn or in several;
 * a turn of any other kind, a part of any other kind, or a missing-turns line before a turn
 * (`breaks`, by turn key) ends it. A runtime notice that follows a subagent call of the run at
 * once joins it, in its order, where the publisher names a child of the run among its subagents
 * (`AgentEventData.subagentIds`); one that names none ends it. `boxPrefix` starts each member's
 * element id.
 */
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
      // A text part with no words draws nothing a reader sees between two calls.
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

/** What a run did, past tense, counted. */
const RUN_WORDS: Readonly<Record<RunKind, (count: number) => string>> = {
  edit: (count) => `Made ${count} edits`,
  execute: (count) => `Ran ${count} commands`,
  fetch: (count) => `Fetched ${count} pages`,
  other: (count) => `Called ${count} tools`,
  read: (count) => `Read ${count} files`,
  search: (count) => `Ran ${count} searches`,
  subagent: (count) => `Started ${count} subagents`,
};

/** The line a run folds under: what it did, counted, and the notices it holds with what sent
 *  them ("Started 2 subagents · 1 notice from Oh My Pi background result"). */
export function runLabel(run: Run): string {
  const did = RUN_WORDS[run.kind](run.kind === "subagent" ? run.started : run.calls);
  if (run.notices.length === 0) return did;
  // A sender line ends in a colon before the notice's words; the line names the sender alone.
  const senders = [...new Set(run.notices.map((source) => source.trim().replace(/:$/u, "")))].join(
    ", "
  );
  const count = run.notices.length;
  return `${did} · ${count} ${count === 1 ? "notice" : "notices"} from ${senders}`;
}

/** The order a run's statuses are counted in. */
const STATUS_ORDER: readonly AgentStreamToolStatus[] = [
  "failed",
  "in_progress",
  "pending",
  "incomplete",
  "completed",
];

/** The order a subagent run's children's states are counted in: those at work first. */
const STATE_ORDER: readonly AgentStreamSubagentState[] = [
  "failed",
  "running",
  "pending",
  "incomplete",
  "completed",
];

/** How a run's calls stand, in words: how many in each status, or, for a run of subagent calls,
 *  how many of their children in each state, since such a call's own status says only that it
 *  handed the work on. */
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

/** What a member draws: whether it opens its run with the run's line, whether its run is open,
 *  its box's id, and on the first member the line's words, its counts and the boxes it controls. */
export interface MemberView {
  readonly first: boolean;
  readonly open: boolean;
  readonly boxId: string;
  readonly label: string;
  readonly counts: string;
  readonly controls: string;
  readonly toggle: () => void;
}

/** What every member of a run reads alike: its line's words and counts, and the boxes the line
 *  controls. One object for each run however many members read it, kept across frames while the
 *  run reads the same, so a member compares it by identity. */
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

/**
 * The runs a thread draws and which of them a person opened, read by each member through
 * `useSyncExternalStore` so a new snapshot draws again only the members whose run changed. The
 * open state is a set of opened members, not of runs: a run is open while any member is in it, so
 * a call that joins an open run, or an earlier page that adds members before it, finds it open,
 * and the view never folds a run by itself. Each way that reaches a member opens its run
 * (`open`). A run's shape and open state are worked out once for all its members, so a frame
 * costs time linear in the members drawn.
 */
export class RunsStore {
  #runs: ThreadRuns = NO_RUNS;
  readonly #opened = new Set<RunMember>();
  readonly #listeners = new Set<() => void>();
  /** The turn the reader's place was on as the thread mounted, until the thread holds it. */
  #placeTurn: string | undefined;
  /** The child whose starting call's run opens once the thread holds that call. */
  #starting: string | undefined;
  readonly #shapes = new WeakMap<Run, RunShape>();
  #openRuns = new WeakMap<Run, boolean>();
  /** The shape each run had last, by its first member, so a frame that draws it alike keeps it. */
  readonly #lastShapes = new Map<RunMember, RunShape>();
  readonly #views = new Map<RunMember, HeldView>();

  /** `placeTurn` is the turn the reader's place is on as the thread mounts, which the view
   *  scrolls back to: the run that turn carries on opens once the thread holds it. */
  constructor(placeTurn?: string) {
    this.#placeTurn = placeTurn;
  }

  /** Takes the runs a render computed from `messages`, which its members read in that render. */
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

  /** Tells every member the runs changed, after the commit that took them. */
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

  /** Opens the run `member` stands in, or, where it stands in none yet, the run it joins. */
  open(member: RunMember): void {
    if (this.#add(member)) this.publish();
  }

  /** Opens the run of the call that started the child `childId` (`ThreadRuns.starters`), at once
   *  or once the thread holds that call. */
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

  /** The member's view, the same object while nothing it draws changed. */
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

  /** Whether the turn `key` holds only later members of a run. */
  continued(key: string): boolean {
    return this.#runs.continued.has(key);
  }
}
