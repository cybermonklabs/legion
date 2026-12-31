import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

export type Letter = "a" | "b";
export type Rights = "full" | "other" | "narrow";
export type MessageKind =
  | "plain"
  | "long"
  | "put_off"
  | "off_late"
  | "fails"
  | "refused"
  | "broken"
  | "newer"
  | "hidden";

export interface Step {
  readonly at: number;
  readonly do: string;
  readonly role?: Letter;
  readonly messages?: readonly MessageKind[];
  readonly count?: number;
  readonly every?: number;
  readonly for?: number;
  readonly within?: number;
  readonly rights?: Rights;
  readonly by_force?: boolean;
}

export interface Script {
  readonly name: string;
  readonly steps: readonly Step[];
  readonly hit: readonly string[];
  readonly host?: Partial<Record<Letter, string>>;
  readonly slow?: Readonly<Record<string, number>>;
  readonly seen?: readonly string[];
}

export interface Fault {
  readonly name: string;
  readonly on: readonly string[];
  readonly after?: number;
  readonly times?: number;
}

export interface WordsPlay {
  readonly words: number;
  readonly events: number;
  readonly apart: readonly number[];
  readonly calls: number;
}

export interface Words {
  readonly role: Letter;
  readonly starts: readonly Pick<Script, "name" | "steps">[];
  readonly says: readonly Omit<Step, "at">[];
  readonly events: readonly Omit<Step, "at">[];
  readonly faults: readonly string[];
  readonly plays: readonly WordsPlay[];
  readonly every: readonly WordsPlay[];
}

export interface Runs {
  readonly world: {
    readonly roles: Record<Letter, { readonly project: string; readonly role: string }>;
    readonly answer_after: number;
    readonly slow: Record<string, number>;
    readonly arrives_after: Partial<Record<Letter, number>>;
    readonly taken_in_after: Partial<Record<Letter, number>>;
    readonly page_looks_at: number;
    readonly push_again_every: number;
    readonly live_for: number;
    readonly restart_after: number;
    readonly reconnect_after: number;
    readonly refusal: string;
  };
  readonly scripts: readonly Script[];
  readonly faults: readonly Fault[];
  readonly mixed: { readonly runs: number; readonly faults: number };
  readonly quiet_for: number;
  readonly words: Words;
}

export interface FaultAt {
  readonly call: string;
  readonly fault: Fault;
}

export interface Went {
  readonly call: string;
  readonly at: number;
  readonly can: ReadonlySet<string>;
}

export type Stood = ReadonlyMap<string, readonly Went[]>;

export interface Run {
  readonly script: Script;
  readonly faults: readonly FaultAt[];
  readonly stuck?: string;
}

const STEPS_THE_MODEL_LACKS = ["own_name", "claims_wait", "hand_back", "other_ends"];

export function readRuns(): Runs {
  const file = new URL(
    "../../../../contracts/fixtures/envoy-native/role-mail-runs.json",
    import.meta.url
  );
  const all = JSON.parse(readFileSync(file, "utf8")) as Runs;
  const isPlayed = ({ steps }: Script) =>
    !steps.some((step) => STEPS_THE_MODEL_LACKS.includes(step.do));
  const runs = { ...all, scripts: all.scripts.filter(isPlayed) };
  for (const { name, hit } of runs.scripts) {
    for (const call of hit) {
      if (faultsAt(runs, call).length === 0) throw new Error(`no fault is for ${call} of ${name}`);
    }
  }
  for (const name of runs.words.faults) {
    if (!runs.faults.some((fault) => fault.name === name)) throw new Error(`no fault is ${name}`);
  }
  return runs;
}

export function nameOf({ script, faults, stuck }: Run): string {
  if (stuck !== undefined) return `${script.name}/${stuck}, never answered`;
  if (faults.length === 0) return `${script.name}/as it stands`;
  return `${script.name}/${faults.map(({ call, fault }) => `${call}, ${fault.name}`).join(" + ")}`;
}

export function kindOf(call: string): string {
  return call.slice(0, call.lastIndexOf(" "));
}

function faultsAt(runs: Runs, call: string): readonly Fault[] {
  const kind = call.split(" ")[0] ?? "";
  return runs.faults.filter(({ on }) => on.includes(kind));
}

export function asTheyStand(runs: Runs): Run[] {
  return runs.scripts.map((script) => ({ script, faults: [] }));
}

export function singleRuns(runs: Runs, stood: Stood): Run[] {
  return singlesAt(runs, stood, ({ hit }) => hit);
}

