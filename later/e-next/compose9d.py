# Repairs after the first runs of driver-9.
f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      requests: async () => this.model.requests.map(({ input }) => JSON.stringify(input.messages)),
      rows: async () =>
        matching(await host.stored("transcript"), host.id, "").map((row) => ({
''', '''      requests: async () =>
        this.model.requests
          .filter(({ input }) => (input.tools ?? []).length > 0)
          .map(({ input }) => JSON.stringify(input.messages)),
      rows: async () =>
        matching(await host.stored("transcript"), host.id, "").map((row) => ({
''')
t = one(t, '''      ...(isTerminal ? {} : { isCard: true }),
      ...(isTerminal && storesNotesLate(this.rig.claudeVersion) ? { storesLate: true } : {}),
''', '''      ...(isTerminal ? {} : { isCard: true }),
      ...(!isTerminal || storesNotesLate(this.rig.claudeVersion) ? { storesLate: true } : {}),
''')
n9[LB + f] = t

f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''    model.hold(question);
    await relay.offers(own.id, "btw");
    const { id: questionId } = await relay.person(own.id, question, "btw");
    const isAsked = ({ input }: Json): boolean => lastWords({ input }).includes(question);
    await until("the side question to reach the model", () =>
      model.requests.some(isAsked) ? true : undefined
    );
    await save("both-wait");
    await other.escapeTurn();
    model.release(mark);
    cards.release();
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(other);
    await save("before-the-switch");
''', '''    model.hold(question);
    await relay.offers(own.id, "btw");
    const isAsked = ({ input }: Json): boolean => lastWords({ input }).includes(question);
    const ask = async (): Promise<string> => {
      const { id } = await relay.person(own.id, question, "btw");
      await until("the side question to reach the model", () =>
        model.requests.some(isAsked) ? true : undefined
      );
      return id;
    };
    // Claude Code forks no conversation while a prompt waits in a hook.
    const askedInTheTurn = isAtItsStart ? undefined : await ask();
    await save("both-wait");
    await other.escapeTurn();
    model.release(mark);
    cards.release();
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(other);
    const questionId = askedInTheTurn ?? (await ask());
    await save("before-the-switch");
''')
n9[LB + f] = t

# The held product also stops a person's message before it goes to the bridge.
def with_bridge_hold(held_commit):
    p = "packages/claude-envoy/src/recorded-user-turns.ts"
    text = one(show(held_commit, p), '''              if (options.inbox !== undefined) {
                start()
                const sending = options.inbox({
''', '''              if (options.inbox !== undefined) {
                start()
                await hostRecordsProof("hand-over", { binding: runtime.binding, identity })
                const sending = options.inbox({
''')
    return compose(held_commit, {p: text}, "test(e2e): the hold before a person's message goes to the bridge").strip()
