import { afterEach, expect, jest, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { NatsToken, NatsTokenFunctions } from "../nats-credential";
import type { SessionInfo } from "../transport";
import {
  createTransportPath,
  listTransportSessions,
  type NativePathCapabilities,
  type PathNotice,
  type TransportConnection,
  type TransportFactoryInput,
  tokenPathRequest,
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
  projects: ["EXAMPLE"],
  binding_generation: 0,
  on_behalf_of: "service:example",
};
let number = 0;
function token(
  path: string,
  pathProblem = "",
  rights: BrokerToken["authority"] = authority
): NatsToken {
  return {
    session: "ses_current",
    key,
    renewsAt: Date.now() + 3_600_000,
    token: {
      accessToken: `token-${++number}`,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 7_200_000),
      credentialId: "credential",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
      path,
      pathProblem,
      authority: rights,
    },
  };
}

afterEach(() => jest.useRealTimers());

function rig(
  options: {
    readonly pending?: boolean;
    readonly capabilities?: NativePathCapabilities;
    readonly noBroker?: boolean;
  } = {}
) {
  const answers: (NatsToken | Error)[] = [];
  const notices: PathNotice[] = [];
  const errors: unknown[] = [];
  const events: string[] = [];
  let held: NatsToken | undefined;
  let closeGate: Promise<void> | undefined;
  let closeError: Error | undefined;
  let startError: Error | undefined;
  let startGate: Promise<void> | undefined;
  let admissions = 0;
  const context = { session: "ses_current", roles: ["builder"] };
  const connections: {
    path: "relay" | "native";
    input: TransportFactoryInput<typeof context>;
    frames: number[][];
    order(value: number): void;
    closes: number;
  }[] = [];
  const start = async (path: "relay" | "native", input: TransportFactoryInput<typeof context>) => {
    expect(input.context).toBe(context);
    events.push(`start ${path}`);
    await startGate;
    if (startError !== undefined) throw startError;
    let takeOrder: ((order: Uint8Array) => void) | undefined;
    const row = {
      path,
      input,
      frames: [] as number[][],
      order: (value: number) => takeOrder?.(Uint8Array.of(value)),
      closes: 0,
    };
    connections.push(row);
    const connection: TransportConnection = {
      close: async () => {
        row.closes++;
        events.push(`close ${path}`);
        await closeGate;
        if (closeError !== undefined) throw closeError;
        events.push(`closed ${path}`);
      },
      sendFrame: (frame) => {
        row.frames.push([...frame]);
        return true;
      },
      onOrder: (take) => {
        takeOrder = take;
      },
    };
    input.connection(true);
    return connection;
  };
  const broker = {
    trade: async () => {
      const answer = answers.shift();
      if (answer instanceof Error) throw answer;
      if (answer !== undefined) held = answer;
      if (held === undefined) throw new Error("no token answer");
      return held;
    },
    held: () => held,
    drop: (snapshot: NatsToken) => {
      if (held === snapshot) held = undefined;
    },
    admitted: () => {
      admissions++;
    },
  };
  const controller = createTransportPath({
    context,
    capabilities: options.capabilities ?? capabilities,
    firstConnectionStands: false,
    deliveryModes: options.pending
      ? { kind: "pending" }
      : { kind: "known", takes: ["aside", "steer"] },
    ...(options.noBroker ? {} : { broker }),
    startRelay: (input) => start("relay", input),
    startNative: (input) => start("native", input),
    tell: (notice) => notices.push(notice),
    onError: (error) => errors.push(error),
    random: () => 0,
  });
  const trades: Promise<unknown>[] = [];
  const trade = (at: number, answer: NatsToken | Error) => {
    answers.push(answer);
    const connection = connections[at];
    if (connection?.input.tokens === undefined) throw new Error("no token functions");
    const life = new AbortController();
    const work = connection.input.tokens.trade(life.signal);
    trades.push(work.catch(() => {}));
    return { work, end: () => life.abort() };
  };
  return {
    controller,
    answers,
    notices,
    errors,
    events,
    connections,
    trade,
    get admissions() {
      return admissions;
    },
    get tokens(): NatsTokenFunctions {
      const functions = connections.at(-1)?.input.tokens;
      if (functions === undefined) throw new Error("no connection token functions");
      return functions;
    },
    get held() {
      return held;
    },
    set closeGate(value: Promise<void> | undefined) {
      closeGate = value;
    },
    set closeError(value: Error | undefined) {
      closeError = value;
    },
    set startError(value: Error | undefined) {
      startError = value;
    },
    set startGate(value: Promise<void> | undefined) {
      startGate = value;
    },
    close: async () => {
      await controller.close();
      await Promise.all(trades);
    },
  };
}

import { brokerNatsCredential } from "../nats-credential";
void listTransportSessions; void tokenPathRequest;

