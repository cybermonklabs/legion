import { newSendKey } from "../../../lib/send-key";
import type { RunLevel } from "../../going/run-states";
import { pageStorage, readEntry, removeEntry, shape } from "../../writes/tab-storage";
import type { RunPlace } from "../plan-card/run-api";
import type { KeptRun } from "../plan-card/run-store";
import type { RunLine } from "../plan-card/usePlanBar";
import type { ApprovalMode } from "../RunControls";

export type PanelWidth = "side" | "wide";

export interface PanelAsk {
  readonly key: string;
  readonly kind: "ask";
  readonly level: RunLevel;
  readonly line: RunLine;
  readonly mode: ApprovalMode | undefined;
  readonly place: RunPlace;
  readonly words: string;
}

export interface PanelKept {
  readonly key: string;
  readonly kind: "run";
  readonly run: KeptRun;
}

export type PanelTakeOver = PanelAsk | PanelKept;

export interface PanelState {
  readonly generation: number;
  readonly open: boolean;
  readonly taking: PanelTakeOver | undefined;
  readonly width: PanelWidth;
}

export interface PanelRun {
  readonly earlier: readonly string[];
  readonly id: string;
  readonly login: string;
  readonly place: RunPlace;
}

const CLOSED: PanelState = { generation: 0, open: false, taking: undefined, width: "side" };

const STORED = "dispatch.going-panel";

const placeShape = shape.record({
  context: shape.record({
    block: shape.string,
    blocks: shape.array(shape.string),
    issue: shape.string,
    issues: shape.array(shape.string),
    path: shape.string,
    project: shape.string,
    selection: shape.string,
    session: shape.string,
  }),
  scope: shape.optional(shape.record({ lead: shape.string, name: shape.string })),
});

const storedShape = shape.record({
  run: shape.optional(
    shape.record({
      earlier: shape.array(shape.string),
      id: shape.string,
      login: shape.string,
      place: placeShape,
    })
  ),
  width: shape.oneOf("side", "wide"),
});

let state: PanelState = CLOSED;

let shows: PanelRun | undefined;

let resumed = false;

const listeners = new Set<() => void>();

function stored(next: PanelState): void {
  const storage = pageStorage();
  if (!next.open) {
    removeEntry(storage, STORED);
    return;
  }
  try {
    storage?.setItem(STORED, JSON.stringify({ run: shows, width: next.width }));
  } catch {}
}

function told(next: PanelState): void {
  state = next;
  stored(next);
  for (const listener of listeners) listener();
}

export function panelShows(run: PanelRun | undefined): void {
  const moved = run?.id !== shows?.id || run?.earlier.join("\n") !== shows?.earlier.join("\n");
  shows = run;
  if (state.open) stored(state);
  if (moved) for (const listener of listeners) listener();
}

export function panelRun(): PanelRun | undefined {
  return state.open ? shows : undefined;
}

export function resumePanel(login: string): void {
  if (resumed) return;
  resumed = true;
  const storage = pageStorage();
  const kept = storage === undefined ? undefined : readEntry(storage, STORED);
  if (!storedShape(kept)) return;
  if (kept.run !== undefined && kept.run.login !== login) {
    removeEntry(storage, STORED);
    return;
  }
  const run = kept.run;
  shows = run;
  told({
    generation: state.generation + 1,
    open: true,
    taking:
      run === undefined
        ? undefined
        : { key: newSendKey(), kind: "run", run: { ...run, draft: "", typed: "" } },
    width: kept.width,
  });
}

export function subscribePanel(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function panelState(): PanelState {
  return state;
}

export function panelOpen(): boolean {
  return state.open;
}

export function askInPanel({
  level = "standard",
  line,
  mode,
  place,
  words,
}: {
  readonly level?: RunLevel | undefined;
  readonly line: RunLine;
  readonly mode: ApprovalMode | undefined;
  readonly place: RunPlace;
  readonly words: string;
}): void {
  shows = undefined;
  told({
    ...state,
    open: true,
    taking: { key: newSendKey(), kind: "ask", level, line, mode, place, words },
  });
}

export function keepAtSide(run: KeptRun): void {
  shows =
    run.place === undefined
      ? undefined
      : { earlier: run.earlier ?? [], id: run.id, login: run.login, place: run.place };
  told({ ...state, open: true, taking: { key: newSendKey(), kind: "run", run } });
}

export function newConversation(): void {
  shows = undefined;
  told({ ...state, generation: state.generation + 1, open: true, taking: undefined });
}

export function closePanel(): void {
  shows = undefined;
  told({ ...state, open: false, taking: undefined });
}

export function widenPanel(): void {
  told({ ...state, width: "wide" });
}

export function dockPanel(): void {
  told({ ...state, width: "side" });
}

export function resetPanel(): void {
  shows = undefined;
  resumed = false;
  told(CLOSED);
}
