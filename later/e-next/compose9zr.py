
def both_open(tree, D8):
    """Two terminals have one conversation open, and a person sends commands that run for a while. No build holds anything."""
    p=LB+"host-records-claude-two-terminals.ts"
    t=tree[p]
    t=t+"""
/** How long each command of a person runs. */
const RUNS_FOR_MS = [0, 2_000, 10_000] as const;

/**
 * One conversation is open in two terminals, and nobody kills anything. A person sends a command, which runs for a while.
 * It runs once, and the person reads one result, which says what it printed.
 */
export async function claudeTwoTerminalsOpen(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "Two bridges on one conversation are no case of this row");
  const { model, relay, rig } = scenarios;
  const commands = RUNS_FOR_MS.map((runsForMs) => ({ runsForMs, mark: randomUUID() }));
  const files = Object.fromEntries(
    commands.map(({ mark }) => [
      `config/commands/hr-open-${mark}.md`,
      `---\\ndescription: Count a command of the two terminals.\\nallowed-tools: Bash\\n---\\n!\\`${model.command(mark)}\\`\\n`,
    ])
  );
  const host = scenarios.host(join(dir, "first"), true);
  Object.assign(host.files, files);
  await host.start();
  await handled(scenarios, host, "with-one-terminal");
  const beside: Host = scenarios.host(join(dir, "beside"), true, host.id, undefined, host.root);
  beside.isBeside = true;
  Object.assign(beside.files, files);
  await beside.start(true, rig.plugin, false);
  await Bun.sleep(QUIET_MS);
  const all: Json[] = [];
  for (const { runsForMs, mark } of commands) {
    const name = `hr-open-${mark}`;
    if (runsForMs > 0) model.holdShell(mark);
    const floor = relay.deliveries.length;
    const { id } = await relay.person(host.id, `/${name}`, "steer");
    const copies = (): number =>
      relay.deliveries.slice(floor).filter(({ data }) => data.includes(name)).length;
    try {
      await orRefuse(`The command of ${runsForMs} ms did not start`, () => model.ran(mark) > 0);
      await Bun.sleep(runsForMs);
    } finally {
      model.release(mark);
    }
    await Bun.sleep(QUIET_MS);
    const [attempt] = await host.dispatchSql(
      `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
    );
    all.push({
      runsForMs,
      id,
      ran: model.ran(mark),
      copies: copies(),
      outcome: attempt?.command_outcome ?? null,
      replies: await relay.repliesTo(id),
    });
  }
  record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), all });
  await host.capture("after-the-commands");
  for (const seen of all) {
    const results = (seen.replies as string[]).filter((reply) => !STILL_RUNNING.test(reply));
    assert(
      seen.ran === 1 && seen.outcome === "ran" && results.length === 1 && !NOT_KNOWN.test(results[0]!),
      `The person did not read the one result of a command: ${JSON.stringify(all)}`
    );
  }
}
"""
    tree[p]=t
    o=LB+"host-records-options.ts"; t=tree[o]
    t=one(t,"""  { case: "handled", name: "two-terminals-one-command", placement: ["local"] },
""","""  { case: "handled", name: "two-terminals-one-command", placement: ["local"] },
  { case: "handled", name: "two-terminals-open", placement: ["local"] },
""")
    tree[o]=t
    s=LB+"host-records-scenarios.ts"; t=tree[s]
    t=one(t,"import { claudeTwoTerminals } from","import { claudeTwoTerminals, claudeTwoTerminalsOpen } from")
    t=one(t,"""      "two-terminals-one-command": claudeTwoTerminals,
""","""      "two-terminals-one-command": claudeTwoTerminals,
      "two-terminals-open": claudeTwoTerminalsOpen,
""")
    tree[s]=t
