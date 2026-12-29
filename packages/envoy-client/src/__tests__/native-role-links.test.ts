import { expect, test } from "bun:test";
import { setImmediate as nextTurn } from "node:timers/promises";
import {
  encodeHeartbeatAnswer,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { errors } from "@nats-io/nats-core";
import { Bench, REVIEWER, rightsTo, SESSION, TESTER } from "../../test/native/hub-bench";
import { type MemoryConnection, MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { MailLinks, openNativeMail, type SignedIn } from "../native/mail-links";

for (const failure of ["refused", "hanging", "dropped", "ended"] as const) {
  test(`P14: ${failure} dials are bounded and jitter their pauses for ten minutes`, async () => {
    const bench = new Bench();
    const attempts: number[] = [];
    let random = 0;
    let works = false;
    const program = bench.start({
      random: () => (random = (random + 0.37) % 1),
      signIn: async () => {
        attempts.push(bench.clock.now());
        const isTooOften = attempts.length > 100;
        if (!works && (failure === "refused" || isTooOften)) throw new Error("refused");
        if (!works && failure === "hanging") return Promise.withResolvers<SignedIn>().promise;
        const connection = bench.hub.connect();
        if (!works && failure === "dropped") await connection.close();
        if (!works && failure === "ended") bench.clock.setTimer(5, () => void connection.close());
        return {
          connection,
          rights: rightsTo("ACME"),
          current: () => true,
          follow: () => () => {},
        };
      },
    });
    await bench.run(600);
    expect(attempts.length).toBeGreaterThan(15);
    const gaps = attempts.slice(1).map((at, i) => at - (attempts[i] ?? at));
    const dial = failure === "hanging" ? 20000 : 0;
    expect(gaps.every((gap) => gap >= dial + 1000 && gap <= dial + 30000)).toBe(true);
    const upper = gaps.filter((gap) => gap >= dial + 15000).map((gap) => Math.round(gap));
    expect(new Set(upper).size).toBeGreaterThan(2);
    expect(bench.said.filter((word) => word === "reviewer silent")).toHaveLength(1);
    expect(bench.logged.filter((line) => line.startsWith("error: role reviewer"))).toHaveLength(1);
    works = true;
    await bench.run(51);
    expect(bench.service.seen[0]).toBe("heartbeat");
    expect(bench.said).toContain("reviewer held");
    program.crash();
  });
}

test("rule 14: start reports down before the first sign-in", () => {
  const events: string[] = [];
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    signIn: () => {
      events.push("dial");
      return Promise.withResolvers<SignedIn>().promise;
    },
    presence: () => {
      throw new Error("no connection");
    },
    log: () => {},
  });
  links.start({
    up: () => {},
    down: () => events.push("down"),
    heartbeatUp: () => {},
    rightsEnd: () => {},
    rights: () => {},
    noRights: () => {},
    push: () => {},
  });
  expect(events).toEqual(["down", "dial"]);
  links.close();
});

test("P14: losing an idle connection starts the role's silence interval", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  program.break();
  await bench.run(600);
  expect(bench.said.filter((word) => word === "reviewer silent")).toHaveLength(1);
  program.comeBack();
  await bench.run(1);
  expect(bench.askedAt("heartbeat").at(-1)).toBeLessThan(602);
  expect(bench.said).toContain("reviewer answers");
  program.crash();
});

test("rule 3: a message whose delivery the written presence does not name is refused", async () => {
  const bench = new Bench();
  bench.presence = { capabilities: ["steer"] };
  const program = bench.start();
  await bench.run(1);
  bench.presence = { capabilities: ["steer", "aside"] };
  bench.service.store("before", { payload: '{"delivery":{"mode":"aside"}}' });
  bench.service.store("plain", { payload: '{"delivery":{"mode":"steer"}}' });
  await bench.run(1);
  expect(bench.said).toEqual(["reviewer held", "plain"]);
  expect(bench.asked("refuse", "receipt").sort()).toEqual(["receipt", "refuse"]);
  await bench.run(90);
  bench.service.store("after", { payload: '{"delivery":{"mode":"aside"}}' });
  await bench.run(1);
  expect(bench.said.at(-1)).toBe("after");
  program.crash();
});

