import { api, isRefusal, writeRequest } from "../../../api/client";
import { goingBounds } from "../../going/going-store";
import {
  entriesOf,
  forgetGoingDraft,
  keepGoingDraft,
  keptGoingDraft,
  resetGoingDrafts,
} from "../../writes/going-drafts";
import { shape } from "../../writes/tab-storage";
import { type Choices, choicePlan } from "./plan-review";
import type { TurnFacts } from "./plan-turns";
import { type ChangePlan, type ChangeRun, type RunPlace, runGone } from "./run-api";

export interface KeptRun {
  readonly draft?: string;
  readonly earlier?: readonly string[];
  readonly facts?: TurnFacts;
  readonly id: string;
  readonly login: string;
  readonly place?: RunPlace;
  readonly typed: string;
}

const NONE: readonly KeptRun[] = [];

let kept: readonly KeptRun[] = NONE;

const listeners = new Set<() => void>();

function told(next: readonly KeptRun[]): void {
  kept = next;
  for (const listener of listeners) listener();
}

function changed(id: string, change: (run: KeptRun) => KeptRun): void {
  kept = kept.map((run) => (run.id === id ? change(run) : run));
}

export function subscribeKeptRuns(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function keptRuns(): readonly KeptRun[] {
  return kept;
}

export function keptRun(id: string | undefined): KeptRun | undefined {
  return kept.find((run) => run.id === id);
}

export function keepRun(run: KeptRun): void {
  told([run, ...kept.filter((one) => one.id !== run.id)]);
}

let choices: ReadonlyMap<string, Choices> = new Map();

export function keptChoices(id: string | undefined): Choices | undefined {
  return id === undefined ? undefined : choices.get(id);
}

export function keepChoices(id: string, kept: Choices): void {
  if (choices.get(id) === kept) return;
  choices = new Map([...choices, [id, kept]]);
  for (const listener of listeners) listener();
}

const keptChoicesShape = shape.record({
  edits: entriesOf(entriesOf(shape.string)),
  plan: shape.number,
  ticks: entriesOf(shape.boolean),
  values: entriesOf(entriesOf(shape.unknown)),
  version: shape.string,
});

export function keepChoicesAcrossReloads(
  login: string | undefined,
  id: string,
  kept: Choices | undefined
): void {
  const chosen =
    kept !== undefined &&
    [kept.edits, kept.ticks, kept.values].some((one) => Object.keys(one).length > 0);
  keepGoingDraft(
    login,
    `choices:${id}`,
    chosen
      ? {
          edits: kept.edits,
          plan: kept.on.plan,
          ticks: kept.ticks,
          values: kept.values,
          version: kept.on.version,
        }
      : undefined
  );
}

export function choicesKeptAcrossReloads(
  login: string | undefined,
  id: string | undefined,
  plan: ChangePlan | undefined
): Choices | undefined {
  if (id === undefined || plan?.state !== "waiting") return undefined;
  const kept = keptGoingDraft(login, `choices:${id}`);
  if (!keptChoicesShape(kept) || kept.plan !== plan.plan || kept.version !== plan.version) {
    return undefined;
  }
  const { edits, ticks, values } = kept;
  return { edits, notKept: [], on: choicePlan(plan), ticks, values };
}

export function keepDraft(id: string, draft: string): void {
  changed(id, (run) => ({ ...run, draft }));
}

let barDraft: { readonly login: string | undefined; readonly words: string } | undefined;

export function keepBarDraft(login: string | undefined, words: string): void {
  barDraft = words.trim() === "" ? undefined : { login, words };
}

export function takeBarDraft(login: string | undefined): string | undefined {
  if (barDraft === undefined || barDraft.login !== login) return undefined;
  const { words } = barDraft;
  barDraft = undefined;
  return words;
}

export function forgetRun(id: string): void {
  if (kept.some((run) => run.id === id)) told(kept.filter((run) => run.id !== id));
}

const stopsOwed = new Set<string>();

export function stopOwed(id: string): boolean {
  return stopsOwed.has(id);
}

export function owesStop(id: string, owed: boolean): void {
  if (owed) stopsOwed.add(id);
  else stopsOwed.delete(id);
}

const runsGone = new Set<string>();

export function runIsGone(id: string): boolean {
  return runsGone.has(id);
}

export function markGone(id: string): void {
  runsGone.add(id);
  stopsOwed.delete(id);
  forgetGoingDraft(`choices:${id}`);
  if (choices.has(id)) {
    choices = new Map([...choices].filter(([run]) => run !== id));
    for (const listener of listeners) listener();
  }
  forgetRun(id);
}

const endsSeen = new Set<string>();

export function endSeen(id: string | undefined): boolean {
  return id !== undefined && endsSeen.has(id);
}

export function seeEnd(id: string): void {
  if (endsSeen.has(id)) return;
  endsSeen.add(id);
  for (const listener of listeners) listener();
}

const runsReplaced = new Set<string>();

export function runReplaced(id: string): boolean {
  return runsReplaced.has(id);
}

export function markReplaced(id: string): void {
  runsReplaced.add(id);
}

export function resetKeptRun(): void {
  resetGoingDrafts();
  choices = new Map();
  stopsOwed.clear();
  barDraft = undefined;
  runsGone.clear();
  endsSeen.clear();
  runsReplaced.clear();
  told(NONE);
}

export type StopReason = "superseded";

export async function stopChangeRun(
  id: string,
  login: string | undefined,
  reason?: StopReason
): Promise<ChangeRun | undefined> {
  const body =
    reason === undefined ? { state: "stopped" as const } : { reason, state: "stopped" as const };
  const stop = (): Promise<ChangeRun> =>
    api.send(
      writeRequest("put", "/api/v2/going-runs/{id}/state", { id }, body),
      goingBounds(login)
    );
  let ended: ChangeRun;
  try {
    ended = await stop();
  } catch (error) {
    if (runGone(error)) {
      markGone(id);
      return undefined;
    }
    if (isRefusal(error)) {
      owesStop(id, true);
      throw error;
    }
    try {
      ended = await stop();
    } catch (again) {
      if (runGone(again)) {
        markGone(id);
        return undefined;
      }
      owesStop(id, true);
      throw again;
    }
  }
  owesStop(id, false);
  return ended;
}
