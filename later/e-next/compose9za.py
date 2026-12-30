
f = "host-records-claude-early-end.ts"
t = one(g(f), """import { openDispatchGate } from "./host-records-dispatch-gate";
""", """import { owned, type ProcessInfo, signal } from "./host-records-codex-process";
import { openDispatchGate } from "./host-records-dispatch-gate";
""")
t = one(t, """/** The host waits this long for the mod's word on a message, and a real compaction often takes longer. */
""", """const serversOf = (host: Host): ProcessInfo[] =>
  owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`)).filter(({ argv }) =>
    argv.some((part) => part.endsWith("/envoy-channel.js"))
  );

/**
 * The plugin's server dies in a running session, and the person starts it again from `/mcp`.
 * The mod lives on, so it has to find the new server by its own tries. One message comes while no server runs.
 */
async function serverComesBack(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, "server-comes-back"), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const old = serversOf(host).map(({ pid }) => pid);
  if (old.length === 0) throw new Refusal("The session has no server to kill");
  const killedAt = Date.now();
  for (const pid of old) signal(pid, "SIGKILL");
  await until("the killed server to be gone", () =>
    serversOf(host).some(({ pid }) => old.includes(pid)) ? undefined : true
  );
  const meanwhile = tag("while-no-server-runs");
  await relay.publish(host.id, meanwhile);
  await Bun.sleep(SETTLE_MS);
  const cameByItself = serversOf(host).length > 0;
  await host.prompt("/mcp reconnect all");
  await orRefuse("Claude Code started no new server", () => serversOf(host).length > 0);
  const backAt = Date.now();
  await soon(() => doneAt(scenarios, host, meanwhile) !== undefined, 120_000);
  await host.capture("server-is-back");
  const afterwards: { from: Sender; words: string; doneAfterMs: number | null }[] = [];
  for (const from of SENDERS) {
    const { words } = await send(scenarios, host, from, tag(`after-it-from-${from}`));
    const sentAt = Date.now();
    await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
    const done = doneAt(scenarios, host, words);
    afterwards.push({ from, words, doneAfterMs: done === undefined ? null : done - sentAt });
    await Bun.sleep(SETTLE_MS);
  }
  await Bun.sleep(QUIET_MS);
  await host.capture("messages-after-it");
  const raw = await host.stored("transcript");
  const doneMeanwhile = doneAt(scenarios, host, meanwhile);
  const all = [meanwhile, ...afterwards.map(({ words }) => words)];
  const seen = {
    killed: old.length,
    cameByItself,
    backAfterMs: backAt - killedAt,
    meanwhileDoneMs: doneMeanwhile === undefined ? null : doneMeanwhile - killedAt,
    afterwards,
    inARequest: all.map((words) => model.requests.some((each) => reads(each, words))),
    standing: all.map((words) => standingOf(raw, host, words).inTheConversation),
  };
  record(join(host.dir, "server-comes-back.jsonl"), { at: Date.now(), ...seen });
  if (cameByItself)
    throw new Refusal(`A server came back by itself: ${JSON.stringify(seen)}`);
  assert(
    seen.inARequest.every(Boolean) && seen.standing.every((times) => times === 1),
    `Not each message shows once after the server came back: ${JSON.stringify(seen)}`
  );
  assert(
    doneMeanwhile !== undefined && afterwards.every(({ doneAfterMs }) => doneAfterMs !== null),
    `A message never counted after the server came back: ${JSON.stringify(seen)}`
  );
}

/** The host waits this long for the mod's word on a message, and a real compaction often takes longer. */
""")
t = one(t, """export async function claudeInALongCompaction(
""", """export async function claudeServerComesBack(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await serverComesBack(scenarios, dir);
}

export async function claudeInALongCompaction(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "long-compaction", placement: ["local"] },
""", """  { case: "handled", name: "long-compaction", placement: ["local"] },
  { case: "handled", name: "server-comes-back", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "long-compaction": claudeInALongCompaction,
""", """      "long-compaction": claudeInALongCompaction,
      "server-comes-back": claudeServerComesBack,
""")
n9[LB + f] = one(t, """  claudeInALongCompaction,
""", """  claudeInALongCompaction,
  claudeServerComesBack,
""")