test("P7: heartbeat is sent before claims without waiting for its answer", async () => {
  const bench = new Bench();
  bench.service.isSilentTo = (verb) => verb === "heartbeat";
  const program = bench.start({ roles: [REVIEWER, TESTER] });
  bench.service.store("first");
  await bench.run(600);
  expect(bench.service.seen.slice(0, 3)).toEqual(["heartbeat", "claim", "claim"]);
  expect(bench.service.waiting()).toBe(0);
  expect(bench.said).toContain("presence-silent");
  expect(bench.said.filter((word) => word.endsWith(" held"))).toHaveLength(2);
  program.crash();
});

test("P3: a reconnect sends heartbeat first and repeats the role calls once", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  bench.service.store("before");
  await bench.run(1);
  bench.forgetAsked();
  program.break();
  await bench.run(1);
  program.comeBack();
  bench.service.store("after");
  await bench.run(1);
  expect(bench.asked()[0]).toBe("heartbeat");
  expect(bench.asked("claim")).toHaveLength(1);
  expect(bench.said).toEqual(["reviewer held", "before", "after"]);
  program.crash();
});

test("P1: a push for an older epoch and a listener frame do not start a read", async () => {
  const bench = new Bench();
  const program = bench.start({
    roles: [REVIEWER, { ...REVIEWER, project: "OPS" }],
    rights: rightsTo("ACME", "OPS"),
  });
  await bench.run(1);
  bench.forgetAsked();
  bench.service.push("reviewer", "ACME", 1n);
  bench.service.push("reviewer", "ACME", undefined, { "Nats-Stream": "ENVOY_NOTIFICATIONS" });
  await bench.run(1);
  expect(bench.asked("catchup")).toEqual([]);
  bench.service.store("second project", { project: "OPS" });
  await bench.run(1);
  expect(bench.said).toContain("second project");
  expect(bench.asked("catchup")).toHaveLength(1);
  program.crash();
});

test("A3 and A4: new rights use their own subjects and authority and close the old connection", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  bench.service.store("hidden", { about: "OPS" });
  await bench.run(1);
  expect(bench.service.waiting()).toBe(1);
  program.signInAgain(rightsTo("ACME", "OPS"));
  await bench.run(1);
  expect(bench.said).toEqual(["reviewer held", "hidden"]);
  expect(bench.service.faults).toEqual([]);
  expect(bench.hub.connected).toBe(2);
  program.crash();
});

test("A10: rights changed during a dial discard that connection before any call", async () => {
  const bench = new Bench();
  const first = Promise.withResolvers<SignedIn>();
  const stale = bench.hub.connect();
  let calls = 0;
  const program = bench.start({
    signIn: async () => {
      calls += 1;
      if (calls === 1) return first.promise;
      return {
        connection: bench.hub.connect(),
        rights: rightsTo("ACME", "OPS"),
        current: () => true,
        follow: () => () => {},
      };
    },
  });
  await bench.run(1);
  first.resolve({
    connection: stale,
    rights: rightsTo("ACME"),
    current: () => false,
    follow: () => () => {},
  });
  await bench.run(1);
  expect(stale.isClosed()).toBe(true);
  expect(calls).toBe(2);
  const oldContext = tokenAnswerContextId(rightsTo("ACME"), SESSION);
  expect(bench.hub.published.some(({ subject }) => subject.includes(oldContext))).toBe(false);
  expect(bench.said).toContain("reviewer held");
  program.crash();
});

test("A11: an old connection keeps heartbeats while the new sign-in hangs", async () => {
  const bench = new Bench();
  const pending = Promise.withResolvers<SignedIn>();
  let changed = () => {};
  let calls = 0;
  const old = bench.hub.connect();
  const program = bench.start({
    signIn: async () => {
      calls += 1;
      if (calls > 1) return pending.promise;
      return {
        connection: old,
        rights: rightsTo("ACME"),
        current: () => true,
        follow: (tell) => {
          changed = tell;
          return () => {};
        },
      };
    },
  });
  await bench.run(1);
  changed();
  old.break();
  await bench.run(1);
  old.comeBack();
  await bench.run(300);
  expect(bench.service.presences.length).toBeGreaterThan(3);
  expect(bench.service.isLive(SESSION, "process-1")).toBe(true);
  expect(bench.said).toContain("reviewer silent");
  program.crash();
});

