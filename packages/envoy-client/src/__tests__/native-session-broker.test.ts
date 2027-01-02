import { expect, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { type CanonicalScope, decodeSessionListRequest } from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { brokerSignIn } from "../native/broker-sign-in";
import { MailLinks } from "../native/mail-links";
import type { NatsToken } from "../nats-credential";

const key = await newDpopKey();

function rig() {
  const clock = new Timeline(1800000000000, 40);
  const hub = new MemoryHub(clock);
  let rights = rightsTo("ACME");
  let held: NatsToken | undefined;
  let trades = 0;
  let place: number | null = null;
  let beforeTrade: () => Promise<void> = async () => {};
  const dropped: string[] = [];
  const events: string[] = [];
  const signIn = brokerSignIn({
    env: {},
    session: SESSION,
    servers: { urls: ["nats://unused"], setting: "ENVOY_NATIVE_NATS_URL" },
    connectionName: "test",
    clock,
    warn: () => {},
    dial: async () => hub.connect(),
    tokens: {
      held: () => held,
      drop: (token) => {
        dropped.push(token.token.accessToken);
        if (held === token) held = undefined;
      },
      trade: async () => {
        if (held !== undefined) return held;
        const number = ++trades;
        await beforeTrade();
        const token: NatsToken = {
          session: SESSION,
          key,
          token: {
            accessToken: `token-${number}`,
            tokenType: "DPoP",
            expiresAt: new Date(Date.now() + 3600000),
            credentialId: "test",
            credentialExpiresAt: null,
            scope: "read",
            approveRequest: null,
            path: "",
            pathProblem: "",
            pathPlace: place,
            listDiffers: "",
            sends: "",
            authority: rights,
          },
        };
        held = token;
        return token;
      },
    },
  });
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    random: () => 0,
    presence: () => HUB_PRESENCE,
    log: () => {},
    signIn,
  });
  links.start({
    up: () => events.push("up"),
    down: () => events.push("down"),
    heartbeatUp: () => {},
    rightsEnd: () => events.push("rights-end"),
    rights: () => events.push("rights"),
    noRights: () => {},
    push: () => {},
  });
  return {
    clock,
    hub,
    links,
    events,
    dropped,
    trades: () => trades,
    move: (to: number) => {
      place = to;
    },
    change: (next: CanonicalScope) => {
      rights = next;
    },
    gate: (run: () => Promise<void>) => {
      beforeTrade = run;
    },
  };
}

test("same-rights refresh asks for a fresh token without interrupting the connection", async () => {
  const r = rig();
  await r.clock.runUntil(r.clock.now());
  const gate = Promise.withResolvers<void>();
  r.gate(() => gate.promise);
  r.links.signInAgain(() => r.events.push("done"));
  await r.clock.runUntil(r.clock.now());
  expect(r.trades()).toBe(2);
  expect(r.dropped).toEqual(["token-1"]);
  expect(r.events).toEqual(["down", "up"]);
  expect(r.hub.connected).toBe(1);
  r.links.beat(false, () => {});
  expect(r.hub.published).toHaveLength(1);
  gate.resolve();
  await r.clock.runUntil(r.clock.now());
  expect(r.events).toEqual(["down", "up", "done"]);
  expect(r.hub.dials).toBe(1);
  r.links.close();
});

test("other rights replace the connection before a forced sign-in answers", async () => {
  const r = rig();
  await r.clock.runUntil(r.clock.now());
  r.change(rightsTo("ACME", "OPS"));
  r.links.signInAgain(() => r.events.push("done"));
  await r.clock.runUntil(r.clock.now());
  expect(r.events).toEqual(["down", "up", "rights-end", "rights", "done"]);
  expect(r.trades()).toBe(2);
  expect(r.hub.connected).toBe(1);
  r.links.close();
});

test("a source without refresh finishes without dropping rights or redialling", async () => {
  const clock = new Timeline(0, 20);
  const hub = new MemoryHub(clock);
  const events: string[] = [];
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    presence: () => HUB_PRESENCE,
    log: () => {},
    signIn: async () => ({
      connection: hub.connect(),
      rights: rightsTo("ACME"),
      current: () => true,
    }),
  });
  links.start({
    up: () => events.push("up"),
    down: () => events.push("down"),
    heartbeatUp: () => {},
    rightsEnd: () => events.push("rights-end"),
    rights: () => events.push("rights"),
    noRights: () => {},
    push: () => {},
  });
  await clock.runUntil(0);
  links.signInAgain(() => events.push("done"));
  await clock.runUntil(0);
  expect(events).toEqual(["down", "up", "done"]);
  expect(hub.dials).toBe(1);
  links.close();
});

test("a start names the newest move of the present token, and none where the token names none", async () => {
  const r = rig();
  const asked = async () => {
    r.links.ask(
      {
        verb: "list",
        request: {
          start: true,
          base: null,
          add: [],
          remove: [],
          whole: false,
          saved: [],
          new_session: false,
        },
      },
      () => {},
      () => {}
    );
    await r.clock.runUntil(r.clock.now());
    const sent = r.hub.published.at(-1);
    const request = decodeSessionListRequest(sent?.data ?? "");
    return "path_change" in request ? request.path_change : undefined;
  };
  await r.clock.runUntil(r.clock.now());
  expect(await asked()).toBeUndefined();
  for (const to of [0, 7]) {
    r.move(to);
    r.links.signInAgain(() => r.events.push(`signed in after ${to}`));
    await r.clock.runUntil(r.clock.now());
    expect(r.events.at(-1)).toBe(`signed in after ${to}`);
    expect(await asked()).toBe(BigInt(to));
  }
  expect(r.hub.dials).toBe(1);
  r.links.close();
});
