import { newSendKey } from "../../../lib/send-key";
import type { RunLevel } from "../../going/run-states";
import { pageStorage, readEntry, removeEntry, shape } from "../../writes/tab-storage";
import { resumesOnItsOwn } from "../../writes/write-storage";
import type { RunPlace } from "../plan-card/run-api";
import type { KeptRun } from "../plan-card/run-store";
import type { BarAsk, RunLine } from "../plan-card/usePlanBar";
import type { ApprovalMode } from "../RunControls";

export type PanelWidth = "side" | "wide";

export interface PanelAsk {
  readonly again?: boolean;
  readonly continues?: string | undefined;
  readonly earlier?: readonly string[];
  readonly key: string;
  readonly kind: "ask";
  readonly level: RunLevel;
  readonly line: RunLine | undefined;
  readonly mode: ApprovalMode | undefined;
  readonly place: RunPlace;
  readonly stop?: boolean;
  readonly words: string;
}

export interface PanelKept {
  readonly key: string;
  readonly kind: "run";
  readonly run: KeptRun;
}

export type PanelTakeOver = PanelAsk | PanelKept;

export interface PanelState {
  readonly draft?: string | undefined;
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
  ask: shape.optional(
    shape.record({
      again: shape.optional(shape.boolean),
      at: shape.optional(shape.number),
      continues: shape.optional(shape.string),
      earlier: shape.optional(shape.array(shape.string)),
      key: shape.string,
      level: shape.oneOf("deep", "fast", "standard"),
      line: shape.optional(shape.oneOf("ask", "do")),
      login: shape.string,
      mode: shape.optional(shape.oneOf("ask", "auto_review")),
      place: placeShape,
      stop: shape.optional(shape.boolean),
      words: shape.string,
    })
  ),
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

type StoredAsk = Omit<PanelAsk, "kind"> & { readonly at: number; readonly login: string };

let state: PanelState = CLOSED;

let shows: PanelRun | undefined;

let asking: StoredAsk | undefined;

let signedIn: string | undefined;

let resumed = false;

const listeners = new Set<() => void>();

function stored(next: PanelState): void {
  const storage = pageStorage();
  if (!next.open) {
    removeEntry(storage, STORED);
    return;
  }
  try {
    storage?.setItem(STORED, JSON.stringify({ ask: asking, run: shows, width: next.width }));
  } catch {}
}

function told(next: PanelState): void {
  state = next;
  stored(next);
  for (const listener of listeners) listener();
}

export function panelShows(run: PanelRun | undefined): void {
  const moved = run?.id !== shows?.id || run?.earlier.join("\n") !== shows?.earlier.join("\n");
  if (run !== undefined) asking = undefined;
  shows = run;
  if (state.open) stored(state);
  if (moved) for (const listener of listeners) listener();
}

export function panelRun(): PanelRun | undefined {
  return state.open ? shows : undefined;
}

export function panelAskEnded(key: string): void {
  if (asking?.key !== key) return;
  asking = undefined;
  if (state.open) stored(state);
}

export function keepPanelAsk(ask: BarAsk): void {
  if (signedIn === undefined) return;
  const at = asking?.key === ask.key ? asking.at : Date.now();
  asking = { ...ask, at, login: signedIn };
  if (state.open) stored(state);
}

export function panelAskStopped(key: string): void {
  if (asking?.key !== key || asking.stop === true) return;
  asking = { ...asking, stop: true };
  if (state.open) stored(state);
}

export function resumePanel(login: string): void {
  signedIn = login;
  if (resumed) return;
  resumed = true;
  const storage = pageStorage();
  const kept = storage === undefined ? undefined : readEntry(storage, STORED);
  if (!storedShape(kept)) return;
  const owner = kept.run?.login ?? kept.ask?.login;
  if (owner !== undefined && owner !== login) {
    removeEntry(storage, STORED);
    return;
  }
  const run = kept.run;
  const ask = run === undefined || kept.ask?.continues === run.id ? kept.ask : undefined;
  const pressed = ask?.at;
  const fresh =
    ask !== undefined && pressed !== undefined && resumesOnItsOwn(pressed)
      ? { ...ask, at: pressed }
      : undefined;
  shows = run;
  asking = fresh;
  told({
    draft: fresh === undefined && run === undefined ? ask?.words : undefined,
    generation: state.generation + 1,
    open: true,
    taking:
      fresh !== undefined
        ? {
            again: fresh.again,
            continues: fresh.continues,
            earlier: fresh.earlier,
            key: fresh.key,
            kind: "ask",
            level: fresh.level,
            line: fresh.line,
            mode: fresh.mode,
            place: fresh.place,
            stop: fresh.stop,
            words: fresh.words,
          }
        : run === undefined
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
  const key = newSendKey();
  asking =
    signedIn === undefined
      ? undefined
      : { at: Date.now(), key, level, line, login: signedIn, mode, place, words };
  told({
    ...state,
    draft: undefined,
    open: true,
    taking: { key, kind: "ask", level, line, mode, place, words },
  });
}

export function keepAtSide(run: KeptRun): void {
  shows =
    run.place === undefined
      ? undefined
      : { earlier: run.earlier ?? [], id: run.id, login: run.login, place: run.place };
  asking = undefined;
  told({ ...state, draft: undefined, open: true, taking: { key: newSendKey(), kind: "run", run } });
}

export function newConversation(): void {
  shows = undefined;
  asking = undefined;
  told({
    ...state,
    draft: undefined,
    generation: state.generation + 1,
    open: true,
    taking: undefined,
  });
}

export function closePanel(): void {
  shows = undefined;
  asking = undefined;
  told({ ...state, draft: undefined, open: false, taking: undefined });
}

export function widenPanel(): void {
  told({ ...state, width: "wide" });
}

export function dockPanel(): void {
  told({ ...state, width: "side" });
}

export function resetPanel(): void {
  shows = undefined;
  asking = undefined;
  signedIn = undefined;
  resumed = false;
  told(CLOSED);
}