test("A11: an old connection that closes during the dial for new rights brings no second dial", async () => {
  const bench = new Bench();
  const pending = Promise.withResolvers<SignedIn>();
  let changed = () => {};
  let calls = 0;
  const old = bench.hub.connect();
  const signed = (connection: SignedIn["connection"], ...projects: string[]): SignedIn => ({
    connection,
    rights: rightsTo(...projects),
    current: () => true,
    follow: (tell) => {
      changed = tell;
      return () => {};
    },
  });
  const program = bench.start({
    signIn: async () => (++calls === 2 ? pending.promise : signed(old, "ACME")),
  });
  await bench.run(1);
  changed();
  await bench.run(1);
  await old.close();
  await bench.run(1);
  pending.resolve(signed(bench.hub.connect(), "ACME", "OPS"));
  await bench.run(60);
  expect(calls).toBe(2);
  program.crash();
});

test("A5: missing rights send no heartbeat or role call and tell the host once", async () => {
  const bench = new Bench();
  const program = bench.start({ rights: "none" });
  await bench.run(600);
  expect(bench.said).toEqual(["no-rights"]);
  expect(bench.service.seen).toEqual([]);
  program.crash();
});

test("A5: a later token that states rights begins the roles, with no dial until then", async () => {
  const bench = new Bench();
  const program = bench.start({ rights: "none" });
  await bench.run(24 * 3600);
  expect(bench.hub.dials).toBe(2);
  expect(bench.said).toEqual(["no-rights"]);
  program.signInAgain(rightsTo("ACME"));
  await bench.run(1);
  expect(bench.said).toEqual(["no-rights", "reviewer held"]);
  expect(bench.hub.dials).toBe(3);
  expect(bench.hub.connected).toBe(2);
  program.crash();
});

test("A5: a renewed token without rights stops the roles until the next one states them", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  for (const _ of [1, 2]) {
    program.signInAgain(undefined);
    await bench.run(600);
    bench.forgetAsked();
    await bench.run(600);
    expect(bench.asked()).toEqual([]);
    program.signInAgain(rightsTo("ACME"));
    await bench.run(1);
    bench.service.store("back");
    await bench.run(1);
    expect(bench.said.at(-1)).toBe("back");
  }
  expect(bench.said.filter((word) => word === "no-rights")).toHaveLength(2);
  expect(bench.hub.connected).toBe(2);
  program.crash();
});

test("A5: a lost connection without rights is dialed again, and the host hears it once", async () => {
  const bench = new Bench();
  const dials: { readonly at: number; readonly connection: SignedIn["connection"] }[] = [];
  let rights: SignedIn["rights"];
  const program = bench.start({
    signIn: async () => {
      const connection = bench.hub.connect();
      dials.push({ at: bench.clock.now(), connection });
      return { connection, rights, current: () => true, follow: () => () => {} };
    },
  });
  for (let i = 0; i < 5; i += 1) {
    await bench.run(0);
    await dials.at(-1)?.connection.close();
    await bench.run(31);
  }
  expect(dials).toHaveLength(6);
  expect(bench.said).toEqual(["no-rights"]);
  rights = rightsTo("ACME");
  await dials.at(-1)?.connection.close();
  await bench.run(31);
  expect(bench.said).toEqual(["no-rights", "reviewer held"]);
  program.crash();
});

test("A5: the end closes a connection without rights, and a sign-in that can never state them", async () => {
  const bench = new Bench();
  const program = bench.start({ rights: "none" });
  await bench.run(1);
  expect(bench.hub.connected).toBe(2);
  program.crash();
  await bench.run(1);
  expect(bench.hub.connected).toBe(1);

  const fromFile = new Bench();
  const other = fromFile.start({
    signIn: async () => ({
      connection: fromFile.hub.connect(),
      rights: undefined,
      current: () => true,
    }),
  });
  await fromFile.run(600);
  expect(fromFile.hub.dials).toBe(2);
  expect(fromFile.hub.connected).toBe(1);
  other.crash();
});

