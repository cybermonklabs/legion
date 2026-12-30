import { newSendKey } from "../../../lib/send-key";
import type { RunContext } from "../plan-card/run-api";
import type { KeptRun } from "../plan-card/run-store";
import type { RunLine } from "../plan-card/usePlanBar";

export type PanelWidth = "side" | "wide";

export interface PanelAsk {
  readonly context: RunContext;
  readonly key: string;
  readonly kind: "ask";
  readonly line: RunLine;
  readonly pressedAt?: number;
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

const CLOSED: PanelState = { generation: 0, open: false, taking: undefined, width: "side" };

let state: PanelState = CLOSED;

const listeners = new Set<() => void>();

function told(next: PanelState): void {
  state = next;
  for (const listener of listeners) listener();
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
  context,
  line,
  pressedAt,
  words,
}: {
  readonly context: RunContext;
  readonly line: RunLine;
  readonly pressedAt?: number;
  readonly words: string;
}): void {
  told({
    ...state,
    open: true,
    taking: { context, key: newSendKey(), kind: "ask", line, pressedAt, words },
  });
}

export function keepAtSide(run: KeptRun): void {
  told({ ...state, open: true, taking: { key: newSendKey(), kind: "run", run } });
}

export function newConversation(): void {
  told({ ...state, generation: state.generation + 1, open: true, taking: undefined });
}

export function closePanel(): void {
  told({ ...state, open: false, taking: undefined });
}

export function widenPanel(): void {
  told({ ...state, width: "wide" });
}

export function dockPanel(): void {
  told({ ...state, width: "side" });
}

export function resetPanel(): void {
  told(CLOSED);
}
