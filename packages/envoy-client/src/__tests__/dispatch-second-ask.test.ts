import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { firstWholeAnswer } from "../second-ask";

const ENDS = ["answer", "refusal", "broken", "unreached", "none"] as const;
type End = (typeof ENDS)[number];

interface Request {
  readonly end: (how: End) => Promise<void>;
  readonly running: () => boolean;
}

const LIMIT = "limit";

function isAnswer(how: string): boolean {
  return how.startsWith("answer") || how.startsWith("refusal");
}

async function outcome(row: {
  readonly silent: boolean;
  readonly mayRepeat: boolean;
  readonly ends: readonly (readonly [request: 0 | 1, how: End])[];
}) {
  const requests: Request[] = [];
  let fire: (() => void) | undefined;
  const result = firstWholeAnswer<string>({
    ask: ({ signal, moved }) => {
      const { promise, resolve, reject } = Promise.withResolvers<string>();
      const name = requests.length === 0 ? "first" : "second";
      let running = true;
      signal.addEventListener("abort", () => {
        running = false;
        reject(new Error(`cut ${name}`));
      });
      requests.push({
        running: () => running,
        end: async (how) => {
          if (!running) return;
          running = false;
          if (isAnswer(how)) resolve(`${how} ${name}`);
          else reject(new Error(`${how === "none" ? LIMIT : how} ${name}`));
          await promise.catch(() => {});
          await Promise.resolve();
        },
      });
      moved();
      return promise;
    },
    broke: (error) => (error as Error).message.startsWith("broken"),
    cancelled: () => false,
    takeSecond: () => row.mayRepeat,
    final: (answer) => !answer.startsWith("refusal"),
    armSilence: (_ms, silent) => {
      fire = silent;
      return () => {
        fire = undefined;
      };
    },
  }).catch((error: Error) => error.message);
  if (row.silent) fire?.();
  for (const [index, how] of row.ends) await requests[index]?.end(how);
  return {
    result: await settled("the read", result),
    sent: requests.length,
    running: requests.filter((request) => request.running()).length,
  };
}

function expected(ends: readonly string[]): string | undefined {
  return (
    ends.find((end) => end.startsWith("answer")) ?? ends.filter(isAnswer).at(-1) ?? ends.at(-1)
  );
}

function told(how: End, name: string): string {
  return `${how === "none" ? LIMIT : how} ${name}`;
}

for (const first of ENDS) {
  test(`one request that ends as ${first} is the result when no repeat is left`, async () => {
    for (const silent of [false, true]) {
      expect(await outcome({ silent, mayRepeat: false, ends: [[0, first]] })).toEqual({
        result: told(first, "first"),
        sent: 1,
        running: 0,
      });
    }
  });

  for (const second of ENDS) {
    test(`a first request that ends as ${first} beside a second that ends as ${second}`, async () => {
      const inTurn = first === "broken";
      expect(
        await outcome({
          silent: false,
          mayRepeat: true,
          ends: [
            [0, first],
            [1, second],
          ],
        })
      ).toEqual({
        result: inTurn
          ? (expected([told(first, "first"), told(second, "second")]) as string)
          : told(first, "first"),
        sent: inTurn ? 2 : 1,
        running: 0,
      });
      for (const order of [
        [
          [0, first],
          [1, second],
        ],
        [
          [1, second],
          [0, first],
        ],
      ] as const) {
        const ends = [...order].sort(([, a], [, b]) => Number(a === "none") - Number(b === "none"));
        expect(await outcome({ silent: true, mayRepeat: true, ends })).toEqual({
          result: expected(
            ends.map(([index, how]) => told(how, index === 0 ? "first" : "second"))
          ) as string,
          sent: 2,
          running: 0,
        });
      }
    });
  }
}