test("rule 14: a reply naming another heartbeat request confirms nothing", async () => {
  const bench = new Bench();
  bench.service.instead = (verb) =>
    verb === "heartbeat"
      ? encodeHeartbeatAnswer({ request_id: "0".repeat(32), result: { presence: "stands" } })
      : undefined;
  const program = bench.start();
  await bench.run(25);
  expect(bench.asked("heartbeat").length).toBeGreaterThan(1);
  const context = tokenAnswerContextId(rightsTo("ACME"), SESSION);
  expect(
    bench.hub.published.some(({ subject }) =>
      subject.startsWith(`${sessionServiceReplyPrefix(SESSION, context)}.`)
    )
  ).toBe(true);
  program.crash();
});

test("P15: a changed title and directory keep heartbeats and role mail running", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  bench.presence = { title: `secret\n${"😀".repeat(300)}`, dir: "é".repeat(3000) };
  await bench.run(91);
  bench.service.store("still here");
  await bench.run(1);
  expect(bench.service.presences.at(-1)?.title).toBe(`secret ${"😀".repeat(254)}`);
  expect(bench.service.presences.at(-1)?.dir.length).toBe(2048);
  expect(bench.said).toEqual(["reviewer held", "still here"]);
  expect(bench.logged).toHaveLength(2);
  expect(bench.logged.join(" ")).not.toContain("secret");
  program.crash();
});

test("E1: end goes last without releasing wanted roles", async () => {
  const bench = new Bench();
  const program = bench.start();
  await bench.run(1);
  const close = program.mail.close();
  await bench.run(11);
  await close;
  expect(bench.service.seen.at(-1)).toBe("end");
  expect(bench.service.seen).not.toContain("release");
  expect(bench.hub.connected).toBe(1);
});

test("rule 14: capabilities describe only the presence actually written", async () => {
  const clock = new Timeline(0, 20);
  const hub = new MemoryHub(clock);
  let presence = HUB_PRESENCE;
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    log: () => {},
    presence: () => presence,
    signIn: async () => ({
      connection: hub.connect(),
      rights: rightsTo("ACME"),
      current: () => true,
      follow: () => () => {},
    }),
  });
  expect(links.capabilities()).toEqual([]);
  links.start({
    up: () => {},
    down: () => {},
    heartbeatUp: () => {},
    rightsEnd: () => {},
    rights: () => {},
    noRights: () => {},
    push: () => {},
  });
  await clock.runUntil(0);
  links.beat(false, () => {});
  expect(links.capabilities()).toEqual(["ordinary"]);
  presence = { ...presence, capabilities: ["connected-only"] };
  expect(links.capabilities()).toEqual(["ordinary"]);
  links.beat(false, () => {});
  expect(links.capabilities()).toEqual(["connected-only"]);
  presence = { ...presence, client_instance_id: "x".repeat(1025), capabilities: [] };
  links.beat(false, () => {});
  expect(links.capabilities()).toEqual(["connected-only"]);
  links.close();
});

test("P14: a logger that throws and a sign-in that throws at once stop no later dial", async () => {
  const bench = new Bench();
  const lost: unknown[] = [];
  const hear = (reason: unknown) => lost.push(reason);
  process.on("unhandledRejection", hear);
  let dials = 0;
  bench.onLog = () => {
    throw new Error("the log is full");
  };
  bench.presence = { title: "\n" };
  const program = bench.start({
    signIn: () => {
      dials += 1;
      if (dials < 5) throw new Error("no sign-in");
      return Promise.resolve({
        connection: bench.hub.connect(),
        rights: rightsTo("ACME"),
        current: () => true,
        follow: () => () => {},
      });
    },
  });
  await bench.run(120);
  await nextTurn();
  process.off("unhandledRejection", hear);
  expect(dials).toBe(5);
  expect(bench.said).toEqual(["reviewer held"]);
  expect(bench.service.presences.at(-1)?.title).toBe(" ");
  expect(lost).toEqual([]);
  program.crash();
});

