import { afterEach, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import { rightsTo } from "../../test/native/hub-bench";
import { NATIVE_CAPABLE, PATH_SERVERS, pathToken } from "../../test/native/path-token";
import { endsBeforeConnect, fakeConnection, VIOLATION } from "../__tests__/nats-keeper-stand-ins";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  keepNatsCredential,
  type NatsToken,
} from "../nats-credential";
import { createTransportPath, type PathNotice, type TransportFactoryInput } from "./transport-path";

function snapshot(number: number, path: string, renewsAt = Date.now() + 3_600_000): NatsToken {
  return { ...pathToken(`token-${number}`, path), session: "ses_current", renewsAt };
}

function ofAnotherList(number: number, listDiffers = "projects"): NatsToken {
  const given = snapshot(number, "native");
  return { ...given, token: { ...given.token, pathProblem: "another_list", listDiffers } };
}

afterEach(() => jest.useRealTimers());

test("a live native renewal with no path cannot trigger the credential keeper's planned sign-in", async () => {
  jest.useFakeTimers();
  let held = snapshot(1, "native", Date.now() + 1_000);
  let trades = 0;
  let input: TransportFactoryInput<object> | undefined;
  let stop = () => {};
  const fake = fakeConnection(() => {});
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: ["aside"] },
    broker: {
      trade: async () => {
        trades++;
        return held;
      },
      held: () => held,
      drop: () => {},
      admitted: () => {},
    },
    startRelay: async () => {
      throw new Error("native must not switch while up");
    },
    startNative: async (given) => {
      input = given;
      const credential = brokerNatsCredential(
        {},
        "ses_current",
        undefined,
        undefined,
        given.tokens
      );
      await credential.ready();
      credential.authenticator("first");
      credential.admitted();
      stop = keepNatsCredential(fake.connection, credential, () => {});
      given.connection(true);
      return {
        close: async () => {
          stop();
          fake.close();
        },
        sendFrame: () => true,
        onOrder: () => {},
      };
    },
    tell: () => {},
    onError: (error) => {
      throw error;
    },
  });
  await controller.start();
  held = snapshot(2, "");
  jest.advanceTimersByTime(1_000);
  await turn();
  expect(trades).toBe(3);
  expect(fake.reconnects).toEqual([]);
  expect(input?.tokens?.held("ses_current")).toBeUndefined();
  expect(controller.status()).toEqual({ kind: "connected", path: "native" });
  await controller.close();
});

test("a native outage in which the broker answers no redial is left to the library", async () => {
  jest.useFakeTimers();
  let held: NatsToken | undefined = snapshot(1, "native");
  let away = false;
  let input: TransportFactoryInput<object> | undefined;
  let credential: BrokerNatsCredential | undefined;
  const notices: PathNotice[] = [];
  const errors: unknown[] = [];
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: ["aside"] },
    broker: {
      trade: async () => {
        if (away) throw new Error("broker away");
        held ??= snapshot(2, "native");
        return held;
      },
      held: () => held,
      drop: (dropped) => {
        if (held === dropped) held = undefined;
      },
      admitted: () => {},
    },
    startRelay: async () => {
      throw new Error("no answer selects relay");
    },
    startNative: async (given) => {
      input = given;
      credential = brokerNatsCredential({}, "ses_current", undefined, undefined, given.tokens);
      await credential.ready();
      credential.authenticator("first");
      credential.admitted();
      given.connection(true);
      return {
        close: async () => {},
        sendFrame: () => true,
        onOrder: () => {},
      };
    },
    tell: (notice) => notices.push(notice),
    onError: (error) => errors.push(error),
  });
  await controller.start();
  away = true;
  input?.connection(false);
  for (let redial = 0; redial < 18; redial++) {
    expect(endsBeforeConnect(() => credential?.authenticator("redial"))).toBe(true);
    jest.advanceTimersByTime(10_000);
    await turn();
  }
  expect(errors).toHaveLength(18);
  expect(notices).toEqual([]);
  away = false;
  expect(endsBeforeConnect(() => credential?.authenticator("redial"))).toBe(true);
  await turn();
  expect(credential?.authenticator("redial")).toBeDefined();
  input?.connection(true);
  expect(notices).toEqual([]);
  await controller.close();
});

