/** Where a two-process run puts its processes, from `DISPATCH_E2E_PAIR_CPUS`: the selected side's
 *  browser on one set of CPUs and the control side's browser on another of the same size, Dispatch
 *  A and Dispatch B on a set each of one size, and the harness with everything else it starts
 *  (Playwright, Postgres, the bus, the proxy) on a fifth. Both pages of a native-paint pair render
 *  at once, so no side's work runs on a physical core the other side's browser runs on. Each server
 *  has cores of its own rather than its side's: an identical-build calibration's two pages both
 *  read Dispatch B, which must then sit beside neither page. Unset, nothing is placed.
 *
 *  The value is `<selected>/<control>/<dispatch A>/<dispatch B>/<harness>`, each a CPU list as
 *  `taskset -c` reads one, or `auto`, which takes, from the CPUs this process may run on and in
 *  ascending order of their CPUs, four whole physical cores for each browser, two for each server
 *  and four for the harness, leaving out the core of CPU 0. No core may be split between two sets:
 *  the two hardware threads of a core share its execution units. `globalSetup` resolves the value
 *  once and writes the lists back, so every process of the run reads the same ones. */
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";

export const pairCpusVariable = "DISPATCH_E2E_PAIR_CPUS";

export interface PairCpus {
  readonly selected: string;
  readonly control: string;
  readonly dispatchA: string;
  readonly dispatchB: string;
  readonly harness: string;
}

const SETS = ["selected", "control", "dispatchA", "dispatchB", "harness"] as const;
/** Whole physical cores `auto` gives each set, in the order of `SETS`. */
const AUTO_CORES = [4, 4, 2, 2, 4] as const;

function cpuList(text: string): number[] {
  const cpus = new Set<number>();
  for (const part of text.trim().split(",")) {
    const range = /^(\d+)(?:-(\d+))?$/.exec(part.trim());
    if (range === null) throw new Error(`${pairCpusVariable}: "${part}" is not a CPU or a range`);
    const first = Number(range[1]);
    const last = Number(range[2] ?? range[1]);
    if (last < first) throw new Error(`${pairCpusVariable}: "${part}" runs backwards`);
    for (let cpu = first; cpu <= last; cpu += 1) cpus.add(cpu);
  }
  return [...cpus].sort((a, b) => a - b);
}

/** The CPUs `/proc/<task>` may run on: a process, `self`, or `<pid>/task/<tid>` for a thread. */
function allowedCpus(task: number | string): number[] {
  const line = readFileSync(`/proc/${task}/status`, "utf8")
    .split("\n")
    .find((row) => row.startsWith("Cpus_allowed_list:"));
  if (line === undefined) throw new Error(`/proc/${task}/status names no Cpus_allowed_list`);
  return cpuList(line.slice("Cpus_allowed_list:".length));
}

/** The CPUs of the physical core `cpu` is a hardware thread of, itself included. */
function coreOf(cpu: number): number[] {
  const topology = `/sys/devices/system/cpu/cpu${cpu}/topology`;
  for (const name of ["core_cpus_list", "thread_siblings_list"]) {
    if (existsSync(`${topology}/${name}`))
      return cpuList(readFileSync(`${topology}/${name}`, "utf8"));
  }
  throw new Error(`${pairCpusVariable}: ${topology} names no core siblings`);
}

function resolve(value: string): PairCpus {
  if (value === "auto") {
    const allowed = new Set(allowedCpus("self"));
    const cores = new Map<string, number[]>();
    for (const cpu of allowed) {
      const core = coreOf(cpu);
      if (core.includes(0) || !core.every((sibling) => allowed.has(sibling))) continue;
      cores.set(core.join(","), core);
    }
    const ordered = [...cores.values()].sort((a, b) => a[0] - b[0]);
    const needed = AUTO_CORES.reduce((sum, count) => sum + count, 0);
    if (ordered.length < needed)
      throw new Error(
        `${pairCpusVariable}=auto needs ${needed} whole cores; this process may run on ${ordered.length}`
      );
    let next = 0;
    const lists = AUTO_CORES.map((count) => {
      const list = ordered
        .slice(next, next + count)
        .flat()
        .join(",");
      next += count;
      return list;
    });
    return {
      selected: lists[0],
      control: lists[1],
      dispatchA: lists[2],
      dispatchB: lists[3],
      harness: lists[4],
    };
  }
  const parts = value.split("/");
  if (parts.length !== SETS.length)
    throw new Error(
      `${pairCpusVariable} is "${value}", not auto or <selected>/<control>/<dispatch A>/<dispatch B>/<harness>`
    );
  return {
    selected: parts[0],
    control: parts[1],
    dispatchA: parts[2],
    dispatchB: parts[3],
    harness: parts[4],
  };
}

