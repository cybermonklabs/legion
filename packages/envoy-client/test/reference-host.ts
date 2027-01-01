import type { LedgerState } from "../src/delivery-ledger";
import {
  type ActOutcome,
  type ExploreRun,
  type MailView,
  recordStep,
  type ScheduleEntry,
  unsettled,
} from "./harness-invariants";
import { createScheduler, type ScheduledProcess } from "./harness-scheduler";
import { createListenerModel, type ListenerAge } from "./listener-model";

export type ReferenceFault =
  | "parallel"
  | "debt-cleared"
  | "expansion-redone"
  | "never-ending"
  | "base-kept"
  | "name-forgotten";

export const REFERENCE_TEAM = "notifications.team.reference";

export const REFERENCE_BASE = "notifications.dispatch.issue.INFRA.INFRA-21";

const TOPICS = {
  team: [REFERENCE_TEAM],
  issue: [REFERENCE_BASE, `${REFERENCE_BASE}.>`],
  base: [REFERENCE_BASE],
} as const;

const NAMES = {
  team: [REFERENCE_TEAM],
  issue: [`${REFERENCE_BASE}.>`],
  base: [REFERENCE_BASE],
} as const;

const BASE_URL = "http://listener.reference";

const MOST_LIVE = 2;

const MOST_STARTED = 3;

const ACT_GAP_MS = 10;

const STALE_BY_MS = 15;

const LAG_MS = 1_500;

type Mutable<T> = { -readonly [Key in keyof T]: T[Key] };

type Act = Mutable<Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>>;

type Removal = Mutable<Extract<ScheduleEntry, { readonly kind: "removal" }>>;

type Departing = { calls: number };

interface Host {
  readonly process: ScheduledProcess;
  readonly followed: Map<string, number>;
  queue: Promise<unknown>;
}

