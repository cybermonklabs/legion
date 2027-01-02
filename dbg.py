p="packages/envoy-client/src/host/session-transport.test.ts"; s=open(p).read()
a='''  const onRelay = async (world: World): Promise<Desk> => {
'''
assert s.count(a)==1
s=s.replace(a,'''  test.each([
    [false, false, false],
    [true, false, false],
    [false, true, false],
    [false, false, true],
    [true, true, false],
    [true, true, true],
  ])("DBGROW person %s save %s project %s", async (isPerson, saves, hasProject) => {
    const world = new World(follows());
    world.hasQueue = true;
    world.isBusy = true;
    const desk = new Desk(world);
    await desk.start();
    const { host } = desk.library.options;
    if (saves)
      await host.save(news({ projectRecord: encodeProjectRecord({ losses: [], projects: ["ACME"] }) }));
    const words: unknown[] = [];
    const mail = { handled_elsewhere: "yes", ...(hasProject ? { origin_project: "ACME" } : {}) } as const;
    for (let index = 10; index < 15; index += 1) {
      const id = `m-${index}`;
      const item = isPerson
        ? personsMessage(id, `words ${id}`, { mail }, { post: postOf(id) })
        : message(id, `words ${id}`, { mail });
      const given = host.give({ ...item, answer: (word: unknown) => void words.push(word) } as SessionGiven);
      void Promise.resolve(given).catch((error: unknown) => console.log("DBG threw", String(error)));
    }
    await world.settle();
    const { owed } = await world.view();
    console.log("DBG", isPerson, saves, hasProject, JSON.stringify(words), owed.length, JSON.stringify(world.logged), JSON.stringify(world.read));
    await desk.transport.close();
    console.log("DBG after", (await world.view()).owed.length, JSON.stringify(words));
  });

'''+a)
open(p,"w").write(s)
