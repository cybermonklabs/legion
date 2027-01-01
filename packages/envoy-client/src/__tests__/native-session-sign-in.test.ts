import { expect, test } from "bun:test";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import type { SignedIn } from "../native/mail-connection";
import { MailLinks } from "../native/mail-links";

function rig() {
  const clock = new Timeline(0, 30);
  const hub = new MemoryHub(clock);
  const events: string[] = [];
  const refreshes: {
    at: number;
    result: {
      promise: Promise<boolean>;
      resolve: (value: boolean) => void;
      reject: (error: unknown) => void;
    };
  }[] = [];
  let rights = rightsTo("ACME");
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    random: () => 0,
    presence: () => HUB_PRESENCE,
    log: () => {},
    signIn: async () => {
      const stated = rights;
      return {
        connection: hub.connect(),
        rights: stated,
        current: () => stated === rights,
        follow: () => () => {},
        refresh: async () => {
          const result = Promise.withResolvers<boolean>();
          refreshes.push({ at: clock.now(), result });
          return result.promise;
        },
      } satisfies SignedIn;
    },
  });
  links.start({
    up: () => events.push("up"),
    down: () => events.push("down"),
    rightsEnd: () => events.push("rights-end"),
    rights: () => events.push("rights"),
    noRights: () => events.push("no-rights"),
    heartbeatUp: () => {},
    push: () => {},
  });
  return {
    clock,
    hub,
    links,
    events,
    refreshes,
    rights: () => {
      rights = rightsTo("ACME", "OPS");
    },
  };
}

test("a caller during a token request requires the next token", async () => {
  const r = rig();
  await r.clock.runUntil(0);
  r.links.signInAgain(() => r.events.push("first"));
  expect(r.refreshes).toHaveLength(1);
  r.links.signInAgain(() => r.events.push("second"));
  r.links.signInAgain(() => r.events.push("third"));
  r.refreshes[0]?.result.resolve(true);
  await r.clock.runUntil(0);
  expect(r.events).toEqual(["down", "up", "first"]);
  expect(r.refreshes).toHaveLength(2);
  r.refreshes[1]?.result.resolve(true);
  await r.clock.runUntil(0);
  expect(r.events).toEqual(["down", "up", "first", "second", "third"]);
  expect(r.hub.dials).toBe(1);
  r.links.close();
});

test("changed rights end the old ones before the replacement stands", async () => {
  const r = rig();
  await r.clock.runUntil(0);
  r.links.signInAgain(() => r.events.push("done"));
  r.rights();
  r.refreshes[0]?.result.resolve(false);
  await r.clock.runUntil(0);
  expect(r.events).toEqual(["down", "up", "rights-end", "rights", "done"]);
  expect(r.hub.dials).toBe(2);
  expect(r.hub.connected).toBe(1);
  r.links.close();
});

test("refusal uses increasing pauses and a close drops the callbacks", async () => {
  const r = rig();
  await r.clock.runUntil(0);
  r.links.signInAgain(() => r.events.push("done"));
  r.refreshes[0]?.result.reject(new Error("refused"));
  await r.clock.runUntil(4999);
  expect(r.refreshes).toHaveLength(1);
  await r.clock.runUntil(5000);
  expect(r.refreshes).toHaveLength(2);
  r.refreshes[1]?.result.reject(new Error("refused"));
  await r.clock.runUntil(14999);
  expect(r.refreshes).toHaveLength(2);
  await r.clock.runUntil(15000);
  expect(r.refreshes).toHaveLength(3);
  r.links.close();
  r.refreshes[2]?.result.resolve(true);
  await r.clock.runUntil(15000);
  expect(r.events).not.toContain("done");
});
