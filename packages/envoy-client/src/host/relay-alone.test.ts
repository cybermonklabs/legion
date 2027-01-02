import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { pathWait } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import { SESSION } from "../../test/native/hub-bench";
import { PATH_SERVERS, pathToken } from "../../test/native/path-token";
import type { NatsToken, NatsTokenFunctions } from "../nats-credential";
import { relayAlone } from "./transport-path";

beforeEach(() => jest.useFakeTimers());
afterEach(() => jest.useRealTimers());

const LEGACY = ["legacy", ""] as const;
const NATIVE = ["native", ""] as const;
const TRY_AGAIN = ["", "try_again"] as const;
const SILENT = ["", ""] as const;
type Answer = readonly [path: string, problem: string];
const WAIT_MS = pathWait(0.5);

class Broker implements NatsTokenFunctions {
  mints = 0;
  trades = 0;
  #held: NatsToken | undefined;
  readonly #name: string;
  readonly #answers: Answer[];

  constructor(name: string, ...answers: Answer[]) {
    this.#name = name;
    this.#answers = answers;
  }

  readonly trade = async (): Promise<NatsToken> => {
    this.trades += 1;
    if (this.#held === undefined) {
      this.mints += 1;
      const [path, problem] = this.#answers.shift() ?? this.#noAnswer();
      this.#held = pathToken(`${this.#name}-${this.mints}`, path, problem);
    }
    return this.#held;
  };
  readonly held = (): NatsToken | undefined => this.#held;
  readonly drop = ({ token }: NatsToken): void => {
    if (this.#held?.token.accessToken === token.accessToken) this.#held = undefined;
  };

  forget(): void {
    this.#held = undefined;
  }

  #noAnswer(): never {
    throw new Error(`the broker has no further answer for ${this.#name}`);
  }
}

function rig(
  answers: readonly Answer[],
  { wasNative = false, waits = true, random = (): number => 0.5 } = {}
) {
  const named = new Broker("named", ...answers);
  const silent = new Broker("silent", SILENT, SILENT);
  const told: string[] = [];
  const tokens = relayAlone({
    tell: (text) => told.push(text),
    wasNative: async () => wasNative,
    waits,
    random,
  })({ servers: PATH_SERVERS.relay, named, silent });
  const waiting = async () => {
    const taken: string[] = [];
    void tokens.trade(undefined, true).then(({ token }) => taken.push(token.accessToken));
    await turn();
    return taken;
  };
  return { named, silent, told, tokens, waiting };
}

async function pass(ms: number): Promise<void> {
  jest.advanceTimersByTime(ms);
  await turn();
}

describe("a session without an address for the native path", () => {
  test.each([
    ["the relay", LEGACY],
    ["nothing", SILENT],
  ] as const)("connects with a token that names %s", async (_named, answer) => {
    const { silent, told, tokens, waiting } = rig([answer]);
    expect(await waiting()).toEqual(["named-1"]);
    expect(tokens.held(SESSION)?.token.accessToken).toBe("named-1");
    expect([silent.trades, told]).toEqual([0, []]);
  });

  test("that is told native says so once, asks again after each wait, and says once that messages arrive again by the relay", async () => {
    const { named, silent, told, tokens, waiting } = rig([NATIVE, NATIVE, LEGACY]);
    const taken = await waiting();
    await pass(WAIT_MS - 1);
    expect([named.mints, tokens.held(SESSION)]).toEqual([1, undefined]);
    await pass(1);
    expect([named.mints, taken]).toEqual([2, []]);
    await pass(WAIT_MS);
    expect([named.mints, taken]).toEqual([3, ["named-3"]]);
    expect([silent.trades, told.length]).toEqual([0, 1]);
    for (let at = 0; at < 2; at += 1) tokens.stood?.(await tokens.trade());
    expect(told.slice(1)).toEqual(["Messages arrive again."]);
  });

  test("draws each wait between 20 and 40 s", async () => {
    const numbers = [0, 1];
    const random = () => numbers.shift() ?? 0.5;
    const { named, waiting } = rig([NATIVE, NATIVE, LEGACY], { random });
    const taken = await waiting();
    for (const [waitMs, mints] of [
      [20_000, 1],
      [40_000, 2],
    ] as const) {
      await pass(waitMs - 1);
      expect(named.mints).toBe(mints);
      await pass(1);
      expect(named.mints).toBe(mints + 1);
    }
    expect(taken).toEqual(["named-3"]);
  });

  test("asks no sooner than that, however often a host that comes back by itself does so", async () => {
    const { named, told, tokens } = rig([NATIVE, LEGACY], { waits: false });
    for (let at = 0; at < 3; at += 1) await expect(tokens.trade(undefined, true)).rejects.toThrow();
    expect([named.mints, told.length]).toEqual([1, 1]);
    await pass(WAIT_MS);
    expect((await tokens.trade()).token.accessToken).toBe("named-2");
  });

  test("says nothing while its connection stands, and does once the relay refuses it", async () => {
    const { named, told, tokens } = rig([LEGACY, NATIVE]);
    const first = await tokens.trade();
    tokens.stood?.(first);
    named.drop(first);
    await expect(tokens.trade()).rejects.toThrow();
    expect(told).toEqual([]);
    tokens.refused?.(first);
    await expect(tokens.trade()).rejects.toThrow();
    expect(told).toHaveLength(1);
  });
});

