import type { SessionCallRefusal, SessionList } from "@legion/contracts/envoy-native";
import { hexId } from "./hex-id";
import { scatteredFrom } from "./random";
import {
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  list,
  type Rig,
  reconnect,
  saveAll,
  withOptions,
} from "./session-bench";

const TOPICS = ["T", "U", "V"];
const LISTS_MAX = 60;
const UNTIL_MS = 100_000;

export interface Line {
  readonly kind: "stored" | "changed" | "no_list" | "ended" | "list_too_large" | "unavailable";
  readonly log?: string;
  readonly seq?: number;
  /** How much higher the list's number is with each call. */
  readonly step?: number;
  /** The removals that the list names: always the same ones, or by what the call named in `saved`. */
  readonly off?: readonly string[] | "all but the named" | "all but the first named" | "the named";
  readonly topics?: readonly string[];
}

export interface Service {
  readonly first?: readonly Line[];
  readonly inTurn: readonly Line[];
}

export interface Timing {
  readonly answerMs: number;
  readonly saveMs: number;
  /** After how many answers a new connection comes. */
  readonly breaksAfter?: number;
  /** The logs, in turn, of the live copies that come: one with each list that goes out, and one of each log
   * after each answer. */
  readonly copiesOf?: readonly string[];
}

export interface Beginning {
  readonly begin?: "a start with a saved list";
  readonly change?: "follow" | "unfollow";
  readonly beats: readonly { readonly log: string; readonly seq: number; readonly off: string[] }[];
}

const takenOff = (topics: readonly string[]): SessionList["taken_off"] =>
  new Map(topics.length === 0 ? [] : [["no_right", [...topics]]]);

function removals(line: Line, saved: readonly string[]): readonly string[] {
  if (line.off === "all but the named") return TOPICS.filter((topic) => !saved.includes(topic));
  if (line.off === "all but the first named") return TOPICS.filter((topic) => topic !== saved[0]);
  return line.off === "the named" ? saved : (line.off ?? []);
}

function wordOf(
  line: Line,
  saved: readonly string[],
  nth: number
): { readonly result: unknown } | { readonly refusal: SessionCallRefusal } {
  const { kind, log: log_id = "l1", seq = 1, step = 0, topics = [] } = line;
  if (kind === "list_too_large" || kind === "unavailable") return { refusal: { code: kind } };
  if (kind === "ended") return { result: { status: kind } };
  if (kind === "no_list") return { result: { status: kind, last_write: null } };
  const number = seq + step * nth;
  const named = {
    ...list,
    log_id,
    list_seq: BigInt(number),
    write: hexId("list", number),
    list_id: `list-${number}`,
    topics,
    taken_off: takenOff(removals(line, saved)),
  };
  if (kind === "changed") return { result: { status: kind, context_id: "c", list: named } };
  return { result: { status: kind, list: named, added: [], refused: [] } };
}

function hostWord(rig: Rig): void {
  if (rig.state.whole === undefined) return;
  const words = [{ id: "a", topic: "A", kind: "follow", wasFollowed: true }] as const;
  rig.event({ kind: "whole", words }).run();
}

function begun({ begin, change, beats }: Beginning): Rig {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["A"] };
  const rig =
    begin === undefined
      ? idle()
      : withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  saveAll(rig);
  if (change !== undefined)
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: change }] }).run();
  for (const { log: log_id, seq, off } of beats) {
    const at = { log_id, list_seq: BigInt(seq), list_write: hexId("list", seq) };
    beat(rig, { ...known(), ...at, taken_off: takenOff(off) });
    saveAll(rig);
    hostWord(rig);
    saveAll(rig);
  }
  return rig;
}

