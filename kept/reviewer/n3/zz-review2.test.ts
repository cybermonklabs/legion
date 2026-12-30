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

void listTransportSessions; void tokenPathRequest;
test("P5 onOrder throws", async () => {
  let closes = 0;
  const errors: string[] = [];
  const controller = createTransportPath({
    context: {}, capabilities, firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: ["aside"] },
    startRelay: async (given) => { given.connection(true); return { close: async () => { closes++; }, sendFrame: () => true, onOrder: () => { throw new Error("late handle"); } }; },
    startNative: async () => { throw new Error("no"); },
    tell: () => {}, onError: (e) => errors.push(String(e)),
  });
  const said: string[] = [];
  await controller.start().catch((e) => said.push("start: " + e.message));
  await controller.close().catch((e) => said.push("close: " + e.message));
  await controller.close().catch((e) => said.push("close: " + e.message));
  console.log("P5", JSON.stringify({ said, closes, status: controller.status(), errors }));
});
test("P6 a rejected start leaves its token work open", async () => {
  const signals: AbortSignal[] = [];
  let settled = "open";
  let first = true;
  const answers = [token("native"), token("legacy")];
  let gate = Promise.withResolvers<void>();
  const controller = createTransportPath({
    context: {}, capabilities, firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: ["aside"] },
    broker: { trade: async () => { const a = answers.shift() ?? token("legacy"); if (signals.length === 1 && a.token.path === "legacy") await gate.promise; return a; }, held: () => undefined, drop: () => {}, admitted: () => {} },
    startRelay: async (given) => { given.connection(true); return { close: async () => {}, sendFrame: () => true, onOrder: () => {} }; },
    startNative: async (given) => { signals.push(given.signal); if (first) { first = false; given.tokens?.trade().then(() => { settled = "answered"; }, () => { settled = "ended"; }); throw new Error("start failed"); } return { close: async () => {}, sendFrame: () => true, onOrder: () => {} }; },
    tell: () => {}, onError: () => {}, random: () => 0,
  });
  await controller.start();
  gate.resolve();
  await turn(); await turn();
  console.log("P6", JSON.stringify({ aborted: signals.map((s) => s.aborted), settled, status: controller.status() }));
  await controller.close();
  await turn();
  console.log("P6 after close", JSON.stringify({ aborted: signals.map((s) => s.aborted), settled }));
});