describe("a session that is told to try again", () => {
  test("connects at once, with one more trade for each such answer", async () => {
    const { named, silent, told, tokens, waiting } = rig([TRY_AGAIN, TRY_AGAIN, LEGACY]);
    expect(await waiting()).toEqual(["silent-1"]);
    for (let at = 0; at < 3; at += 1) {
      expect(tokens.held(SESSION)?.token.accessToken).toBe("silent-1");
      expect((await tokens.trade()).token.accessToken).toBe("silent-1");
    }
    expect([named.mints, silent.trades, told]).toEqual([1, 1, []]);

    for (const broker of [named, silent]) broker.forget();
    expect((await tokens.trade()).token.accessToken).toBe("silent-2");
    expect([named.mints, silent.trades]).toEqual([2, 2]);
    named.forget();
    expect((await tokens.trade()).token.accessToken).toBe("named-3");
  });

  test("waits as long where its own record says that it was on native", async () => {
    const { named, silent, told, tokens, waiting } = rig([TRY_AGAIN, LEGACY], { wasNative: true });
    const taken = await waiting();
    await pass(WAIT_MS - 1);
    expect([named.mints, silent.trades, taken]).toEqual([1, 0, []]);
    expect([tokens.held(SESSION), told.length]).toEqual([undefined, 1]);
    await pass(1);
    expect(taken).toEqual(["named-2"]);
  });

  test("waits as well once the relay has refused the token of that further trade", async () => {
    const { named, silent, told, tokens, waiting } = rig([TRY_AGAIN, TRY_AGAIN, LEGACY]);
    const refused = await tokens.trade();
    tokens.refused?.(refused);
    expect(tokens.held(SESSION)).toBeUndefined();
    tokens.drop(refused);
    for (let at = 0; at < 3; at += 1) await expect(tokens.trade()).rejects.toThrow();
    const taken = await waiting();
    await pass(WAIT_MS);
    expect([named.mints, silent.trades, taken, told.length]).toEqual([2, 1, [], 1]);
    await pass(WAIT_MS);
    expect([silent.trades, taken]).toEqual([1, ["named-3"]]);
  });

  test("does not wait where the relay refused that token only because it had ended", async () => {
    const { named, silent, tokens } = rig([TRY_AGAIN, TRY_AGAIN]);
    const ended = await tokens.trade();
    await pass(ended.token.expiresAt.getTime() - Date.now());
    tokens.refused?.(ended);
    tokens.drop(ended);
    named.forget();
    expect((await tokens.trade()).token.accessToken).toBe("silent-2");
    expect(silent.trades).toBe(2);
  });
});
