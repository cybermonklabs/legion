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
}

export interface FaultAt {
  readonly call: string;
  readonly fault: Fault;
}

/** One call that went out, with the names of the faults that find something to do there. */
export interface Went {
  readonly call: string;
  readonly can: ReadonlySet<string>;
}

/** What went out in each script as it stands, by the script's name. */
export type Stood = ReadonlyMap<string, readonly Went[]>;

export interface Run {
  readonly script: Script;
  readonly faults: readonly FaultAt[];
  readonly stuck?: string;
}

export function readRuns(): Runs {
  const file = new URL(
    "../../../../contracts/fixtures/envoy-native/role-mail-runs.json",
    import.meta.url
  );
  const runs = JSON.parse(readFileSync(file, "utf8")) as Runs;
  for (const { name, hit } of runs.scripts) {
    for (const call of hit) {
      if (faultsAt(runs, call).length === 0) throw new Error(`no fault is for ${call} of ${name}`);
    }
  }
  return runs;
}

export function nameOf({ script, faults, stuck }: Run): string {
  if (stuck !== undefined) return `${script.name}/${stuck}, never answered`;
  if (faults.length === 0) return `${script.name}/as it stands`;
  return `${script.name}/${faults.map(({ call, fault }) => `${call}, ${fault.name}`).join(" + ")}`;
}

/** A call without its number. */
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

/** Each fault at each call in `hit`, where it finds something to do there or at a later call of that
 * kind and role. */
export function singleRuns(runs: Runs, stood: Stood): Run[] {
  return singlesAt(runs, stood, ({ hit }) => hit);
}

/** `singleRuns` for every call that went out, in place of `hit`. */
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