export async function openReference(
  fault: ReferenceFault | undefined,
  run: number,
  age?: ListenerAge
): Promise<ExploreRun> {
  const session = `ses_reference_${run}`;
  const model = createListenerModel(age === undefined ? {} : { age });
  const scheduler = createScheduler({ seed: run, listener: model });
  const follows = new Map<string, number>();
  const debt = new Map<string, number>();
  const asked = new Set<string>();
  const schedule: ScheduleEntry[] = [];
  const hosts = new Map<string, Host>();
  const before = new Set<string>();
  const after = new Set<string>();
  const mail: { frames: MailView["frames"][number][]; cards: MailView["cards"][number][] } = {
    frames: [],
    cards: [],
  };
  let started = 0;
  let operations = 0;
  let steps = 0;
  scheduler.hold(
    ({ process, op }) => op === "unsubscribe" && before.delete(process),
    "before-apply"
  );
  scheduler.hold(({ process, op }) => op === "unsubscribe" && after.delete(process), "after-apply");

  const send = (
    host: Host,
    op: "subscribe" | "unsubscribe",
    due: () => readonly string[],
    departing?: Departing,
    failing = false
  ): Promise<boolean> => {
    const leave = async (): Promise<boolean> => {
      if (departing !== undefined) departing.calls = model.log().length;
      if (failing) return false;
      const topics = due();
      if (topics.length === 0) return true;
      try {
        const response = await scheduler.fetchFor(host.process)(`${BASE_URL}/v1/interests/${op}`, {
          method: "POST",
          body: JSON.stringify({ session_id: session, topics }),
        });
        return response.ok;
      } catch {
        return fault === "never-ending" ? await Promise.withResolvers<boolean>().promise : false;
      }
    };
    if (fault === "parallel") return leave();
    const leaving = host.queue.then(leave);
    host.queue = leaving;
    return leaving;
  };

  const follow = async (
    host: Host,
    topics: readonly string[],
    departing: Departing
  ): Promise<ActOutcome> => {
    for (const topic of topics) {
      host.followed.set(topic, host.process.now());
      follows.set(topic, host.process.now());
      debt.delete(topic);
    }
    return (await send(host, "subscribe", () => topics, departing)) ? "followed" : "failed";
  };

  const complete = async (
    host: Host,
    owed: ReadonlyMap<string, number>,
    departing?: Departing,
    failing?: boolean
  ): Promise<ActOutcome> => {
    const due = () => [...owed.keys()].filter((topic) => debt.get(topic) === owed.get(topic));
    if (!(await send(host, "unsubscribe", due, departing, failing))) return "owed";
    for (const [topic, operation] of owed) {
      if (fault === "debt-cleared" || debt.get(topic) === operation) debt.delete(topic);
    }
    return "removed";
  };

  const remove = (
    host: Host,
    topics: readonly string[],
    departing: Departing,
    failing?: boolean
  ): Promise<ActOutcome> => {
    operations += 1;
    const owed = new Map(topics.map((topic) => [topic, operations]));
    for (const [topic, operation] of owed) {
      host.followed.delete(topic);
      follows.delete(topic);
      asked.delete(topic);
      debt.set(topic, operation);
    }
    return complete(host, owed, departing, failing);
  };

  const saved = (): LedgerState => ({
    topics: [...follows.keys()],
    asked: [...asked],
    unfollowed: [...debt.keys()],
  });
  const endedBy = (topics: readonly string[], named: readonly string[]): readonly string[] =>
    topics.filter((topic) => {
      if (named.includes(topic)) return true;
      if (fault === "base-kept") return false;
      return fault === "name-forgotten" || !asked.has(topic);
    });

  const live = (): [string, Host][] => [...hosts].filter(([, host]) => host.process.alive());

  const inject = async (host: Host, what: string, work: () => Promise<unknown>): Promise<void> => {
    steps += 1;
    await scheduler.inject(`${host.process.name}:${what}#${steps}`, () => host.process.run(work));
  };

  const register = async (host: Host): Promise<void> => {
    if (host.followed.size > 0) await send(host, "subscribe", () => [...host.followed.keys()]);
    if (debt.size > 0) await complete(host, new Map(debt));
  };

  const startHost = async (): Promise<void> => {
    started += 1;
    const name = `p${started}`;
    const process = scheduler.start(name, { offset: started * 1_000 });
    const found = saved();
    const host: Host = {
      process,
      followed: new Map([...follows.keys()].map((topic) => [topic, process.now()])),
      queue: Promise.resolve(),
    };
    hosts.set(name, host);
    await inject(host, "start", () =>
      recordStep(
        schedule,
        (outcome) => ({ kind: "start", process: name, outcome, saved: found }),
        register(host)
      )
    );
  };

  const act = async (
    host: Host,
    kind: "follow" | "unfollow",
    key: keyof typeof TOPICS,
    mode: string | undefined
  ): Promise<void> => {
    const { name } = host.process;
    const calls = model.log().length;
    const at = host.process.now();
    const topics = TOPICS[key];
    const named = NAMES[key];
    const record: Act = { kind, process: name, topics, named, at, calls, outcome: "pending" };
    schedule.push(record);
    if (mode === "hold") before.add(name);
    if (mode === "lost") after.add(name);
    if (kind === "follow") for (const topic of named) asked.add(topic);
    await inject(host, kind, async () => {
      record.outcome = await (kind === "follow"
        ? follow(host, topics, record)
        : remove(host, endedBy(topics, named), record, mode === "fail"));
    });
    before.delete(name);
    after.delete(name);
  };

  const dispatchRemoval = async (host: Host, stale: boolean): Promise<void> => {
    const at = host.process.now();
    const topics = TOPICS.issue.filter(
      (topic) =>
        (host.followed.get(topic) ?? Number.POSITIVE_INFINITY) <= at - (stale ? STALE_BY_MS : 0)
    );
    const named = NAMES.issue;
    const sent = stale && fault === "expansion-redone" ? TOPICS.issue : endedBy(topics, named);
    if (topics.length === 0 || sent.length === 0) return;
    const calls = model.log().length;
    const entry: Removal = {
      kind: "removal",
      process: host.process.name,
      topics,
      named,
      at,
      calls,
    };
    schedule.push(entry);
    await inject(host, "dispatch-removal", () => remove(host, sent, entry));
  };

  const deliver = (host: Host, old: boolean): void => {
    const now = host.process.now();
    const since = host.followed.get(REFERENCE_TEAM);
    const eventID = `evt-${mail.frames.length}`;
    const storedAt = old ? (since ?? now) - LAG_MS : now;
    mail.frames.push({ eventID, topic: REFERENCE_TEAM, storedAt });
    if (since !== undefined && storedAt >= since) {
      mail.cards.push({ eventID, after: schedule.length });
    }
  };

  const opened: ExploreRun = {
    options: () => [
      ...live().flatMap(([name, host]) => [
        `${name}:follow:team`,
        `${name}:unfollow:team`,
        `${name}:unfollow:team:hold`,
        `${name}:unfollow:team:lost`,
        `${name}:unfollow:team:fail`,
        `${name}:follow:base`,
        `${name}:dispatch-removal`,
        `${name}:dispatch-removal:stale`,
        `${name}:mail`,
        `${name}:mail:old`,
        `lag:${name}:${host.process.offset() - LAG_MS}`,
      ]),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind === "call" || kind === "kill")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      const [name = "", verb, key, mode] = id.split(":");
      const host = hosts.get(name);
      if (id === "start") return await startHost();
      if (host === undefined) {
        await scheduler.take(id);
        if (name === "kill" && verb !== undefined) {
          schedule.push({ kind: "crash", process: verb, saved: saved() });
        }
        return;
      }
      await scheduler.advance(ACT_GAP_MS);
      if (verb === "mail") return deliver(host, key === "old");
      if (verb === "dispatch-removal") return await dispatchRemoval(host, key === "stale");
      await act(host, verb === "follow" ? "follow" : "unfollow", key as keyof typeof TOPICS, mode);
    },
    observe: async (drained) => {
      await scheduler.settle();
      const quiet =
        unsettled(schedule).length === 0 &&
        scheduler.choices().every(({ kind }) => kind !== "call");
      return {
        session,
        schedule: schedule.map((each) => ({ ...each })),
        log: model.log(),
        row: model.row(session),
        hosts: quiet
          ? live().map(([process, host]) => ({ process, followed: [...host.followed.keys()] }))
          : [],
        durable: { state: saved() },
        mail: { frames: [...mail.frames], cards: [...mail.cards] },
        quiet,
        drained,
      };
    },
    drain: () => scheduler.drain(0),
    close: async () => scheduler.uninstall(),
  };
  for (const step of ["start", "p1:follow:team", "p1:follow:issue"]) await opened.play(step);
  return opened;
}