export function everyRun(runs: Runs, stood: Stood): Run[] {
  return singlesAt(runs, stood, (_, went) => went.map(({ call }) => call));
}

function singlesAt(
  runs: Runs,
  stood: Stood,
  callsOf: (script: Script, went: readonly Went[]) => readonly string[]
): Run[] {
  return runs.scripts.flatMap((script) => {
    const went = stood.get(script.name) ?? [];
    return callsOf(script, went).flatMap((call) => {
      const from = went.findIndex((at) => at.call === call);
      const later = went.slice(from).filter((at) => kindOf(at.call) === kindOf(call));
      return faultsAt(runs, call)
        .filter(({ name }) => from === -1 || later.some(({ can }) => can.has(name)))
        .map((fault) => ({ script, faults: [{ call, fault }] }));
    });
  });
}

export function stuckRuns(runs: Runs): Run[] {
  return runs.scripts.flatMap((script) => {
    const kinds = new Set(script.hit.map(kindOf));
    return [...kinds]
      .filter((kind) => kind !== "end" && !kind.startsWith("push"))
      .map((stuck) => ({ script, faults: [], stuck }));
  });
}

function sequences<T>(says: readonly T[], events: readonly T[], left: WordsPlay): T[][] {
  const { words, events: more } = left;
  if (words === 0 && more === 0) return [[]];
  const after = (first: readonly T[], rest: WordsPlay) =>
    first.flatMap((step) => sequences(says, events, rest).map((others) => [step, ...others]));
  return [
    ...(words > 0 ? after(says, { ...left, words: words - 1 }) : []),
    ...(more > 0 ? after(events, { ...left, events: more - 1 }) : []),
  ];
}

function wordsScript(
  { role }: Words,
  start: Words["starts"][number],
  sequence: readonly Omit<Step, "at">[],
  apart: number
): Script {
  const begins = (start.steps.at(-1)?.at ?? 0) + 3;
  let present: Rights = "full";
  const said: string[] = [];
  const steps = sequence.map((step, i): Step => {
    const at = begins + i * apart;
    if (step.do === "rights") {
      present = step.rights === present ? "full" : (step.rights ?? "full");
      said.push(`rights ${present}`);
      return { ...step, at, rights: present };
    }
    said.push(step.do.replace("host_", "") + (step.by_force ? " by force" : ""));
    return step.do === "break" ? { ...step, at } : { ...step, at, role };
  });
  return {
    name: `${start.name}: ${said.join(", ")}, ${apart}s apart`,
    steps: [...start.steps, ...steps],
    hit: [],
  };
}

const ASKS_WHO = ["claim", "read", "release"];

export async function wordsRuns(
  runs: Runs,
  one: WordsPlay,
  start: Words["starts"][number],
  callsOf: (script: Script) => Promise<readonly Went[]>
): Promise<Run[]> {
  const { words } = runs;
  const kinds = ASKS_WHO.map((verb) => `${verb} ${words.role}`);
  const all: Run[] = [];
  for (const sequence of sequences(words.says, words.events, one)) {
    for (const apart of one.apart) {
      const script = wordsScript(words, start, sequence, apart);
      const begins = (script.steps[start.steps.length]?.at ?? 0) * 1_000;
      const went = await callsOf(script);
      const first = went
        .filter(({ call, at }) => at >= begins && kinds.includes(kindOf(call)))
        .slice(0, one.calls);
      all.push({ script, faults: [] });
      for (const { call } of first) {
        const due = faultsAt(runs, call).filter(({ name }) => words.faults.includes(name));
        all.push(...due.map((fault) => ({ script, faults: [{ call, fault }] })));
      }
    }
  }
  return all;
}

export function mixedRuns(runs: Runs): Run[] {
  return Array.from({ length: runs.mixed.runs }, (_, run) => {
    const pick = <T>(k: number, list: readonly T[]): T => {
      const sum = createHash("sha256").update(`${run}.${k}`).digest().readUInt32BE(0);
      return list[sum % list.length] as T;
    };
    const script = pick(0, runs.scripts);
    const faults: FaultAt[] = [];
    for (let j = 0; j < runs.mixed.faults; j += 1) {
      const left = script.hit.filter((call) => !faults.some((at) => at.call === call));
      const call = pick(2 * j + 1, left);
      faults.push({ call, fault: pick(2 * j + 2, faultsAt(runs, call)) });
    }
    return { script, faults };
  });
}
