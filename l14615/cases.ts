import { randomUUID } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, readlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { CodexHost } from "./host-records-codex-host";
import { NatsGate } from "./host-records-codex-nats";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { follow } from "./host-records-claude-handled";
import { Host, type Rig } from "./host-records-host";
import type { Schedule } from "./host-records-options";
import type { Relay } from "./host-records-relay-wire";
import { type Json, jsonl, matching, record, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

// Schedules of the independent tester. They read only what the agent was shown, so they run on a
// plugin that keeps no records and on a listener that has no expiry walk. A schedule goes on after a
// mismatch and fails at its end, so one run tells every step.

type Side = {
  readonly name: string;
  readonly id: string;
  readonly dir: string;
  leave(): Promise<void>;
  comeBack(): Promise<void>;
  idle(): Promise<void>;
  follow(topic: string): Promise<void>;
  rows(): Promise<string[]>;
  raw(): Promise<string>;
  modelInput(marker: string): string;
  readonly place: string;
  capture(label: string): Promise<void>;
};

const NOTICE = /messages may be missing|stream recreated/g;
const LATE_MS = 12_000;
const TOLD_MS = 90_000;
const tag = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;
const count = (text: string): number => [...text.matchAll(NOTICE)].length;

class Bench {
  readonly mismatches: string[] = [];
  private readonly first = new Map<string, string>();
  readonly walks: boolean;
  constructor(
    readonly rig: Rig,
    readonly relay: Relay,
    readonly dir: string
  ) {
    mkdirSync(dir, { recursive: true });
    this.walks = readFileSync(rig.listenerBinary!).includes("expiry.walk");
    this.listeners();
  }
  note(row: Json): void {
    record(join(this.dir, "observations.jsonl"), { at: new Date().toISOString(), ...row });
  }
  private listeners(): void {
    for (const pid of readdirSync("/proc").filter((name) => /^\d+$/.test(name)))
      try {
        const exe = readlinkSync(`/proc/${pid}/exe`);
        if (!exe.startsWith(this.rig.work) || !exe.endsWith("/envoy-listener")) continue;
        const build = Bun.spawnSync(["go", "version", "-m", `/proc/${pid}/exe`]);
        this.note({
          step: "the listener that runs",
          pid,
          exe,
          sha256: new Bun.CryptoHasher("sha256").update(readFileSync(`/proc/${pid}/exe`)).digest("hex"),
          build: new TextDecoder()
            .decode(build.stdout)
            .split("\n")
            .filter((line) => /vcs\.|ldflags/.test(line))
            .map((line) => line.trim()),
          walks: this.walks,
        });
      } catch {}
  }
  private async stored(session: string): Promise<Json> {
    const read = async (bucket: string, key: string): Promise<Json | undefined> => {
      try {
        const kv = await this.relay.connection.jetstream().views.kv(bucket, { bindOnly: true });
        const entry = await kv.get(key);
        return entry?.operation === "PUT" ? entry.json<Json>() : undefined;
      } catch (error) {
        return { unread: String(error) };
      }
    };
    const entry = await read("envoy_sessions", session);
    const { streams } = await this.relay.connection.jetstreamManager();
    const { state } = await streams.info("ENVOY_NOTIFICATIONS");
    return {
      expiry: (await read("envoy_known_sessions", session))?.expiry,
      walk: await read("envoy_known_sessions", "expiry.walk"),
      confirmsGap: entry?.confirms_gap,
      toldResumeGap: entry?.told_resume_gap,
      plugin: entry?.plugin,
      pluginVersion: entry?.plugin_version,
      firstSeq: state.first_seq,
      lastSeq: state.last_seq,
    };
  }
  async told(side: Side): Promise<number> {
    return count((await side.rows()).join("\n"));
  }
  async expect(side: Side, expected: number, step: string): Promise<number> {
    const started = Date.now();
    let told = await this.told(side);
    while (told < expected && Date.now() - started < TOLD_MS) {
      await Bun.sleep(500);
      told = await this.told(side);
    }
    const toldAfterMs = Date.now() - started;
    await Bun.sleep(LATE_MS);
    const rows = await side.rows();
    told = count(rows.join("\n"));
    const pass = told === expected;
    this.note({
      step,
      session: side.name,
      expected,
      told,
      pass,
      toldAfterMs,
      shown: rows.filter((text) => count(text) > 0),
      modelInput: count(side.modelInput(this.first.get(side.id) ?? side.id)),
      transcriptMentions: count(await side.raw()),
      ...(await this.stored(side.id)),
    });
    console.log(`${pass ? "ok" : "MISMATCH"} [${side.name}] ${step}: told ${told}, expected ${expected}`);
    if (!pass) this.mismatches.push(`[${side.name}] ${step}: told ${told}, expected ${expected}`);
    return told;
  }
  async handle(side: Side, name: string): Promise<void> {
    const words = tag(`${side.name}-${name}`);
    const since = this.relay.deliveries.length;
    await this.relay.publish(side.id, words);
    if (!this.first.has(side.id)) this.first.set(side.id, words);
    await until(
      `${side.name} to be shown ${words}`,
      async () => ((await this.shown(side, words)) > 0 ? true : undefined),
      120_000
    );
    await until(
      `${side.name} to answer ${words}`,
      () =>
        this.relay.deliveries
          .slice(since)
          .some(
            (row) =>
              row.session === side.id &&
              row.data.includes(words) &&
              this.relay.answers(row).some(({ data }) => data === "done")
          )
          ? true
          : undefined,
      120_000
    );
    await side.idle();
    const times = await this.shown(side, words);
    this.note({ step: `handled ${name}`, session: side.name, words, times });
    if (times !== 1) this.mismatches.push(`[${side.name}] ${name} was shown ${times} times`);
  }
  async shown(side: Side, words: string): Promise<number> {
    return (await side.rows()).filter((text) => text.includes(words)).length;
  }
  async lose(session: string, name: string, additions: Json = {}, topic?: string): Promise<string> {
    const words = tag(name);
    const { ack } = await this.relay.publish(session, words, additions, topic);
    if (this.walks) await this.relay.expireStreamThrough(ack.stream, ack.seq);
    else await this.relay.expireUnread(ack.stream, ack.seq);
    this.note({ step: `lost ${name}`, subject: topic ?? `notifications.agent.${session}`, seq: ack.seq, words });
    return words;
  }
  // nats-server moves a consumer's ack floor past messages that left the stream once the stream's first
  // sequence is 50 past it (consumer.go, checkAckFloor), at a tick each minute or two.
  async floorPast(side: Side, seq: number): Promise<void> {
    const { consumers, streams } = await this.relay.connection.jetstreamManager();
    const read = async (): Promise<number> =>
      (await consumers.info("ENVOY_NOTIFICATIONS", `s-${side.id}`)).ack_floor.stream_seq;
    const before = await read();
    const after = await until(
      `the consumer's floor of ${side.name} to pass ${seq}`,
      async () => {
        const floor = await read();
        return floor >= seq ? floor : undefined;
      },
      300_000
    );
    const { state } = await streams.info("ENVOY_NOTIFICATIONS");
    this.note({ step: `the consumer's floor went from ${before} to ${after}, with the stream's first at ${state.first_seq}`, session: side.name, seq });
  }
  async unshown(side: Side, words: string): Promise<void> {
    const times = await this.shown(side, words);
    this.note({ step: "the expired message itself", session: side.name, words, times });
    if (times !== 0) this.mismatches.push(`[${side.name}] the expired ${words} was shown ${times} times`);
  }
  end(): void {
    if (this.mismatches.length > 0) throw new Error(this.mismatches.join("; "));
  }
}

async function restarted(side: Side): Promise<void> {
  await side.leave();
  await side.comeBack();
}

async function restart(bench: Bench, host: Side, quiet: Side): Promise<void> {
  for (const each of [host, quiet]) await bench.handle(each, "before");
  for (const each of [host, quiet]) {
    await restarted(each);
    await bench.expect(each, 0, "(d) an ordinary restart with nothing lost");
    await bench.handle(each, "after-an-ordinary-restart");
  }
  await host.leave();
  const lost = await bench.lose(host.id, "expired-while-stopped");
  await host.comeBack();
  await bench.expect(host, 1, "(a) a message expired while the session was stopped");
  await bench.unshown(host, lost);
  await host.capture("a-told");
  await restarted(host);
  await bench.expect(host, 1, "(a) another restart, with no message between");
  await bench.handle(host, "after-the-loss");
  await restarted(host);
  await bench.expect(host, 1, "(a) another restart, after a handled message");
  await restarted(quiet);
  await bench.expect(quiet, 0, "(d) a restart after the stream's front passed the session's place, with nothing lost");
  await bench.handle(quiet, "at-the-end");
  await bench.expect(quiet, 0, "(d) the same, after its next message");
}

async function reconnect(
  bench: Bench,
  host: Side,
  quiet: Side,
  cut: () => void,
  restore: () => void
): Promise<void> {
  const settled = (await Promise.all([host, quiet].map((side) => bench.told(side)))).join();
  bench.note({ step: "told at the start", settled });
  for (const each of [host, quiet]) await bench.handle(each, "before");
  cut();
  await Bun.sleep(10_000);
  restore();
  for (const each of [host, quiet]) {
    await bench.expect(each, 0, "(d) an ordinary reconnect with nothing lost");
    await bench.handle(each, "after-an-ordinary-reconnect");
  }
  for (const losses of [1, 2]) {
    cut();
    const lost = await bench.lose(host.id, `expired-while-cut-${losses}`);
    restore();
    await bench.expect(host, losses, `(b) loss ${losses}: stored and expired while the connection was down`);
    await bench.unshown(host, lost);
    await host.capture(`b-told-${losses}`);
    await bench.expect(quiet, 0, `(e) the other session, at loss ${losses}`);
    for (const each of [host, quiet]) await bench.handle(each, `after-loss-${losses}`);
    await bench.expect(host, losses, `(b) after a handled message, at loss ${losses}`);
    await bench.expect(quiet, 0, `(e) the other session, after a handled message, at loss ${losses}`);
  }
}

// The session comes back without the place it saved beside its conversation, so only the listener's own
// record can say that a message was lost. main's listener compares the saved place alone.
async function unplaced(bench: Bench, host: Side, quiet: Side, moved: boolean): Promise<void> {
  for (const each of [host, quiet]) await bench.handle(each, "before");
  for (const each of [host, quiet]) await each.leave();
  let lost: string;
  if (moved) {
    lost = tag("expired-while-stopped");
    const { ack } = await bench.relay.publish(host.id, lost);
    bench.note({ step: "lost expired-while-stopped", subject: `notifications.agent.${host.id}`, seq: ack.seq, words: lost });
    for (let other = 0; other < 59; other += 1) await bench.relay.publish(randomUUID(), tag("of-another-session"));
    await bench.lose(randomUUID(), "of-another-session-the-last");
    // Only the host that loses mail needs a floor that says nothing of it.
    await bench.floorPast(host, ack.seq);
  } else lost = await bench.lose(host.id, "expired-while-stopped");
  for (const each of [host, quiet]) {
    const { consumer, ...kept } = JSON.parse(readFileSync(each.place, "utf8")) as Json;
    bench.note({ step: `the saved place taken from ${each.name}: ${JSON.stringify(consumer?.resume)}`, session: each.name });
    if (consumer?.resume === undefined) throw new Error(`${each.name} had saved no place, so this shows nothing`);
    writeFileSync(each.place, `${JSON.stringify({ ...kept, consumer: { follows: consumer.follows } })}\n`, { mode: 0o600 });
    await each.comeBack();
  }
  await bench.expect(host, 1, "(a) a message expired while the session was stopped, and its saved place is gone");
  await bench.unshown(host, lost);
  await host.capture("unplaced-told");
  await bench.expect(quiet, 0, "(d) the same with nothing lost");
  for (const each of [host, quiet]) await bench.handle(each, "at-the-end");
  await bench.expect(host, 1, "(a) the same, after its next message");
  await bench.expect(quiet, 0, "(d) the same, after its next message");
}

async function secondThird(bench: Bench, host: Side): Promise<void> {
  await bench.handle(host, "before");
  await host.leave();
  await bench.lose(host.id, "first");
  await host.comeBack();
  await bench.expect(host, 1, "(c) the first loss");
  await host.leave();
  await bench.lose(host.id, "second");
  await host.comeBack();
  const told = await bench.expect(host, 1, "(c) a second loss, before the session takes a message");
  await bench.handle(host, "taken");
  await bench.expect(host, told + 1, "(c) after the session took a message");
  await host.leave();
  await bench.lose(host.id, "third");
  await host.comeBack();
  await bench.expect(host, told + 1, "(c) a third loss, after the session took a message");
  await bench.handle(host, "at-the-end");
  await bench.expect(host, told + 2, "(c) at the end");
}

async function owed(bench: Bench, host: Side, quiet: Side): Promise<void> {
  const topic = `notifications.team.host-records-tester-${randomUUID()}`;
  await host.follow(topic);
  let wide = true;
  try {
    await quiet.follow("notifications.dispatch.>");
  } catch (error) {
    wide = false;
    bench.note({ step: "the other session's follow of notifications.dispatch.> was not taken", error: String(error) });
  }
  for (const each of [host, quiet]) await bench.handle(each, "before");
  let losses = 0;
  const lose = async (what: string, additions: Json, subject?: string): Promise<void> => {
    for (const each of [host, quiet]) await each.leave();
    const lost = await bench.lose(host.id, what, additions, subject);
    for (const each of [host, quiet]) await each.comeBack();
    losses += 1;
    await bench.expect(host, losses, `(e) ${what}: the session that is owed it`);
    await bench.expect(quiet, 0, `(e) ${what}: the session that is not owed it (wide follow ${wide})`);
    await bench.unshown(quiet, lost);
    for (const each of [host, quiet]) await bench.handle(each, `after-${losses}`);
    await bench.expect(quiet, 0, `(e) ${what}: the same session after its next message`);
  };
  await lose("on-a-topic-that-only-the-other-follows", {}, topic);
  await lose("on-the-inbox-of-the-other", {});
  await lose(
    "on-a-dispatch-form-that-names-the-other",
    { topic: `notifications.agent.${host.id}` },
    `notifications.dispatch.agent.INFRA.${host.id}`
  );
  await quiet.leave();
  await bench.lose(quiet.id, "its-own");
  await quiet.comeBack();
  await bench.expect(quiet, 1, "(e) control: the same session hears of a loss of its own");
}

async function run(
  name: string,
  bench: Bench,
  side: (name: string, natsUrl?: string, listener?: string) => Promise<Side>
): Promise<void> {
  const plain = name.replace(/-main-plugin$/, "").replace(/-pane$/, "");
  switch (plain) {
    case "restart":
      await restart(bench, await side("host"), await side("quiet"));
      break;
    case "unplaced":
      await unplaced(bench, await side("host"), await side("quiet"), false);
      break;
    case "unplaced-moved-floor":
      await unplaced(bench, await side("host"), await side("quiet"), true);
      break;
    case "second-third":
      await secondThird(bench, await side("host"));
      break;
    case "owed":
      await owed(bench, await side("host"), await side("quiet"));
      break;
    case "reconnect": {
      const gate = await NatsGate.open(bench.rig.nats);
      try {
        await reconnect(
          bench,
          await side("host", gate.url),
          await side("quiet", gate.url),
          () => gate.cut(),
          () => gate.restore()
        );
      } finally {
        gate.close();
      }
      break;
    }
    case "reconnect-both": {
      const gates = [await NatsGate.open(bench.rig.nats), await NatsGate.open(bench.rig.listener)];
      const listener = gates[1]!.url.replace("nats:", "http:");
      try {
        await reconnect(
          bench,
          await side("host", gates[0]!.url, listener),
          await side("quiet", gates[0]!.url, listener),
          () => {
            for (const gate of gates) gate.cut();
          },
          () => {
            for (const gate of gates) gate.restore();
          }
        );
      } finally {
        for (const gate of gates) gate.close();
      }
      break;
    }
    default:
      throw new Error(`The tester has no schedule ${name}`);
  }
  bench.end();
}

export async function testerClaude(scenarios: Scenarios, schedule: Schedule, dir: string): Promise<void> {
  const base = schedule.name.endsWith("-main-plugin");
  const terminal = !schedule.name.includes("-pane");
  const plugin = base ? scenarios.rig.basePlugin : scenarios.rig.plugin;
  const bench = new Bench(scenarios.rig, scenarios.relay, dir);
  const hosts: Host[] = [];
  const side = async (name: string, nats?: string, listener?: string): Promise<Side> => {
    const host = new Host(
      {
        ...scenarios.rig,
        ...(nats === undefined ? {} : { nats }),
        ...(listener === undefined ? {} : { listener }),
      },
      scenarios.model,
      join(dir, name),
      "local",
      terminal
    );
    scenarios.hosts.push(host);
    hosts.push(host);
    await host.start(false, plugin);
    return {
      name,
      id: host.id,
      dir: host.dir,
      place: join(host.root, "config", "envoy-plugin-data", `replay-${encodeURIComponent(host.id)}.json`),
      leave: () => host.kill(),
      comeBack: () => host.start(true, plugin),
      idle: async () => {},
      follow: (topic) => follow(scenarios, host, topic),
      rows: async () => matching(await host.stored("transcript"), host.id, "").map(rowText),
      raw: async () =>
        jsonl(await host.stored("transcript"))
          .map((row) => JSON.stringify(row))
          .join("\n"),
      modelInput: (marker) =>
        scenarios.model.requests
          .map(({ input }) => JSON.stringify(input.messages))
          .findLast((messages) => messages.includes(marker)) ?? "",
      capture: (label) => host.capture(label),
    };
  };
  try {
    await run(schedule.name, bench, side);
  } finally {
    for (const host of hosts) if (host.active) await host.capture("final").catch(() => undefined);
  }
}

export async function testerCodex(scenarios: CodexScenarios, schedule: Schedule, dir: string): Promise<void> {
  const base = schedule.name.endsWith("-main-plugin");
  const pack = base ? scenarios.install.base : scenarios.install.head;
  const bench = new Bench(scenarios.rig, scenarios.relay, dir);
  const hosts: CodexHost[] = [];
  const side = async (name: string, nats?: string): Promise<Side> => {
    const host = scenarios.host(join(dir, name), "no-daemon", undefined, nats);
    hosts.push(host);
    await host.start(pack);
    return {
      name,
      id: host.id,
      dir: host.dir,
      place: join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`),
      leave: () => host.kill(),
      comeBack: () => host.resume(),
      idle: () => host.idle(),
      follow: (topic) => host.follow(topic),
      rows: async () => host.shown("").map((row) => row.text),
      raw: async () =>
        host
          .rollouts()
          .flatMap(({ rows }) => rows.map(({ row }) => JSON.stringify(row)))
          .join("\n"),
      modelInput: (marker) =>
        scenarios.model.requests.map(({ whole }) => whole).findLast((whole) => whole.includes(marker)) ?? "",
      capture: (label) => host.capture(label),
    };
  };
  try {
    await run(schedule.name, bench, side);
  } finally {
    for (const host of hosts) if (host.active) await host.capture("final").catch(() => undefined);
  }
}
