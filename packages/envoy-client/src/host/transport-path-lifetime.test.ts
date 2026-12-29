import { expect, test } from "bun:test";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  createTransportPath,
  type NativePathCapabilities,
  type PathToken,
  type TokenPathRequest,
  type TransportConnection,
} from "./transport-path";

const capabilities: NativePathCapabilities = {
  host: "claude",
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  codexTakeBackApproved: false,
};

const authority: BrokerToken["authority"] = {
  scope: "",
  read_only: false,
  approve_only: false,
  projects: [],
  binding_generation: 0,
  on_behalf_of: "service:example",
};

function token(path: string): PathToken {
  return { token: { path, pathProblem: "", authority } };
}

test("a closed connection during a renewal reads a fresh answer before reconnecting", async () => {
  const renewed = Promise.withResolvers<PathToken>();
  const closed = Promise.withResolvers<void>();
  const requests: TokenPathRequest[] = [];
  const started: PathToken[] = [];
  let reads = 0;
  const connection: TransportConnection<PathToken> = {
    ready: Promise.resolve(),
    closed: closed.promise,
    close: async () => {},
    updateToken: () => {
      throw new Error("a closed connection must not take a renewal");
    },
    sendFrame: () => true,
    onOrder: () => {},
  };
  const selector = createTransportPath({
    context: {},
    capabilities,
    firstConnectionStands: false,
    replaced: [],
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      read: (request) => {
        requests.push(request);
        reads++;
        return reads === 2 ? renewed.promise : Promise.resolve(token("native"));
      },
      admitted: () => {},
    },
    startRelay: async () => {
      throw new Error("no relay fallback");
    },
    startNative: async ({ token: selected }) => {
      started.push(selected);
      return started.length === 1
        ? connection
        : { ...connection, closed: new Promise<void>(() => {}), updateToken: () => {} };
    },
    isNativeSession: () => false,
    listener: { listSessions: async () => [] },
    tell: () => {},
    onError: (error) => {
      throw error;
    },
  });
  await selector.start();
  const renewal = selector.renew();
  await turn();
  closed.resolve();
  await turn();
  renewed.resolve(token("native"));
  await renewal;
  await turn();
  expect(requests).toHaveLength(3);
  expect(started).toHaveLength(2);
  await selector.close();
});

test("queued renewals wait for the old path to close", async () => {
  const gate = Promise.withResolvers<void>();
  const events: string[] = [];
  const answers = [token("legacy"), token("native"), token("legacy")];
  const create = (path: string): TransportConnection<PathToken> => ({
    ready: Promise.resolve(),
    closed: new Promise<void>(() => {}),
    close: async () => {
      events.push(`close ${path}`);
      if (path === "relay") await gate.promise;
      events.push(`closed ${path}`);
    },
    updateToken: () => {},
    sendFrame: () => true,
    onOrder: () => {},
  });
  const selector = createTransportPath({
    context: {},
    capabilities,
    firstConnectionStands: false,
    replaced: [],
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      read: async () => {
        events.push("read");
        const answer = answers.shift();
        if (answer === undefined) throw new Error("unexpected token request");
        return answer;
      },
      admitted: () => {},
    },
    startRelay: async () => {
      events.push("start relay");
      return create("relay");
    },
    isNativeSession: () => false,
    startNative: async () => {
      events.push("start native");
      return create("native");
    },
    listener: { listSessions: async () => [] },
    tell: () => {},
    onError: () => {},
  });
  await selector.start();
  const native = selector.renew();
  const relay = selector.renew();
  await turn();
  expect(events).toEqual(["read", "start relay", "read", "close relay"]);
  gate.resolve();
  await native;
  await relay;
  expect(events).toEqual([
    "read",
    "start relay",
    "read",
    "close relay",
    "closed relay",
    "start native",
    "read",
    "close native",
    "closed native",
    "start relay",
  ]);
  await selector.close();
});