test("a path change aborts an open token trade before waiting for the connection's close", async () => {
  let held = snapshot(1, "legacy");
  let tradeEnded = false;
  let trade: Promise<unknown> | undefined;
  const paths: string[] = [];
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      trade: async () => held,
      held: () => held,
      drop: () => {},
      admitted: () => {},
    },
    startRelay: async (input) => {
      paths.push("relay");
      input.connection(true);
      held = snapshot(2, "native");
      trade = input.tokens?.trade().then(
        () => {
          throw new Error("the old connection received the new path's token");
        },
        () => {
          tradeEnded = true;
        }
      );
      return {
        close: async () => {
          await trade;
        },
        sendFrame: () => true,
        onOrder: () => {},
      };
    },
    startNative: async (input) => {
      expect(tradeEnded).toBe(true);
      paths.push("native");
      input.connection(true);
      return {
        close: async () => {},
        sendFrame: () => true,
        onOrder: () => {},
      };
    },
    tell: () => {},
    onError: (error) => {
      throw error;
    },
  });
  await controller.start();
  await turn();
  expect(paths).toEqual(["relay", "native"]);
  expect(controller.status()).toEqual({ kind: "connected", path: "native" });
  await controller.close();
});

test("a start that fails ends the token trade that it left open", async () => {
  let signal: AbortSignal | undefined;
  let trade: Promise<string> | undefined;
  const errors: unknown[] = [];
  const failure = new Error("no library");
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      trade: async (given) => {
        if (signal === undefined) return snapshot(1, "native");
        const { promise, reject } = Promise.withResolvers<NatsToken>();
        given?.addEventListener("abort", () => reject(new Error("the trade was ended")));
        return promise;
      },
      held: () => undefined,
      drop: () => {},
      admitted: () => {},
    },
    startRelay: async () => {
      throw new Error("no answer selects relay");
    },
    startNative: async (input) => {
      signal = input.signal;
      trade = input.tokens?.trade().then(
        () => "answered",
        () => "ended"
      );
      throw failure;
    },
    tell: () => {},
    onError: (error) => errors.push(error),
  });
  await controller.start();
  expect(signal?.aborted).toBe(true);
  expect(await trade).toBe("ended");
  expect(errors).toEqual([failure]);
  await controller.close();
});

async function nativeHost(...answers: readonly NatsToken[]) {
  const left = [...answers];
  const paths: string[] = [];
  const shown: string[] = [];
  let held: NatsToken | undefined;
  let isRenewalDue = false;
  let session = "ses_current";
  let input: TransportFactoryInput<object> | undefined;
  let first: BrokerNatsCredential | undefined;
  const show = (credential: BrokerNatsCredential | undefined): boolean => {
    const auth = credential?.authenticator("nonce");
    if (auth === undefined || !("auth_token" in auth)) return false;
    shown.push(auth.auth_token);
    return true;
  };
  const dial = async (): Promise<BrokerNatsCredential> => {
    const credential = brokerNatsCredential({}, () => session, undefined, undefined, input?.tokens);
    await credential.ready();
    show(credential);
    return credential;
  };
  const signIn = async (): Promise<BrokerNatsCredential> => {
    const credential = await dial();
    credential.admitted();
    return credential;
  };
  const connection = { close: async () => {}, sendFrame: () => true, onOrder: () => {} };
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      trade: async () => {
        if (held !== undefined && !isRenewalDue) return held;
        isRenewalDue = false;
        held = left.shift();
        if (held === undefined) throw new Error("no token answer");
        return held;
      },
      held: () => held,
      drop: (dropped) => {
        if (held === dropped) held = undefined;
      },
      admitted: () => {},
    },
    startRelay: async (given) => {
      paths.push("relay");
      input = given;
      given.connection(true);
      return connection;
    },
    startNative: async (given) => {
      paths.push("native");
      input = given;
      first = await dial();
      if (first.listDiffers() === undefined) {
        first.admitted();
        given.connection(true);
      }
      return connection;
    },
    tell: () => {},
    onError: (error) => {
      throw error;
    },
  });
  await controller.start();
  return {
    controller,
    paths,
    shown,
    show,
    dial,
    signIn,
    first,
    movesTo: (next: string) => {
      session = next;
    },
    drops: () => input?.connection(false),
    stands: () => input?.connection(true),
    makesRenewalDue: () => {
      isRenewalDue = true;
    },
    renewsForAnotherCaller: () => {
      held = left.shift();
    },
  };
}

