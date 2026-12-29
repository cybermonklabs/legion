import { afterEach, expect, jest, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fakeConnection } from "../__tests__/nats-keeper-stand-ins";
import { brokerNatsCredential, keepNatsCredential, type NatsToken } from "../nats-credential";
import {
  createTransportPath,
  type NativePathCapabilities,
  type TransportFactoryInput,
} from "./transport-path";

const key = await newDpopKey();
const capabilities: NativePathCapabilities = {
  host: "claude",
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  codexTakeBackApproved: false,
};
const authority: NonNullable<BrokerToken["authority"]> = {
  scope: "",
  read_only: false,
  approve_only: false,
  projects: [],
  binding_generation: 0,
  on_behalf_of: "service:example",
};
function snapshot(number: number, path: string, renewsAt = Date.now() + 3_600_000): NatsToken {
  return {
    key,
    session: "ses_current",
    renewsAt,
    token: {
      accessToken: `token-${number}`,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 7_200_000),
      credentialId: "credential",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
      path,
      pathProblem: "",
      authority,
    },
  };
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
    context: {},
    capabilities,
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

test("a path change aborts an open token trade before waiting for the connection's close", async () => {
  let held = snapshot(1, "legacy");
  let tradeEnded = false;
  let trade: Promise<unknown> | undefined;
  const paths: string[] = [];
  const controller = createTransportPath({
    context: {},
    capabilities,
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
