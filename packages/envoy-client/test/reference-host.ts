import type { ActOutcome, ExploreRun, MailView, ScheduleEntry } from "./harness-invariants";
import { createScheduler, type ScheduledProcess } from "./harness-scheduler";
import { createListenerModel } from "./listener-model";

export type ReferenceFault = "parallel" | "debt-cleared" | "expansion-redone";

export const REFERENCE_TEAM = "notifications.team.reference";

export const REFERENCE_BASE = "notifications.dispatch.issue.INFRA.INFRA-21";

const TOPICS = {
  team: [REFERENCE_TEAM],
  issue: [REFERENCE_BASE, `${REFERENCE_BASE}.>`],
  base: [REFERENCE_BASE],
} as const;

const BASE_URL = "http://listener.reference";

const MOST_LIVE = 2;

const MOST_STARTED = 3;

const ACT_GAP_MS = 10;

const STALE_BY_MS = 15;

const LAG_MS = 1_500;

const DRAIN_STEPS = 200;

type Mutable<T> = { -readonly [Key in keyof T]: T[Key] };

type Act = Mutable<Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>>;

type Removal = Mutable<Extract<ScheduleEntry, { readonly kind: "removal" }>>;

type Departing = { calls: number };

interface Host {
  readonly process: ScheduledProcess;
  readonly followed: Map<string, number>;
  readonly pending: Set<Promise<unknown>>;
  queue: Promise<unknown>;
}

export async function openReference(
  fault: ReferenceFault | undefined,
  run: number
): Promise<ExploreRun> {
  const session = `ses_reference_${run}`;
  const model = createListenerModel();
  const scheduler = createScheduler({ seed: run, listener: model });
  const follows = new Map<string, number>();
  const debt = new Map<string, number>();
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
    topics: readonly string[],
    departing?: Departing,
    failing = false
  ): Promise<boolean> => {
    const leave = async (): Promise<boolean> => {
      if (departing !== undefined) departing.calls = model.log().length;
      if (failing) return false;
      try {
        const response = await scheduler.fetchFor(host.process)(`${BASE_URL}/v1/interests/${op}`, {
          method: "POST",
          body: JSON.stringify({ session_id: session, topics }),
        });
        return response.ok;
      } catch {
        return false;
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
    return (await send(host, "subscribe", topics, departing)) ? "followed" : "failed";
  };

  const complete = async (
    host: Host,
    owed: ReadonlyMap<string, number>,
    departing?: Departing,
    failing?: boolean
  ): Promise<ActOutcome> => {
    if (!(await send(host, "unsubscribe", [...owed.keys()], departing, failing))) return "owed";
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
      debt.set(topic, operation);
    }
    return complete(host, owed, departing, failing);
  };

  const live = (): [string, Host][] => [...hosts].filter(([, host]) => host.process.alive());

  const inject = async (host: Host, what: string, work: () => Promise<unknown>): Promise<void> => {
    steps += 1;
    await scheduler.inject(`${host.process.name}:${what}#${steps}`, () => {
      const working = host.process.run(work);
      host.pending.add(working);
      void working.then(() => host.pending.delete(working));
      return working;
    });
  };

  const startHost = async (): Promise<void> => {
    started += 1;
    const name = `p${started}`;
    const process = scheduler.start(name, { offset: started * 1_000 });
    const host: Host = {
      process,
      followed: new Map([...follows.keys()].map((topic) => [topic, process.now()])),
      pending: new Set(),
      queue: Promise.resolve(),
    };
    hosts.set(name, host);
    schedule.push({ kind: "start", process: name });
    await inject(host, "start", async () => {
      if (host.followed.size > 0) await send(host, "subscribe", [...host.followed.keys()]);
      if (debt.size > 0) await complete(host, new Map(debt));
    });
  };

  const act = async (
    host: Host,
    kind: "follow" | "unfollow",
    topics: readonly string[],
    mode: string | undefined
  ): Promise<void> => {
    const { name } = host.process;
    const calls = model.log().length;
    const at = host.process.now();
    const record: Act = { kind, process: name, topics, at, calls, outcome: "pending" };
    schedule.push(record);
    if (mode === "hold") before.add(name);
    if (mode === "lost") after.add(name);
    await inject(host, kind, async () => {
      record.outcome = await (kind === "follow"
        ? follow(host, topics, record)
        : remove(host, topics, record, mode === "fail"));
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
    if (topics.length === 0) return;
    const calls = model.log().length;
    const entry: Removal = { kind: "removal", process: host.process.name, topics, at, calls };
    schedule.push(entry);
    const sent = fault === "expansion-redone" ? TOPICS.issue : topics;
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
        if (name === "kill" && verb !== undefined) schedule.push({ kind: "crash", process: verb });
        await scheduler.take(id);
        return;
      }
      await scheduler.advance(ACT_GAP_MS);
      if (verb === "mail") return deliver(host, key === "old");
      if (verb === "dispatch-removal") return await dispatchRemoval(host, key === "stale");
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[key as keyof typeof TOPICS],
        mode
      );
    },
    observe: async (drained) => {
      await scheduler.settle();
      const quiet =
        live().every(([, host]) => host.pending.size === 0) &&
        scheduler.choices().every(({ kind }) => kind !== "call");
      return {
        session,
        schedule: schedule.map((each) => ({ ...each })),
        log: model.log(),
        row: model.row(session),
        hosts: quiet
          ? live().map(([process, host]) => ({ process, followed: [...host.followed.keys()] }))
          : [],
        durable: { state: { topics: [...follows.keys()], unfollowed: [...debt.keys()] } },
        mail: { frames: [...mail.frames], cards: [...mail.cards] },
        quiet,
        drained: drained && quiet,
      };
    },
    drain: async () => {
      for (let step = 0; step < DRAIN_STEPS; step += 1) {
        const release = scheduler
          .choices()
          .filter(({ kind, id }) => kind === "call" && id.endsWith(":release"))
          .at(-1);
        if (release === undefined) return;
        await scheduler.take(release.id);
      }
    },
    close: async () => scheduler.uninstall(),
  };
  for (const step of ["start", "p1:follow:team", "p1:follow:issue"]) await opened.play(step);
  return opened;
}