test("a redial of the same credential shows a new token", async () => {
  const host = await nativeHost(snapshot(1, "native"), snapshot(2, "native"));
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.show(host.first)).toBe(true);
  expect(host.shown).toEqual(["token-1", "token-2"]);
  await host.controller.close();
});

test("a connection that never stood does not show the token that another one stood with", async () => {
  const host = await nativeHost(snapshot(1, "native"), snapshot(2, "native"));
  const other = await host.dial();
  host.drops();
  expect(endsBeforeConnect(() => host.show(other))).toBe(true);
  await turn();
  expect(host.show(other)).toBe(true);
  expect(host.shown).toEqual(["token-1", "token-1", "token-2"]);
  await host.controller.close();
});

test("a new sign-in after the connection ended finds the session's new path", async () => {
  const host = await nativeHost(snapshot(1, "native"), snapshot(2, "legacy"));
  host.drops();
  await expect(host.signIn()).rejects.toThrow();
  await turn();
  expect(host.shown).toEqual(["token-1"]);
  expect(host.paths).toEqual(["native", "relay"]);
  await host.controller.close();
});

test("a new sign-in shows a renewal that no connection has shown yet", async () => {
  const host = await nativeHost(
    snapshot(1, "native"),
    snapshot(2, "native"),
    snapshot(3, "native")
  );
  host.makesRenewalDue();
  await host.first?.renew();
  host.drops();
  await host.signIn();
  expect(host.shown).toEqual(["token-1", "token-2"]);
  await host.controller.close();
});

test("a new sign-in never repeats the token of a sign-in that took over while the connection was up", async () => {
  const host = await nativeHost(
    snapshot(1, "native"),
    snapshot(2, "native"),
    snapshot(3, "native")
  );
  host.makesRenewalDue();
  await host.signIn();
  host.drops();
  await host.signIn();
  expect(host.shown).toEqual(["token-1", "token-2", "token-3"]);
  await host.controller.close();
});

test("a first sign-in refused for another list of projects asks for one more token, and shows none once an answer to another caller names the relay", async () => {
  const host = await nativeHost(ofAnotherList(1), ofAnotherList(2), snapshot(3, "legacy"));
  const refusal = () => host.first?.refused(ProtocolHandler.toError(VIOLATION));
  expect(refusal()).toEqual({ droppedBefore: false, dropped: false, listDiffers: "projects" });
  expect(host.show(host.first)).toBe(true);
  expect(refusal()).toEqual({ droppedBefore: false, dropped: true, listDiffers: "projects" });
  await host.first?.renew();
  expect(host.show(host.first)).toBe(true);
  host.renewsForAnotherCaller();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.shown).toEqual(["token-1", "token-1", "token-2"]);
  expect(host.paths).toEqual(["native", "relay"]);
  await host.controller.close();
});

test.each([
  ["projects", "token-1"],
  ["access", "token-1"],
  ["projects access", "token-1"],
  ["identity", "token-2"],
  ["projects identity", "token-2"],
  ["projects access identity", "token-2"],
  ["", "token-2"],
])("after a drop, an answer whose list differs in '%s' shows %s", async (listDiffers, token) => {
  const host = await nativeHost(snapshot(1, "native"), ofAnotherList(2, listDiffers));
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.show(host.first)).toBe(true);
  expect(host.shown).toEqual(["token-1", token]);
  await host.controller.close();
});

