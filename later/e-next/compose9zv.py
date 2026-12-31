
def registry_over_time(tree, D8):
    """Two open terminals: what the listener lists for the session, and each send that Dispatch refused."""
    p=LB+"host-records-claude-two-terminals.ts"; t=tree[p]
    t=one(t,"""  await handled(scenarios, host, "with-one-terminal");
""","""  await handled(scenarios, host, "with-one-terminal");
  const listed: Json[] = [];
  let isSampling = true;
  const sampling = (async () => {
    const last = new Map<string, string>();
    for (const end = Date.now() + 10 * 60_000; isSampling && Date.now() < end; await Bun.sleep(100))
      for (const query of ["", "?include=unresponsive,stopped"]) {
        const at = Date.now();
        const answer = await fetch(`${rig.listener}/v1/registry/${host.id}${query}`, {
          signal: AbortSignal.timeout(10_000),
        })
          .then(async (response) => {
            const entry = response.ok ? ((await response.json()) as Json) : {};
            return {
              status: response.status,
              state: entry.state,
              capabilities: entry.capabilities,
            };
          })
          .catch((error: unknown) => ({ failed: String(error) }));
        const now = JSON.stringify(answer);
        if (last.get(query) === now) continue;
        last.set(query, now);
        listed.push({ at, query, ...answer });
      }
  })();
  const besideAt = Date.now();
""")
    t=one(t,"""    const { id } = await relay.person(host.id, `/${name}`, "steer");
    const copies = (): number =>""","""    const refusals: Json[] = [];
    let sent: Json | undefined;
    for (const end = Date.now() + COMES_MS; sent === undefined && Date.now() < end; )
      sent = await relay.person(host.id, `/${name}`, "steer").catch(async (error: unknown) => {
        if (!String(error).includes("does not advertise")) throw error;
        refusals.push({ at: Date.now(), error: String(error).slice(0, 300) });
        await Bun.sleep(500);
        return undefined;
      });
    if (sent === undefined) {
      isSampling = false;
      await sampling;
      record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), besideAt, refusals, listed });
      assert.fail(`Dispatch refused each of ${refusals.length} sends of a command`);
    }
    const { id } = sent;
    const copies = (): number =>""")
    t=one(t,"    all.push({ runsForMs, id, mark, copies, outcomeOf });\n","    all.push({ runsForMs, id, mark, refusals, copies, outcomeOf });\n")
    t=one(t,"""  record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), all });
""","""  isSampling = false;
  await sampling;
  record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), besideAt, all, listed });
""")
    t=one(t,"""  if (all.every(({ pids }) => pids.length < 2))
""","""  assert(
    all.every(({ refusals }) => refusals.length === 0),
    `Dispatch refused a person's message while two terminals were open: ${JSON.stringify(all.map(({ refusals }) => refusals))}`
  );
  if (all.every(({ pids }) => pids.length < 2))
""")
    tree[p]=t