test("P1 a new sign-in after the connection ended for good shows the token that stood", async () => {
  const minted: string[] = [];
  let next = "native";
  let cached: NatsToken | undefined;
  let mints = 0;
  const started: string[] = [];
  let input: TransportFactoryInput<object> | undefined;
  const controller = createTransportPath({
    context: {}, capabilities, firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: ["aside"] },
    broker: {
      trade: async () => {
        if (cached === undefined) { mints++; cached = token(next); minted.push(cached.token.accessToken + ":" + next); }
        return cached;
      },
      held: () => cached,
      drop: (t) => { if (cached === t) cached = undefined; },
      admitted: () => {},
    },
    startRelay: async (given) => { started.push("relay"); given.connection(true); return { close: async () => {}, sendFrame: () => true, onOrder: () => {} }; },
    startNative: async (given) => {
      started.push("native"); input = given;
      return { close: async () => {}, sendFrame: () => true, onOrder: () => {} };
    },
    tell: () => {}, onError: () => {},
  });
  await controller.start();
  const shown: (string | undefined)[] = [];
  const signIn = async () => {
    const c = brokerNatsCredential({}, "ses_current", undefined, undefined, input?.tokens);
    await c.ready({ life: AbortSignal.timeout(200) }).catch((e) => shown.push("ready failed: " + String(e?.message ?? e)));
    const auth = c.authenticator("nonce") as { auth_token?: string } | undefined;
    shown.push(auth?.auth_token);
    return c;
  };
  const first = await signIn();
  first.admitted();
  input?.connection(true);
  input?.connection(false);
  next = "legacy";
  await signIn();
  await turn();
  console.log("P1", JSON.stringify({ mints, minted, shown, started, status: controller.status() }));
  await controller.close();
});

test("P2 a refused second sign-in marks the standing connection down", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const other = token("native");
  host.answers.push(other);
  const functions = host.tokens;
  const got = await functions.trade();
  const before = host.controller.status();
  functions.drop(got);
  const after = host.controller.status();
  const sends = host.controller.sendFrame(Uint8Array.of(1));
  const work = host.trade(0, token(""));
  await turn();
  await turn();
  console.log("P2", JSON.stringify({ before, after, sends, events: host.events, status: host.controller.status() }));
  work.end();
  await host.close();
});

test("P3a modes go back to unknown while the relay closes", async () => {
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const gate = Promise.withResolvers<void>();
  host.closeGate = gate.promise;
  const work = host.trade(0, token("native"));
  await turn();
  await host.controller.setDeliveryModes({ kind: "pending" });
  gate.resolve();
  host.closeGate = undefined;
  await turn();
  await turn();
  console.log("P3a", JSON.stringify({ events: host.events, status: host.controller.status() }));
  work.end();
  await host.close();
});

test("P3b a newer relay answer during the close still starts native first", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const work = host.trade(0, token("native"));
  await turn();
  const gate = Promise.withResolvers<void>();
  host.closeGate = gate.promise;
  const modes = host.controller.setDeliveryModes({ kind: "known", takes: ["aside"] });
  await turn();
  host.answers.push(token("legacy"));
  jest.advanceTimersByTime(30_000);
  await turn();
  const during = [...host.events];
  gate.resolve();
  host.closeGate = undefined;
  await modes.catch(() => {});
  await turn(); await turn(); await turn();
  console.log("P3b", JSON.stringify({ during, events: host.events, status: host.controller.status() }));
  work.end();
  jest.useRealTimers();
  await host.close();
});

test("P4 a failed close waits for the older path timer", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const work = host.trade(0, token("native"));
  await turn();
  host.closeError = new Error("close failed");
  await host.controller.setDeliveryModes({ kind: "known", takes: ["aside"] }).catch(() => {});
  await turn();
  const row = host.connections[0];
  const closes = [row?.closes];
  host.closeError = undefined;
  for (const step of [2_000, 5_000, 10_000, 12_000]) { jest.advanceTimersByTime(step); await turn(); closes.push(row?.closes); }
  jest.advanceTimersByTime(2_000); await turn(); await turn();
  console.log("P4", JSON.stringify({ closes, after30s: row?.closes, events: host.events, status: host.controller.status() }));
  work.end();
  jest.useRealTimers();
  await host.close();
});

test("P4b the broker is away at that timer", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const work = host.trade(0, token("native"));
  await turn();
  host.closeError = new Error("close failed");
  await host.controller.setDeliveryModes({ kind: "known", takes: ["aside"] }).catch(() => {});
  await turn();
  host.closeError = undefined;
  for (let i = 0; i < 20; i++) host.answers.push(new Error("broker away"));
  const seen: string[] = [];
  for (let s = 0; s < 300; s += 10) { jest.advanceTimersByTime(10_000); await turn(); seen.push(String(host.connections[0]?.closes)); }
  console.log("P4b", JSON.stringify({ closesEach10s: seen.join(""), events: host.events, status: host.controller.status(), sends: host.controller.sendFrame(Uint8Array.of(1)) }));
  work.end();
  jest.useRealTimers();
  host.answers.length = 0;
  await host.close();
});

test("P6 a rejected start leaves its trade open", async () => {
  const host = rig();
  host.startError = new Error("start failed");
  host.answers.push(token("native"));
  await host.controller.start();
  console.log("P6", JSON.stringify({ events: host.events, status: host.controller.status() }));
  await host.close();
});
