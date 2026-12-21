import type { AgentStreamSubagentState, AgentStreamToolStatus } from "@legion/contracts";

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
  /** How many subagents its calls started, or asked for where no child is known yet. */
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
 * The runs of a thread, and each turn whose parts are all later members of a run, which draws with
 * no gap and no heading of its own above them, so a folded run is one line and an open one one
 * block. No turn is merged, moved or dropped: each keeps its own element and its key.
 */
export interface ThreadRuns {
  readonly members: ReadonlyMap<RunMember, RunPlace>;
  readonly continued: ReadonlySet<string>;
}

export const NO_RUNS: ThreadRuns = { continued: new Set(), members: new Map() };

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

/** How many subagents a call started, or asked for while none is known. */
function startedBy(artifact: AgentToolArtifact): number {
  const known = (artifact.children?.length ?? 0) + (artifact.childrenOmitted ?? 0);
  if (known > 0) return known;
  return artifact.view?.kind === "subagent" ? artifact.view.tasks.length : 0;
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
  const continued = new Set<string>();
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
    for (const key of run.continued) continued.add(key);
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
        run.members.push(`turn:${key}`);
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
      run.members.push(`call:${part.toolCallId ?? ""}`);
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
  return { continued, members };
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

/**
 * The runs a thread draws and which of them a person opened, read by each member through
 * `useSyncExternalStore` so a new snapshot draws again only the members whose run changed. The
 * open state is a set of opened members, not of runs: a run is open while any member is in it, so
 * a call that joins an open run, or an earlier page that adds members before it, finds it open,
 * and the view never folds a run by itself.
 */
export class RunsStore {
  #runs: ThreadRuns = NO_RUNS;
  readonly #opened = new Set<RunMember>();
  readonly #listeners = new Set<() => void>();
  readonly #views = new Map<RunMember, { readonly sign: string; readonly view: MemberView }>();

  /** Takes the runs a render computed, which its members read in that render. */
  take(runs: ThreadRuns): void {
    this.#runs = runs;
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

  #open(run: Run): boolean {
    return run.members.some((member) => this.#opened.has(member));
  }

  #toggle(run: Run): void {
    if (this.#open(run)) {
      for (const member of run.members) this.#opened.delete(member);
    } else {
      for (const member of run.members) this.#opened.add(member);
    }
    this.publish();
  }

  /** The member's view, the same object while nothing it draws changed. */
  view(member: RunMember): MemberView | undefined {
    const place = this.#runs.members.get(member);
    if (place === undefined) return undefined;
    const { index, run } = place;
    const first = index === 0;
    const open = this.#open(run);
    const boxId = run.boxIds[index] ?? "";
    const label = first ? runLabel(run) : "";
    const counts = first ? runSummary(run) : "";
    const controls = first ? run.boxIds.join(" ") : "";
    const sign = [first, open, boxId, label, counts, controls, run.members.join(" ")].join("\n");
    const held = this.#views.get(member);
    if (held?.sign === sign) return held.view;
    const view: MemberView = {
      boxId,
      controls,
      counts,
      first,
      label,
      open,
      toggle: () => this.#toggle(run),
    };
    this.#views.set(member, { sign, view });
    return view;
  }

  /** Whether the turn `key` holds only later members of a run. */
  continued(key: string): boolean {
    return this.#runs.continued.has(key);
  }
}