function check(cpus: PairCpus): void {
  const sets = SETS.map((name) => cpuList(cpus[name]));
  if (sets[0].length !== sets[1].length || sets[2].length !== sets[3].length)
    throw new Error(
      `${pairCpusVariable}: the browsers hold ${sets[0].length} and ${sets[1].length} CPUs and the servers ${sets[2].length} and ${sets[3].length}; each pair must match`
    );
  const owner = new Map<number, number>();
  for (const [index, set] of sets.entries())
    for (const cpu of set) {
      if (owner.has(cpu)) throw new Error(`${pairCpusVariable}: CPU ${cpu} is in two sets`);
      owner.set(cpu, index);
    }
  for (const [cpu, index] of owner)
    for (const sibling of coreOf(cpu))
      if (owner.has(sibling) && owner.get(sibling) !== index)
        throw new Error(
          `${pairCpusVariable}: CPUs ${cpu} and ${sibling} share a core across two sets`
        );
}

/** The run's placement, or undefined where `DISPATCH_E2E_PAIR_CPUS` is unset. */
export function pairCpus(): PairCpus | undefined {
  const value = process.env[pairCpusVariable]?.trim();
  if (value === undefined || value === "") return undefined;
  const cpus = resolve(value);
  check(cpus);
  return cpus;
}

/** Resolves the placement once for the run, writes it back for every process the run starts, and
 *  puts this process, every thread of it, on the harness's CPUs. */
export function placeHarness(): PairCpus | undefined {
  const cpus = pairCpus();
  if (cpus === undefined) return undefined;
  process.env[pairCpusVariable] = SETS.map((name) => cpus[name]).join("/");
  execFileSync("taskset", ["-a", "-p", "-c", cpus.harness, String(process.pid)], {
    stdio: "ignore",
  });
  return cpus;
}

/** The process whose command line holds `marker` and that no other such process started. The
 *  marker is matched anywhere in the command line: Chromium rewrites its own as one title. */
export function processWithArgument(marker: string): number {
  const found: { pid: number; parent: number }[] = [];
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name)) continue;
    try {
      if (!readFileSync(`/proc/${name}/cmdline`, "utf8").includes(marker)) continue;
      const stat = readFileSync(`/proc/${name}/stat`, "utf8");
      found.push({
        pid: Number(name),
        parent: Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]),
      });
    } catch {
      // The process ended while it was read.
    }
  }
  const roots = found.filter((entry) => !found.some((other) => other.pid === entry.parent));
  if (roots.length !== 1)
    throw new Error(`${roots.length} processes carry the argument ${marker}, not one`);
  return roots[0].pid;
}

/** The CPUs the threads of `pid` may run on now: one list where all hold the same, otherwise
 *  each distinct list, joined by ` | `. */
function processCpus(pid: number): string {
  const lists = new Set<string>();
  for (const task of readdirSync(`/proc/${pid}/task`)) {
    try {
      lists.add(allowedCpus(`${pid}/task/${task}`).join(","));
    } catch {
      // The thread ended while it was read.
    }
  }
  if (lists.size === 0) throw new Error(`process ${pid} has no thread left`);
  return [...lists].sort().join(" | ");
}

/** `root` and every process under it, each with the CPUs its threads may run on now. */
export function processTree(root: number): { pid: number; cpus: string }[] {
  const children = new Map<number, number[]>();
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name)) continue;
    try {
      const stat = readFileSync(`/proc/${name}/stat`, "utf8");
      const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
      children.set(parent, [...(children.get(parent) ?? []), Number(name)]);
    } catch {
      // The process ended while it was read.
    }
  }
  const tree: { pid: number; cpus: string }[] = [];
  const visit = (pid: number) => {
    try {
      tree.push({ pid, cpus: processCpus(pid) });
    } catch {
      return;
    }
    for (const child of children.get(pid) ?? []) visit(child);
  };
  visit(root);
  return tree;
}

/** Puts `root`, every process under it and every thread of each on `cpus`, and answers the tree
 *  as it then stands. A process the tree starts later inherits the CPUs of the one that starts
 *  it, as a browser's renderers do from its zygote; one started while the tree is being moved
 *  can start from a process or thread not yet moved, so this moves what is still off `cpus`
 *  until a pass finds nothing. */
export function placeTree(root: number, cpus: string): { pid: number; cpus: string }[] {
  const want = cpuListText(cpus);
  for (let pass = 0; pass < 20; pass += 1) {
    const tree = processTree(root);
    const off = tree.filter((process) => process.cpus !== want);
    if (off.length === 0) return tree;
    for (const { pid } of off) {
      try {
        execFileSync("taskset", ["-a", "-p", "-c", cpus, String(pid)], { stdio: "ignore" });
      } catch (error) {
        if (existsSync(`/proc/${pid}`)) throw error;
      }
    }
  }
  throw new Error(`processes under ${root} are still off CPUs ${want} after 20 passes`);
}

/** `cpus` as the sorted list `processTree` reports, to compare a tree's placement with. */
export function cpuListText(cpus: string): string {
  return cpuList(cpus).join(",");
}