for (const isFirst of [true, false]) {
  test(`A10: rights that end while the token is taken up are never used, ${isFirst ? "at the start" : "beside an old connection"}`, async () => {
    const bench = new Bench();
    const connections: SignedIn["connection"][] = [];
    const stopped: number[] = [];
    const next = Promise.withResolvers<void>();
    let changed = () => {};
    const program = bench.start({
      signIn: async () => {
        const dial = connections.length + (isFirst ? 1 : 0);
        if (dial === 2) await next.promise;
        const connection = bench.hub.connect();
        connections.push(connection);
        return {
          connection,
          rights: rightsTo("ACME", `P${dial}`),
          current: () => true,
          follow: (tell) => {
            changed = tell;
            if (dial === 1) tell();
            return () => stopped.push(dial);
          },
        };
      },
    });
    await bench.run(1);
    if (!isFirst) changed();
    const refused = tokenAnswerContextId(rightsTo("ACME", "P1"), SESSION);
    await bench.run(100);
    expect(bench.hub.published.some(({ subject }) => subject.includes(refused))).toBe(false);
    expect(connections.map((connection) => connection.isClosed())).toEqual(
      isFirst ? [true] : [false, true]
    );
    expect(stopped).toEqual([1]);
    expect(bench.service.isLive(SESSION, "process-1")).toBe(!isFirst);
    next.resolve();
    await bench.run(1);
    expect(bench.said.at(-1)).toBe("reviewer held");
    expect(bench.hub.connected).toBe(2);
    program.crash();
    expect(bench.hub.connected).toBe(1);
  });
}

test("E1: a program that ends while the token is taken up leaves no connection and no renewal", async () => {
  const bench = new Bench();
  let stopped = 0;
  const program = bench.start({
    signIn: async () => ({
      connection: bench.hub.connect(),
      rights: rightsTo("ACME"),
      current: () => true,
      follow: () => {
        program.crash();
        return () => {
          stopped += 1;
        };
      },
    }),
  });
  await bench.run(60);
  expect(bench.hub.dials).toBe(2);
  expect(bench.hub.connected).toBe(1);
  expect(stopped).toBe(1);
  expect(bench.hub.published).toEqual([]);
});

for (const next of ["the same rights", "no rights"] as const) {
  test(`E1: an end inside the word that the old connection is gone is the last word, with ${next}`, async () => {
    const clock = new Timeline(0, 20);
    const hub = new MemoryHub(clock);
    const words: string[] = [];
    let changed = () => {};
    const links = new MailLinks({
      session: SESSION,
      process: "p1",
      clock,
      log: () => {},
      presence: () => HUB_PRESENCE,
      signIn: async () => ({
        connection: hub.connect(),
        rights: hub.dials === 2 && next === "no rights" ? undefined : rightsTo("ACME"),
        current: () => true,
        follow: (tell) => {
          changed = tell;
          return () => {};
        },
      }),
    });
    const word = (name: string) => () => words.push(name);
    links.start({
      up: word("up"),
      heartbeatUp: word("heartbeatUp"),
      down: () => {
        words.push("down");
        if (words.length > 1) links.close();
      },
      rightsEnd: word("rightsEnd"),
      rights: word("rights"),
      noRights: word("noRights"),
      push: () => {},
    });
    await clock.runUntil(10);
    changed();
    await clock.runUntil(20);
    expect(words).toEqual(["down", "up", "rightsEnd", "down"]);
    expect(hub.connected).toBe(0);
  });
}

test("E1: a renewal that throws at its end keeps no connection open", async () => {
  const bench = new Bench();
  let changed = () => {};
  const program = bench.start({
    signIn: async () => ({
      connection: bench.hub.connect(),
      rights: rightsTo("ACME", `P${bench.hub.dials}`),
      current: () => true,
      follow: (tell) => {
        changed = tell;
        return () => {
          throw new Error("the renewal has gone");
        };
      },
    }),
  });
  await bench.run(1);
  changed();
  await bench.run(1);
  expect(bench.hub.dials).toBe(3);
  expect(bench.hub.connected).toBe(2);
  program.crash();
  expect(bench.hub.connected).toBe(1);
});

test("A10: rights that end inside the word that the old connection is gone bring no role call", async () => {
  const clock = new Timeline(0, 20);
  const hub = new MemoryHub(clock);
  const words: string[] = [];
  const next = Promise.withResolvers<SignedIn>();
  let changed = () => {};
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    log: () => {},
    presence: () => HUB_PRESENCE,
    signIn: async () => {
      if (hub.dials === 2) return next.promise;
      return {
        connection: hub.connect(),
        rights: rightsTo("ACME"),
        current: () => true,
        follow: (tell) => {
          changed = tell;
          return () => {};
        },
      };
    },
  });
  const word = (name: string) => () => words.push(name);
  links.start({
    up: word("up"),
    heartbeatUp: word("heartbeatUp"),
    down: () => {
      words.push("down");
      if (words.length > 1) changed();
    },
    rightsEnd: word("rightsEnd"),
    rights: word("rights"),
    noRights: word("noRights"),
    push: () => {},
  });
  await clock.runUntil(10);
  changed();
  await clock.runUntil(20);
  expect(words).toEqual(["down", "up", "rightsEnd", "down", "rightsEnd", "heartbeatUp"]);
  links.close();
});

