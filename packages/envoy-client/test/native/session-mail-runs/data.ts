import { readFileSync } from "node:fs";

export type RightsName = "full" | "narrow";
export type StoreName = "mailboxes" | "log" | "records" | "lists";

export interface RunTopic {
  readonly topic: string;
  readonly project?: string;
  readonly leaves_out?: readonly string[];
  readonly refused?: string;
  readonly instead?: string;
  readonly later?: boolean;
  readonly size?: number;
}

export interface RunWorld {
  readonly answer_after: number;
  readonly serve_after?: number;
  readonly live_after: number;
  readonly late: number;
  readonly live_late: number;
  readonly twice_after: number;
  readonly save_after: number;
  readonly save_waits: number;
  readonly unavailable: number;
  readonly reconnect_after: number;
  readonly restart_after: number;
  readonly list_read_after: number;
  readonly later_wait: number;
  readonly host_takes: number;
  readonly page_limit: number;
  readonly list_size: number;
  readonly first_number?: number;
  readonly first_log?: number;
  readonly rights: Readonly<Record<RightsName, readonly string[]>>;
  readonly topics: Readonly<Record<string, RunTopic>>;
}

export interface MailSaid {
  readonly number: number;
  readonly answered: number;
  readonly handled_above: number;
  readonly open_for: number;
  readonly came_live: number;
  readonly came_by_page: number;
  readonly dropped_live: number;
  readonly reads: Readonly<Record<string, number>>;
}

export interface Step {
  readonly at: number;
  readonly do: string;
  readonly kinds?: readonly string[];
  readonly count?: number;
  readonly every?: number;
  readonly host_takes?: number;
  readonly projects?: readonly string[];
  readonly topic?: string;
  readonly topics?: readonly string[];
  readonly bad?: string;
  readonly old_list?: boolean;
  readonly works?: boolean;
  readonly rights?: RightsName;
  readonly others?: boolean;
  readonly name?: string;
  readonly store?: StoreName;
  readonly to?: string;
  readonly identity?: "new" | "same";
  readonly within?: number;
  readonly message?: string;
  readonly copies?: number;
  readonly for?: number;
  readonly follow?: readonly string[];
  readonly unfollow?: readonly string[];
  readonly no_list?: boolean;
  readonly mark?: boolean;
  readonly not_known?: boolean;
  readonly followed_before?: readonly string[];
  readonly list_seq?: number;
  readonly says?: MailSaid;
}

export interface Script {
  readonly name: string;
  readonly why: string;
  readonly steps: readonly Step[];
  readonly page_limit?: number;
  readonly new?: boolean;
  readonly kept_for?: number;
}

export type FaultTarget =
  | "heartbeat"
  | "list"
  | "mail"
  | "receipt"
  | "refuse"
  | "live"
  | "save"
  | "whole"
  | "give";

export interface Fault {
  readonly name: string;
  readonly on: readonly FaultTarget[];
}

export interface StatementText {
  readonly must_not: string;
  readonly has_to: string;
}

export interface Runs {
  readonly world: RunWorld;
  readonly kinds: Readonly<Record<string, string>>;
  readonly steps: Readonly<Record<string, string>>;
  readonly faults: readonly Fault[];
  readonly statements: Readonly<Record<string, StatementText>>;
  readonly scripts: readonly Script[];
  readonly quiet_for: number;
}

/** `nth` counts from 1 the calls, saves, items or live copies of one kind in the whole run, over each start. */
export interface FaultAt {
  readonly fault: string;
  readonly target: FaultTarget;
  readonly nth: number;
}

/** What the library's random numbers are: always the least, always the most, or drawn from a seed. */
export type Draw = "shortest" | "longest" | number;

export interface Play {
  readonly script: Script;
  readonly draw: Draw;
  readonly fault?: FaultAt;
}

export interface FaultPlay extends Play {
  readonly fault: FaultAt;
}

export type Reached = Readonly<Record<FaultTarget, number>>;

export function readRuns(): Runs {
  const file = new URL(
    "../../../../contracts/fixtures/envoy-native/session-mail-runs.json",
    import.meta.url
  );
  const runs: Runs = JSON.parse(readFileSync(file, "utf8"));
  for (const { name, steps } of runs.scripts) {
    for (const step of steps) {
      if (!Object.hasOwn(runs.steps, step.do)) throw new Error(`${name}: no step is ${step.do}`);
      for (const kind of step.kinds ?? []) {
        if (!Object.hasOwn(runs.kinds, kind)) throw new Error(`${name}: no kind is ${kind}`);
      }
      const named = [step.follow, step.unfollow, step.topics, step.followed_before].flat();
      for (const topic of [step.topic, ...named]) {
        if (topic !== undefined && !Object.hasOwn(runs.world.topics, topic)) {
          throw new Error(`${name}: no topic is ${topic}`);
        }
      }
    }
  }
  return runs;
}

export function scriptOf(runs: Runs, name: string): Script {
  const script = runs.scripts.find((one) => one.name === name);
  if (script === undefined) throw new Error(`the file has no script ${name}`);
  return script;
}

export function nameOf({ script, draw, fault }: Play): string {
  const at =
    fault === undefined ? "as it stands" : `${fault.fault} at ${fault.target} ${fault.nth}`;
  return `${script.name} / ${at} / ${draw}`;
}

/** One play for each fault at each place that the plain play of the script reached. */
export function faultPlays(runs: Runs, script: Script, draw: Draw, reached: Reached): FaultPlay[] {
  return runs.faults.flatMap(({ name, on }) =>
    on.flatMap((target) =>
      Array.from({ length: reached[target] }, (_, i) => ({
        script,
        draw,
        fault: { fault: name, target, nth: i + 1 },
      }))
    )
  );
}
