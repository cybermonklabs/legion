
def cleared_soon(tree, D8):
    """How soon a session after `/clear` can be reached, by the time between the start of the program and the `/clear`."""
    p=LB+"host-records-claude-sessions.ts"
    t=tree.get(p) or G("show",f"{D8}:{p}")
    t=one(t,'import { existsSync, readdirSync, readFileSync, rmSync } from "node:fs";','import { existsSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";')
    t=t+"""
/** How long a session stays idle after its first turns, before the person types `/clear`. */
const IDLE_BEFORE_CLEAR_MS = [0, 1_500, 5_000, 15_000] as const;
const REACHED_WITHIN_MS = 30_000;
const LOOKS_FOR_MS = 400_000;

function filesUnder(root: string, wanted: RegExp): string[] {
  return (readdirSync(root, { recursive: true, withFileTypes: true }) as Json[])
    .filter((entry) => entry.isFile() && wanted.test(join(entry.parentPath, entry.name)))
    .map((entry) => join(entry.parentPath, entry.name));
}

/** A person types `/clear` soon after a session started. The session after it can be reached at once, as after a later `/clear`. */
export async function clearedSoon(scenarios: Scenarios, dir: string): Promise<void> {
  const all: Json[] = [];
  for (const idleMs of IDLE_BEFORE_CLEAR_MS) {
    const host = scenarios.host(join(dir, `idle-${idleMs}`), true);
    const startedAt = Date.now();
    await host.start();
    await handled(scenarios, host, "before-the-clear");
    await Bun.sleep(idleMs);
    const known = new Set(sessionsUnder(host.root));
    const clearedAt = Date.now();
    await host.prompt("/clear");
    await Bun.sleep(CLEAR_MS);
    await host.prompt(tag("typed-after-the-clear"));
    const nextId = await until("a session of its own after /clear", () =>
      sessionsUnder(host.root).find((session) => !known.has(session))
    );
    const isReached = async (id: string): Promise<boolean> =>
      (await fetch(`${scenarios.rig.listener}/v1/registry/${id}`)).ok;
    const notes = (): Json[] =>
      filesUnder(host.root, /\\/sessions\\/\\d+\\/session-id$/).map((file) => ({
        file: file.slice(host.root.length),
        id: readFileSync(file, "utf8").trim(),
        changedMs: statSync(file).mtimeMs - clearedAt,
      }));
    let reachedMs: number | null = null;
    let atThirty: Json | undefined;
    for (const end = clearedAt + LOOKS_FOR_MS; Date.now() < end; await Bun.sleep(100)) {
      if (await isReached(nextId)) {
        reachedMs = Date.now() - clearedAt;
        break;
      }
      if (atThirty === undefined && Date.now() - clearedAt > REACHED_WITHIN_MS)
        atThirty = { notes: notes(), isTheOldOneReached: await isReached(host.id) };
    }
    const seen = {
      idleMs,
      session: host.id,
      nextId,
      clearedAfterTheStartMs: clearedAt - startedAt,
      reachedMs,
      atThirty: atThirty ?? null,
      notes: notes(),
      isTheOldOneReached: await isReached(host.id),
      log: filesUnder(host.root, /mcp-logs/).flatMap((file) =>
        readFileSync(file, "utf8")
          .split("\\n")
          .filter((line) => /envoy/.test(line))
          .slice(-25)
      ),
    };
    all.push(seen);
    record(join(dir, "cleared-soon.jsonl"), { at: Date.now(), ...seen });
    await host.capture("after-the-clear");
    await host.kill();
  }
  assert(
    all.every(({ reachedMs }) => reachedMs !== null && reachedMs <= REACHED_WITHIN_MS),
    `A session after /clear could not be reached for a long time: ${JSON.stringify(all.map(({ idleMs, reachedMs }) => ({ idleMs, reachedMs })))}`
  );
}
"""
    tree[p]=t
    o=LB+"host-records-options.ts"; t=tree[o]
    t=one(t,"""  { case: "handled", name: "two-terminals-open", placement: ["local"] },
""","""  { case: "handled", name: "two-terminals-open", placement: ["local"] },
  { case: "follows", name: "cleared-soon", placement: ["local"] },
""")
    tree[o]=t
    s=LB+"host-records-scenarios.ts"; t=tree[s]
    t=one(t,"  clearedSession,\n","  clearedSession,\n  clearedSoon,\n")
    t=one(t,"""      "two-terminals-open": claudeTwoTerminalsOpen,
""","""      "two-terminals-open": claudeTwoTerminalsOpen,
      "cleared-soon": clearedSoon,
""")
    tree[s]=t
