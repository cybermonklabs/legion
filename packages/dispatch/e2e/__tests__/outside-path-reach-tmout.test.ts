import { describe, expect } from "bun:test";
import {
  closedPort,
  closingTarget,
  fakeDispatch,
  holdingTarget,
  lineFor,
  probingRow,
  reachFixtures,
  verdict,
  withoutTools,
} from "./outside-path-reach-fixtures";

const { drive, pathOf } = reachFixtures();

type Via = "stdin" | "fifo" | "substitution";
interface Case {
  tmout: string | undefined;
  via: Via;
  path: "full" | "bare";
  hub: "holding" | "closing";
}

const vias: Via[] = ["stdin", "fifo", "substitution"];
const cases: Case[] = [
  ...["1", "0.5"].flatMap((tmout) =>
    vias.flatMap((via) =>
      (["full", "bare"] as const).map((path): Case => ({ tmout, via, path, hub: "holding" }))
    )
  ),
  { tmout: "1", via: "stdin", path: "full", hub: "closing" },
  ...[undefined, "3"].flatMap((tmout) =>
    vias.map((via): Case => ({ tmout, via, path: "full", hub: "holding" }))
  ),
];

describe.concurrent("outside-path-reach.sh under an inherited TMOUT", () => {
  for (const { tmout, via, path, hub: kind } of cases) {
    probingRow(withoutTools)(
      `reads the whole list through ${via}, its last line sent ${tmout ?? "0"} s after the script ` +
        `was seen reading it, with ${tmout === undefined ? "no TMOUT" : `TMOUT=${tmout}`}, ` +
        `the ${path} PATH and a ${kind} hub`,
      async () => {
        const hub = kind === "holding" ? holdingTarget() : closingTarget();
        const origin = await fakeDispatch();
        try {
          const run = await drive(
            {
              OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
              ...(tmout === undefined ? {} : { TMOUT: tmout }),
            },
            {
              path: path === "bare" ? pathOf("bash", "curl", "sleep") : undefined,
              via,
              stdin: `closed 127.0.0.1 ${await closedPort()}\n`,
              stdinLater: `hub 127.0.0.1 ${hub.port}\n`,
              stdinPause: tmout ?? "0",
            }
          );
          expect(run.stdout).toMatch(/^outside-path-reach: targets .+ \(2\)$/m);
          expect(lineFor(run, "hub")).toContain(" REACHED; ");
          expect(verdict(run)).toBe("FAIL: reached hub");
          expect(run.code).toBe(1);
        } finally {
          hub.stop(true);
          await origin.stop();
        }
      }
    );
  }
});