test("an admitted token is shown again after a dial that got no answer, and not after a refusal", async () => {
  const host = await nativeHost(snapshot(1, "native"), ofAnotherList(2));
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.show(host.first)).toBe(true);
  expect(host.show(host.first)).toBe(true);
  host.first?.refused(ProtocolHandler.toError(VIOLATION));
  expect(host.show(host.first)).toBe(true);
  expect(host.show(host.first)).toBe(true);
  expect(host.shown).toEqual(["token-1", "token-1", "token-1", "token-2", "token-2"]);
  await host.controller.close();
});

test("once the admitted token stands again, the next renewal brings the answer with the other list", async () => {
  const host = await nativeHost(snapshot(1, "native"), ofAnotherList(2));
  host.renewsForAnotherCaller();
  host.drops();
  expect(host.show(host.first)).toBe(true);
  expect(host.shown).toEqual(["token-1", "token-1"]);
  expect(host.first?.needsReconnect()).toBe(false);
  host.first?.admitted();
  host.stands();
  await host.first?.renew();
  expect(host.first?.needsReconnect()).toBe(true);
  expect(host.first?.listDiffers()).toBe("projects");
  await host.controller.close();
});

test("a second drop before the renewal asks again, although the admitted token stood in for the last answer", async () => {
  const host = await nativeHost(snapshot(1, "native"), ofAnotherList(2), snapshot(3, "legacy"));
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.show(host.first)).toBe(true);
  host.first?.admitted();
  host.stands();
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.shown).toEqual(["token-1", "token-1"]);
  expect(host.paths).toEqual(["native", "relay"]);
  await host.controller.close();
});

async function secondNativeConnection(...answers: readonly NatsToken[]) {
  jest.useFakeTimers();
  const unread = snapshot(2, "");
  const host = await nativeHost(
    snapshot(1, "native"),
    { ...unread, token: { ...unread.token, pathProblem: "try_again" } },
    ...answers
  );
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.controller.status().kind).toBe("unknown");
  jest.advanceTimersByTime(30_000);
  await turn();
  expect(host.paths).toEqual(["native", "native"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  return host;
}

test("an admitted token is shown again by the next native connection, after an answer with no path closed the one it stood on", async () => {
  const host = await secondNativeConnection(ofAnotherList(3));
  expect(host.shown).toEqual(["token-1", "token-1"]);
  await host.controller.close();
});

test("a sign-in of a closed connection that ends late does not take the place of the newer token", async () => {
  const host = await secondNativeConnection(snapshot(3, "native"), ofAnotherList(4));
  host.first?.admitted();
  host.drops();
  await host.signIn();
  expect(host.shown).toEqual(["token-1", "token-3", "token-3"]);
  await host.controller.close();
});

test("a refusal that reaches a closed connection late takes no token from the one that stands", async () => {
  const host = await secondNativeConnection(ofAnotherList(3), ofAnotherList(4));
  host.first?.refused(ProtocolHandler.toError(VIOLATION));
  host.drops();
  await host.signIn();
  expect(host.shown).toEqual(["token-1", "token-1", "token-1"]);
  await host.controller.close();
});

test("a token that stood on the relay is not shown on native, where the answer has another list", async () => {
  const host = await nativeHost(snapshot(1, "legacy"), ofAnotherList(2));
  await host.signIn();
  host.drops();
  await expect(host.signIn()).rejects.toThrow();
  await turn();
  expect(host.paths).toEqual(["relay", "native"]);
  expect(host.shown).toEqual(["token-1", "token-2"]);
  await host.controller.close();
});

test.each([
  ["another session", "ses_next", "person:someone"],
  ["another person", "ses_current", "person:another"],
])("after a drop, an answer for %s shows its own token", async (_whose, session, person) => {
  const given = ofAnotherList(2);
  const authority = { ...rightsTo("ACME"), on_behalf_of: person };
  const host = await nativeHost(snapshot(1, "native"), {
    ...given,
    session,
    token: { ...given.token, authority },
  });
  host.movesTo(session);
  host.drops();
  expect(endsBeforeConnect(() => host.show(host.first))).toBe(true);
  await turn();
  expect(host.show(host.first)).toBe(true);
  expect(host.shown).toEqual(["token-1", "token-2"]);
  await host.controller.close();
});
