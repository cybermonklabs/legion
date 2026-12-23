import { afterEach, expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  advancingWaits,
  STAND_IN_USER_CODE,
  stubDeviceLoginBroker,
} from "../../test/device-logins";
import { finishDeviceLogin, startDeviceLogin } from "../device-login";
import { wholeMillisecondsOf } from "../device-login-reach";

const PERSON = "ada@example.com";
const HOST = "adas-laptop.local";

const makeDirectory = temporaryDirectories("device-login-reach");

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

function broker(options: Parameters<typeof stubDeviceLoginBroker>[0] = {}) {
  const stub = stubDeviceLoginBroker(options);
  stops.push(stub.stop);
  return stub;
}

function loginPath(): string {
  return join(makeDirectory(), "legion", "device-login.json");
}

const until = "; no device login works at that broker until";
const shorter = "its poll interval is a millisecond or more shorter than";
const upTo = "its poll interval counted up to a whole millisecond";
const downTo = "its codes' lifetime counted down to a whole millisecond";
const floor =
  "its codes live a millisecond or more longer than 1 s, the least poll interval this machine keeps";
const outlivesInterval = "its codes live a millisecond or more longer than its poll interval";
const noInterval =
  "its codes live a millisecond or more longer than 5 s, or a millisecond or more longer than both 1 s and a poll interval it names, counted up to a whole millisecond";
const noIntervalShorter =
  "it names a poll interval a millisecond or more shorter than its codes' lifetime, or its codes live a millisecond or more longer than 5 s";
const pastHour = `${shorter} an hour and its codes live a millisecond or more longer than both 1 s and that interval, counted up to a whole millisecond`;

test("a code is polled at the broker's interval, once a second at least, every 5 s where it names none", async () => {
  for (const [interval, wait] of [
    [0.001, 1_000],
    [null, 5_000],
    [90, 90_000],
  ] as const) {
    const stub = broker({ interval });
    const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
    const waits: number[] = [];
    await finishDeviceLogin(started, {
      path: loginPath(),
      sleep: async (ms) => {
        waits.push(ms);
      },
    });
    expect(waits, String(interval)).toEqual([wait]);
  }
});