/** @internal How many lists go one after the other: `atOnce` before the first pause, and `each` with a list that a pause has held. */
export function listRuns(
  beginning: Beginning,
  { first = [], inTurn }: Service,
  { answerMs, saveMs, breaksAfter, copiesOf = [] }: Timing
): {
  readonly atOnce: number;
  readonly each: readonly number[];
  readonly times: readonly number[];
} {
  const rig = begun(beginning);
  const due: { readonly at: number; readonly goes: () => void }[] = [];
  const planned = new Set<string>();
  const runs = [0];
  const times: number[] = [];
  let answers = 0;
  let copies = 0;
  const copyComes = (): void => {
    const log_id = copiesOf[copies % copiesOf.length];
    if (log_id !== undefined) comes(rig, copy(++copies, { log_id }));
  };
  const plan = (key: string, wait: number, goes: () => void): void => {
    if (planned.has(key)) return;
    planned.add(key);
    due.push({ at: rig.now + wait, goes });
    due.sort((one, other) => one.at - other.at);
  };
  const look = (isPaused: boolean): void => {
    for (const { call, request } of rig.calls("list")) {
      const isOpen = rig.state.attempts.some((attempt) => attempt.call === call);
      if (!isOpen || planned.has(`list ${call}`)) continue;
      if (request.verb !== "list" || "end" in request.request) continue;
      const { saved } = request.request;
      times.push(rig.now / 1_000);
      if (isPaused) runs.push(1);
      else runs.push((runs.pop() ?? 0) + 1);
      plan(`list ${call}`, answerMs, () => {
        const nth = answers++;
        const line = first[nth] ?? inTurn[(nth - first.length) % inTurn.length];
        if (line === undefined) throw new Error("the service has no answer");
        answerTo(rig, { call }, wordOf(line, saved, nth));
        for (const _ of copiesOf) copyComes();
      });
      copyComes();
    }
    const { saving, whole } = rig.state;
    if (saving !== undefined)
      plan(`save ${saving.id}`, saveMs, () => rig.event({ kind: "saved", id: saving.id }).run());
    else if (whole !== undefined) plan(`whole ${rig.acts.length}`, saveMs, () => hostWord(rig));
  };
  look(false);
  while (times.length < LISTS_MAX) {
    const [next] = due;
    const at = Math.min(next?.at ?? Infinity, rig.at ?? Infinity);
    if (at > UNTIL_MS) break;
    const isAnswer = next !== undefined && next.at <= at;
    rig.now = Math.max(rig.now, at);
    if (isAnswer) {
      due.shift();
      next.goes();
      look(false);
    } else {
      rig.run();
      look(true);
    }
    if (breaksAfter !== undefined && answers >= breaksAfter && !planned.has("break")) {
      planned.add("break");
      reconnect(rig);
      look(true);
    }
  }
  const [atOnce = 0, ...each] = runs;
  return { atOnce, each, times };
}

const KINDS: readonly Line["kind"][] = [
  "stored",
  "stored",
  "stored",
  "changed",
  "changed",
  "no_list",
  "ended",
  "list_too_large",
  "unavailable",
];

export function randomService(seed: number): {
  readonly beginning: Beginning;
  readonly service: Service;
} {
  const next = scatteredFrom(seed);
  const pick = <T>(from: readonly [T, ...T[]] | readonly T[]): T =>
    from[Math.floor(next() * from.length)] as T;
  const some = (from: readonly string[]): string[] => from.filter(() => next() < 0.5);
  const lineOf = (): Line => ({
    kind: pick(KINDS),
    log: pick(["l1", "l1", "l1", "l2"]),
    seq: pick([1, 2, 3, 9]),
    step: pick([0, 0, 1]),
    off: pick([some(TOPICS), "all but the named", "all but the first named", "the named"] as const),
    topics: some(["A", "X"]),
  });
  const several = (count: number) => Array.from({ length: count }, lineOf);
  const beats = Array.from({ length: 1 + Math.floor(next() * 2) }, () => ({
    log: pick(["l1", "l1", "l2"]),
    seq: pick([1, 2, 3, 9]),
    off: pick([TOPICS, ["T", "U"], ["T"], ["U", "V"]]),
  }));
  return {
    beginning: {
      ...(next() < 0.2 ? { begin: "a start with a saved list" } : {}),
      ...(next() < 0.3 ? { change: next() < 0.7 ? "follow" : "unfollow" } : {}),
      beats,
    },
    service: {
      first: several(Math.floor(next() * 3)),
      inTurn: several(1 + Math.floor(next() * 3)),
    },
  };
}

/** @internal The most lists within four seconds: every pause is longer. */
export const densest = (times: readonly number[]): number =>
  Math.max(...times.map((from) => times.filter((at) => at >= from && at < from + 4).length));
