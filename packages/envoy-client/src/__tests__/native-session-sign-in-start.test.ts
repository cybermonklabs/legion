import { expect, test } from "bun:test";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import type { SignedIn } from "../native/mail-connection";
import { MailLinks } from "../native/mail-links";

test("a caller during the initial token request waits for a later token", async () => {
  const clock = new Timeline(0, 30);
  const hub = new MemoryHub(clock);
  const signingIn = Promise.withResolvers<SignedIn>();
  const refreshed = Promise.withResolvers<boolean>();
  let refreshes = 0;
  let done = false;
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    presence: () => HUB_PRESENCE,
    log: () => {},
    signIn: () => signingIn.promise,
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
  links.signInAgain(() => {
    done = true;
  });
  await clock.runUntil(0);
  expect(done).toBe(false);
  signingIn.resolve({
    connection: hub.connect(),
    rights: rightsTo("ACME"),
    current: () => true,
    refresh: () => {
      refreshes++;
      return refreshed.promise;
    },
  });
  await clock.runUntil(0);
  expect(refreshes).toBe(1);
  expect(done).toBe(false);
  refreshed.resolve(true);
  await clock.runUntil(0);
  expect(done).toBe(true);
  links.close();
});