// If this test fails because it is brittle, delete it.
test("a broker's code no poll could reach is refused before it is shown, naming the cause", async () => {
  const lapses = `: the code would lapse before its first poll${until}`;
  const apart = `, under two milliseconds apart: the code would lapse before its first poll, as this machine counts a poll's wait up and a code's end down to a whole millisecond${until}`;
  for (const [options, says] of [
    [
      { interval: 1_800 },
      `a device code that lives 600 s, with a poll interval of 1800 s${lapses} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 600 },
      `a device code that lives 600 s, with a poll interval of 600 s${lapses} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 1_800, expiresIn: 600.0005 },
      `a device code that lives 600.0005 s, with a poll interval of 1800 s${lapses} ${shorter} 600 s, ${downTo}`,
    ],
    [
      { interval: 5_000, expiresIn: 7_200 },
      `a poll interval of 5000 s, and this machine polls a device code for an hour at most${lapses} ${shorter} an hour`,
    ],
    [
      { interval: 1e21 },
      `a device code that lives 600 s, with a poll interval of 1000000000000000000000 s${lapses} ${shorter} its codes' lifetime`,
    ],
    [
      { expiresIn: 0 },
      `a device code that had already lapsed, with a poll interval of 1 s${until} ${floor}`,
    ],
    [
      { interval: null, expiresIn: 0 },
      `a device code that had already lapsed, with no poll interval, so one of 5 s${until} ${noInterval}`,
    ],
    [
      { interval: 5_000, expiresIn: 0 },
      `a device code that had already lapsed, with a poll interval of 5000 s${until} ${pastHour}`,
    ],
    [
      { interval: null, expiresIn: 3 },
      `a device code that lives 3 s, with no poll interval, so one of 5 s${lapses} ${noIntervalShorter}`,
    ],
    [
      { interval: 0.25, expiresIn: 1 },
      `a device code that lives 1 s, with a poll interval of 0.25 s, so one of 1 s${lapses} ${floor}`,
    ],
    [
      { interval: 0.0004, expiresIn: 1 },
      `a device code that lives 1 s, with a poll interval of 0.0004 s, so one of 1 s${lapses} ${floor}`,
    ],
    [
      { interval: 1.0005, expiresIn: 1 },
      `a device code that lives 1 s, with a poll interval of 1.0005 s${lapses} its codes live a millisecond or more longer than 1.001 s, ${upTo}`,
    ],
    [
      { interval: 2, expiresIn: 1e-9 },
      `a device code that lives 0.000000001 s, with a poll interval of 2 s${lapses} ${outlivesInterval}`,
    ],
    [
      { interval: 2, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 2 s${lapses} ${outlivesInterval}`,
    ],
    [
      { interval: null, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with no poll interval, so one of 5 s${lapses} ${noInterval}`,
    ],
    [
      { interval: null, expiresIn: 1 },
      `a device code that lives 1 s, with no poll interval, so one of 5 s${lapses} ${noInterval}`,
    ],
    [
      { interval: 1.0005, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 1.0005 s${lapses} its codes live a millisecond or more longer than 1.001 s, ${upTo}`,
    ],
    [
      { interval: 1.0009, expiresIn: 1.0002 },
      `a device code that lives 1.0002 s, with a poll interval of 1.0009 s${lapses} its codes live a millisecond or more longer than 1.001 s, ${upTo}`,
    ],
    [
      { interval: 1.001, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 1.001 s${lapses} ${outlivesInterval}`,
    ],
    [
      { interval: 5_000, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 5000 s${lapses} ${pastHour}`,
    ],
    [
      { interval: 3_599.9995, expiresIn: 0.5 },
      `a device code that lives 0.5 s, with a poll interval of 3599.9995 s${lapses} ${pastHour}`,
    ],
    [
      { interval: 5, expiresIn: 5.0005 },
      `a device code that lives 5.0005 s, with a poll interval of 5 s${apart} ${shorter} 5 s, ${downTo}`,
    ],
    [
      { interval: 4.9997, expiresIn: 5 },
      `a device code that lives 5 s, with a poll interval of 4.9997 s${apart} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 4.9997, expiresIn: 5.0005 },
      `a device code that lives 5.0005 s, with a poll interval of 4.9997 s${apart} ${shorter} 5 s, ${downTo}`,
    ],
    [
      { interval: 4.9995, expiresIn: 5 },
      `a device code that lives 5 s, with a poll interval of 4.9995 s${apart} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 1.0005, expiresIn: 1.001 },
      `a device code that lives 1.001 s, with a poll interval of 1.0005 s${apart} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 1.0005, expiresIn: 1.0015 },
      `a device code that lives 1.0015 s, with a poll interval of 1.0005 s${apart} ${shorter} 1.001 s, ${downTo}`,
    ],
    [
      { interval: 2.0005, expiresIn: 2.001 },
      `a device code that lives 2.001 s, with a poll interval of 2.0005 s${apart} ${shorter} its codes' lifetime`,
    ],
    [
      { interval: 3_599.9995, expiresIn: 7_200 },
      `a poll interval of 3599.9995 s, and this machine polls a device code for an hour at most${apart} ${shorter} an hour`,
    ],
    [
      { interval: 0.5, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 0.5 s, so one of 1 s${apart} ${floor}`,
    ],
    [
      { interval: 1, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 1 s${apart} ${floor}`,
    ],
    [
      { interval: 1.0002, expiresIn: 1.0005 },
      `a device code that lives 1.0005 s, with a poll interval of 1.0002 s${apart} its codes live a millisecond or more longer than 1.001 s, ${upTo}`,
    ],
    [
      { interval: null, expiresIn: 5.0005 },
      `a device code that lives 5.0005 s, with no poll interval, so one of 5 s${apart} it names a poll interval a millisecond or more shorter than 5 s, ${downTo}, or its codes live a millisecond or more longer than 5 s`,
    ],
  ] as const) {
    const stub = broker(options);
    const refusal = await startDeviceLogin({
      brokerUrl: stub.url,
      person: PERSON,
      host: HOST,
    }).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refusal?.message, says).toStartWith("the secrets broker at ");
    expect(refusal?.message, says).toEndWith(`answered ${says}`);
    expect(refusal?.message, says).not.toContain(STAND_IN_USER_CODE);
    expect(stub.polls, says).toHaveLength(0);
  }
  const inside = broker({ interval: 599 });
  const started = await startDeviceLogin({ brokerUrl: inside.url, person: PERSON, host: HOST });
  expect(started.userCode).toBe(STAND_IN_USER_CODE);
});