test("P14: no line of the log holds what a server sent back", async () => {
  const bench = new Bench();
  const reflected = 'CONNECT {"auth_token":"canary"}';
  let connection: MemoryConnection | undefined;
  const program = bench.start({
    signIn: async () => {
      if (bench.hub.dials < 2) {
        bench.hub.dials += 1;
        throw new errors.AuthorizationError(reflected);
      }
      const made = bench.hub.connect();
      connection = made;
      return { connection: made, rights: rightsTo("ACME"), current: () => true };
    },
  });
  await bench.run(5);
  connection?.report(new errors.ProtocolError(reflected));
  connection?.report(new errors.PermissionViolationError(reflected, "publish", reflected));
  await bench.run(1);
  bench.service.instead = (verb) =>
    verb === "catchup"
      ? JSON.stringify({ protocol: 1, result: "claim_again", [`\n${reflected}`]: reflected })
      : undefined;
  bench.service.store("m1");
  await bench.run(1);
  expect(bench.logged).toEqual([
    "warn: the session has no connection for its roles, and dials again: the server refused the connection (its text is withheld)",
    "warn: the role connection has an error: the server refused the connection (its text is withheld)",
    "warn: the role connection has an error: the server refused a permission (its text is withheld)",
    "warn: the answer to a catchup cannot be read: Error (message withheld)",
  ]);
  program.crash();
});

test("P14: an attempt that fails on an open connection closes it", async () => {
  const clock = new Timeline(0, 20);
  const hub = new MemoryHub(clock);
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    log: () => {},
    presence: () => HUB_PRESENCE,
    signIn: async () => ({
      connection: hub.connect(),
      rights: rightsTo("ACME"),
      current: () => true,
      follow: () => {
        throw new Error("the token cannot be followed");
      },
    }),
  });
  links.start({
    up: () => {},
    down: () => {},
    heartbeatUp: () => {},
    rightsEnd: () => {},
    rights: () => {},
    noRights: () => {},
    push: () => {},
  });
  await clock.runUntil(600_000);
  expect(hub.dials).toBeGreaterThan(15);
  expect(hub.connected).toBe(0);
  links.close();
});

test("P15: a session id that no native session can have is refused before a dial", () => {
  let dials = 0;
  const open = () =>
    openNativeMail({
      session: "a.b",
      process: "p1",
      host: { give: () => {}, tell: () => {}, tellSession: () => {} },
      log: () => {},
      presence: () => HUB_PRESENCE,
      signIn: () => {
        dials += 1;
        return Promise.withResolvers<SignedIn>().promise;
      },
    });
  expect(open).toThrow("a.b");
  expect(dials).toBe(0);
});

test("P14: a timed-out dial that completes later is closed without publishing", async () => {
  const bench = new Bench();
  const late = Promise.withResolvers<SignedIn>();
  const stale = bench.hub.connect();
  const program = bench.start({ signIn: () => late.promise });
  await bench.run(21);
  late.resolve({
    connection: stale,
    rights: rightsTo("ACME"),
    current: () => true,
    follow: () => () => {},
  });
  await bench.run(1);
  expect(stale.isClosed()).toBe(true);
  expect(bench.service.seen).toEqual([]);
  program.crash();
});

test("rule 14: refused reply subscriptions are restored on reconnect", async () => {
  const bench = new Bench();
  bench.hub.refuses = (subject) => subject.includes(".catchup.");
  const program = bench.start();
  await bench.run(130);
  expect(bench.said).toContain("presence-silent");
  bench.hub.refuses = () => false;
  program.break();
  await bench.run(1);
  program.comeBack();
  await bench.run(1);
  expect(bench.said).toContain("presence-answers");
  program.crash();
});
