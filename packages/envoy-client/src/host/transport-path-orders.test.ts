import { afterEach, expect, jest, test } from "bun:test";
import { pathWait } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import { SESSION } from "../../test/native/hub-bench";
import { NATIVE_CAPABLE, PATH_SERVERS, pathToken } from "../../test/native/path-token";
import { randomFrom } from "../../test/native/random";
import { hasErrnoCode } from "../errors";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  type NatsToken,
} from "../nats-credential";
import {
  createTransportPath,
  type TransportFactoryInput,
  type TransportPath,
} from "./transport-path";

const ORDERS = 1_200;
const EVENTS = 24;

interface SignIn {
  readonly credential: BrokerNatsCredential;
  state: "asking" | "shown" | "standing" | "down";
  token: string;
}

interface Transport {
  readonly path: TransportPath;
  readonly input: TransportFactoryInput<object>;
  readonly signIns: SignIn[];
}

afterEach(() => jest.useRealTimers());

async function brokenRules(seed: number): Promise<string[]> {
  const random = randomFrom(seed);
  const pick = <T>(from: readonly T[]): T | undefined => from[Math.floor(random() * from.length)];
  const broken: string[] = [];
  const waiting = new Set<(answer: NatsToken) => void>();
  const stood = new Set<string>();
  const started: TransportPath[] = [];
  let mints = 0;
  let held: NatsToken | undefined;
  let running: Transport | undefined;
  let isUp = false;

  const answer = (path: string, problem = ""): string => {
    mints += 1;
    const given = pathToken(`token-${mints}`, path, problem);
    held = given;
    for (const resolve of waiting) resolve(given);
    waiting.clear();
    return given.token.accessToken;
  };
  const tokenOf = ({ credential }: SignIn): string | undefined => {
    try {
      const auth = credential.authenticator("nonce");
      if (auth !== undefined && "auth_token" in auth) return auth.auth_token;
      broken.push("a dial went on without a token");
    } catch (error) {
      if (!hasErrnoCode(error, "NATS_TOKEN_FILE_UNAVAILABLE")) throw error;
    }
    return undefined;
  };
  const show = (made: SignIn): void => {
    made.state = "down";
    const token = tokenOf(made);
    if (token === undefined) return;
    if (!isUp && stood.has(token)) broken.push(`${token} stood, and was shown after the drop`);
    made.token = token;
    made.state = "shown";
  };
  const signIn = ({ input, signIns }: Transport): void => {
    const credential = brokerNatsCredential({}, SESSION, undefined, undefined, input.tokens);
    const made: SignIn = { credential, state: "asking", token: "" };
    signIns.push(made);
    void credential.ready({ life: input.signal }).then(
      () => show(made),
      () => {}
    );
  };
  const stand = (transport: Transport, made: SignIn): void => {
    made.state = "standing";
    stood.add(made.token);
    made.credential.admitted();
    isUp = true;
    transport.input.connection(true);
  };
  const drop = (transport: Transport): void => {
    for (const made of transport.signIns) if (made.state === "standing") made.state = "down";
    isUp = false;
    transport.input.connection(false);
  };
  const start = async (path: TransportPath, input: TransportFactoryInput<object>) => {
    if (running !== undefined) broken.push(`${path} started while ${running.path} still ran`);
    const transport: Transport = { path, input, signIns: [] };
    running = transport;
    started.push(path);
    signIn(transport);
    return {
      close: async () => {
        running = undefined;
        isUp = false;
      },
      sendFrame: () => true,
      onOrder: () => {},
    };
  };

  const controller = createTransportPath({
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "pending" },
    broker: {
      trade: (signal) => {
        if (held !== undefined) return Promise.resolve(held);
        const { promise, resolve, reject } = Promise.withResolvers<NatsToken>();
        waiting.add(resolve);
        const end = () => {
          waiting.delete(resolve);
          reject(signal?.reason);
        };
        signal?.addEventListener("abort", end, { once: true });
        return promise;
      },
      held: () => held,
      drop: ({ token }) => {
        if (held?.token.accessToken === token.accessToken) held = undefined;
      },
      admitted: () => {},
    },
    startRelay: (input) => start("relay", input),
    startNative: (input) => start("native", input),
    tell: () => {},
    onError: () => {},
    random,
  });
  const learnsModes = () => controller.setDeliveryModes({ kind: "known", takes: ["aside"] });

  const event = (): void => {
    const transport = running;
    const samePath = transport?.path === "native" ? "native" : "legacy";
    const kinds: (() => void)[][] = [
      [
        () => answer(samePath),
        () => answer(samePath),
        () => answer(pick(["legacy", "native", ""]) ?? ""),
        () => answer("", "try_again"),
      ],
      [() => jest.advanceTimersByTime(pathWait(1))],
    ];
    if (transport !== undefined) {
      const stands: (() => void)[] = [];
      const shows: (() => void)[] = [];
      const renewals: (() => void)[] = [];
      for (const made of transport.signIns) {
        if (made.state === "shown") stands.push(() => stand(transport, made));
        if (made.state === "shown" || made.state === "down") shows.push(() => show(made));
        if (made.state === "standing") {
          renewals.push(() => void made.credential.renew().catch(() => {}));
        }
      }
      kinds.push([() => signIn(transport)], stands, shows, renewals);
      if (isUp) kinds.push([() => drop(transport)]);
    }
    const kind = pick(kinds.filter((events) => events.length > 0)) ?? [];
    pick(kind)?.();
  };

  const starting = controller.start();
  const modesArriveAt = Math.floor(random() * EVENTS * 3);
  for (let at = 0; at < EVENTS; at += 1) {
    if (at === modesArriveAt) void learnsModes();
    event();
    await turn();
  }

  const standOn = (token: string): void => {
    const transport = running;
    const made = transport?.signIns.find((one) => one.state === "shown" && one.token === token);
    if (transport !== undefined && made !== undefined) stand(transport, made);
  };
  if (running !== undefined) drop(running);
  const lastPath = pick(["legacy", "native"]) ?? "legacy";
  const last = answer(lastPath);
  await turn();
  const left = running;
  const redials = left?.signIns.find((made) => made.state === "down");
  if (redials !== undefined) show(redials);
  else if (left !== undefined) signIn(left);
  else if (lastPath === "legacy" || controller.status().kind !== "waiting-modes") {
    jest.advanceTimersByTime(pathWait(1));
  }
  await turn();
  standOn(last);
  const starts = started.length;
  await learnsModes();
  await turn();
  if (lastPath === "legacy" && started.length !== starts) {
    broken.push("the modes moved the session off the path of the newest answer");
  }
  standOn(last);
  const { kind } = controller.status();
  const path = running?.path;
  if (kind !== "connected" || path !== (lastPath === "native" ? "native" : "relay")) {
    broken.push(`the newest answer said ${lastPath}, and the session is ${kind} on ${path}`);
  }
  await controller.close();
  await starting;
  return broken;
}

test(`in ${ORDERS} random orders of answers, drops and sign-ins, the newest answer decides and no token that stood is shown after a drop`, async () => {
  jest.useFakeTimers();
  for (let seed = 1; seed <= ORDERS; seed += 1) {
    expect({ seed, broken: await brokenRules(seed) }).toEqual({ seed, broken: [] });
  }
});