// If this test fails because it is brittle, delete it.
test("a broker that meets the limit a refusal names is shown its code, and one short of it is not", async () => {
  const answer = async (options: Parameters<typeof broker>[0]): Promise<string> =>
    startDeviceLogin({ brokerUrl: broker(options).url, person: PERSON, host: HOST }).then(
      () => "shown",
      (error: unknown) => (error as Error).message
    );
  for (const [refused, cure, meets, short] of [
    [
      { interval: 1.0005, expiresIn: 1 },
      `its codes live a millisecond or more longer than 1.001 s, ${upTo}`,
      { interval: 1.0005, expiresIn: 1.002 },
      { interval: 1.0005, expiresIn: 1.0015 },
    ],
    [
      { interval: null, expiresIn: 1 },
      noInterval,
      { interval: 1.0005, expiresIn: 1.002 },
      { interval: 1.0005, expiresIn: 1.0015 },
    ],
    [
      { interval: 2, expiresIn: 0.5 },
      outlivesInterval,
      { interval: 2, expiresIn: 2.001 },
      { interval: 2, expiresIn: 2.0005 },
    ],
    [
      { interval: 1_800 },
      `${shorter} its codes' lifetime`,
      { interval: 599.999 },
      { interval: 599.9995 },
    ],
    [
      { interval: 1_800, expiresIn: 600.0005 },
      `${shorter} 600 s, ${downTo}`,
      { interval: 599.999, expiresIn: 600.0005 },
      { interval: 600.0002, expiresIn: 600.0005 },
    ],
    [
      { interval: null, expiresIn: 3 },
      noIntervalShorter,
      { interval: 2.999, expiresIn: 3 },
      { interval: 2.9995, expiresIn: 3 },
    ],
    [
      { interval: null, expiresIn: 3 },
      noIntervalShorter,
      { interval: null, expiresIn: 5.001 },
      { interval: null, expiresIn: 5.0005 },
    ],
    [
      { interval: 5_000, expiresIn: 7_200 },
      `${shorter} an hour`,
      { interval: 3_599.999, expiresIn: 7_200 },
      { interval: 3_599.9995, expiresIn: 7_200 },
    ],
    [
      { interval: 5_000, expiresIn: 0.5 },
      pastHour,
      { interval: 0.5, expiresIn: 1.001 },
      { interval: 0.5, expiresIn: 0.8 },
    ],
    [
      { interval: 3_599.9995, expiresIn: 0.5 },
      pastHour,
      { interval: 3_599.999, expiresIn: 3_600 },
      { interval: 3_599.9995, expiresIn: 3_600.0005 },
    ],
    [
      { interval: 1, expiresIn: 1 },
      floor,
      { interval: 1, expiresIn: 1.001 },
      { interval: 1, expiresIn: 1.0005 },
    ],
  ] as const) {
    const row = JSON.stringify(refused);
    expect(await answer(refused), row).toEndWith(`${until} ${cure}`);
    expect(await answer(meets), `${row}, met by ${JSON.stringify(meets)}`).toBe("shown");
    expect(await answer(short), `${row}, short at ${JSON.stringify(short)}`).toContain(`${until} `);
  }
});

// If this test fails because it is brittle, delete it.
test("the start and the poll agree on which code a poll reaches, to the millisecond", async () => {
  const base = await startDeviceLogin({ brokerUrl: broker().url, person: PERSON, host: HOST });
  const now = Date.now();
  const still = spyOn(Date, "now").mockReturnValue(now);
  try {
    for (const [interval, expiresIn, reached] of [
      [5, 5, false],
      [5, 5.0005, false],
      [5, 5.002, true],
      [1.0002, 1.0005, false],
      [2, 1.0005, false],
      [1.001, 1.001, false],
      [0.25, 1, false],
      [599, 600, true],
      [4.9997, 5, false],
      [4.9997, 5.0005, false],
      [4.9995, 5, false],
      [4.9997, 5.001, true],
      [1.0005, 1.001, false],
      [1.0005, 1.002, true],
      [2.0005, 2.001, false],
      [1.0999999999999999, 1.1, false],
      [1.0999999999999999, 1.101, true],
      [1.0999999999999999, 1.0999999999999999, false],
      [1, 1.0009999999999997, false],
      [1000, 18446744974, true],
    ] as const) {
      const row = `${interval} s against ${expiresIn} s`;
      const stub = broker({ interval, expiresIn });
      const shown = await startDeviceLogin({
        brokerUrl: stub.url,
        person: PERSON,
        host: HOST,
      }).then(
        (started) => started,
        () => null
      );
      const handed = shown ?? {
        ...base,
        brokerUrl: stub.url,
        intervalSeconds: Math.max(interval, 1),
        expiresAt: new Date(now + wholeMillisecondsOf(expiresIn)),
      };
      const { waits, sleep, clock } = advancingWaits();
      const polled = await finishDeviceLogin(handed, { path: loginPath(), sleep, clock }).then(
        () => "kept",
        (error: unknown) => (error as Error).message
      );
      expect(shown === null, row).toBe(!reached);
      expect(waits, row).toHaveLength(reached ? 1 : 0);
      expect(polled, row).toEqual(
        reached ? "kept" : expect.stringContaining("no poll could reach it")
      );
      expect(stub.polls, row).toHaveLength(reached ? 1 : 0);
    }
  } finally {
    still.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("the poll waits at least the interval, to a whole millisecond", async () => {
  const base = await startDeviceLogin({ brokerUrl: broker().url, person: PERSON, host: HOST });
  const now = Date.now();
  const still = spyOn(Date, "now").mockReturnValue(now);
  try {
    for (const [intervalSeconds, wait] of [
      [5, 5_000],
      [4.9997, 5_000],
      [1.001, 1_001],
      [1.0005, 1_001],
      [2.007, 2_007],
      [1.0999999999999999, 1_100],
    ] as const) {
      const waits: number[] = [];
      await finishDeviceLogin(
        { ...base, intervalSeconds, expiresAt: new Date(now + 600_000) },
        {
          path: loginPath(),
          sleep: async (ms) => {
            waits.push(ms);
            throw new Error("the first wait");
          },
        }
      ).catch(() => undefined);
      expect(waits, `${intervalSeconds} s`).toEqual([wait]);
    }
  } finally {
    still.mockRestore();
  }
});
