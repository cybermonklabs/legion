
p="packages/envoy-client/src/host/session-transport.test.ts"; s=open(p).read()
a="""    await world.settle();
    await desk.transport.close();
    return world;
  };
"""
assert s.count(a)==1
s=s.replace(a,"""    await world.settle();
    console.log("DBG saved", JSON.stringify((await world.view()).owed.map((o) => [o.messageId, o.debt.kind, o.identity])), JSON.stringify(world.logged), JSON.stringify(world.read));
    await desk.transport.close();
    console.log("DBG closed", (await world.view()).owed.length, JSON.stringify(world.logged));
    return world;
  };
""")
a="""    desk.path = "legacy";
    await desk.start();
    return desk;
"""
assert s.count(a)==1
s=s.replace(a,"""    desk.path = "legacy";
    await desk.start();
    console.log("DBG relay", (await world.view()).owed.length, JSON.stringify(world.logged), JSON.stringify(world.read), world.isBusy);
    return desk;
""")
open(p,"w").write(s)
