import { describe, expect, test } from "bun:test";
import { closeSync, openSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { schemaFileFlags } from "./file-flags";
import {
  drained,
  heldFifo,
  lines,
  namedFlagAndBound,
  PARSES,
  pumpedUntil,
  written,
} from "./held-pipe";

const ORDINARY: readonly [read: number, bound: string] = [1_048_577, "1,048,576"];
const UPLOADS: Readonly<Record<string, readonly [read: number, bound: string]>> = {
  "artifact --content-file": [26_214_401, "26,214,400"],
  "api --body-file": [27_262_977, "27,262,976"],
};
const FLOOR = 250;
const ALIASES = ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const makeDirectory = temporaryDirectories("dispatch-file-read-alias-count");
const childEnvironment = { PATH: process.env["PATH"] ?? "", ...bunCacheOff };

const AT_EACH_GO = `${PARSES}
const control = openSync(process.argv[2], "r");
const go = Buffer.alloc(1);
for (const argv of cases) {
  if (readSync(control, go, 0, 1, null) !== 1) break;
  writeSync(1, JSON.stringify(outcome(argv)) + "\\n");
}
`;

describe("the bytes the real reader takes through each stdin alias, counted exactly", () => {
  test("the tool schemas name at least the floor of -file flags", () => {
    expect(schemaFileFlags().length).toBeGreaterThanOrEqual(FLOOR);
  });

  for (const alias of ALIASES) {
    // SLOW(>=2s): one child parses every flag in both argv forms, and the test writes over 600 MiB into the pipe it reads.
    test(`through ${alias}, every -file flag the tool schemas name reads its bound and one byte more in both argv forms, by what the pipe kept`, async () => {
      const flags = schemaFileFlags();
      expect(flags.length).toBeGreaterThanOrEqual(FLOOR);
      const rows = flags.flatMap(({ words, flag, label }) =>
        [[flag, alias], [`${flag}=${alias}`]].map((given) => ({
          argv: [...words, ...given],
          flag,
          label,
        }))
      );
      const cases = join(makeDirectory(), "cases.json");
      writeFileSync(cases, JSON.stringify(rows.map(({ argv }) => argv)));
      const data = heldFifo(makeDirectory());
      const control = heldFifo(makeDirectory());
      const stdin = openSync(data.path, "r");
      const child = Bun.spawn([process.execPath, "-e", AT_EACH_GO, cases, control.path], {
        stdin,
        stdout: "pipe",
        stderr: "pipe",
        env: childEnvironment,
      });
      closeSync(stdin);
      const next = lines(child.stdout);
      const seen: string[] = [];
      const expected: string[] = [];
      try {
        for (const { argv, flag, label } of rows) {
          expect(written(control.held, Buffer.from("g"))).toBe(1);
          const [line, count] = await pumpedUntil(data.held, next());
          const [read, bound] = UPLOADS[label] ?? ORDINARY;
          const named = namedFlagAndBound(flag, bound, JSON.parse(line));
          seen.push(`${argv.join(" ")} read ${count - drained(data.held)}, named ${named}`);
          expected.push(`${argv.join(" ")} read ${read}, named true`);
        }
      } finally {
        child.kill();
        closeSync(data.held);
        closeSync(control.held);
        await child.exited;
      }
      expect(seen).toEqual(expected);
    }, 60_000);
  }
});
