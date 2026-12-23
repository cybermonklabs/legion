import { describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { shellQuote } from "../../scripts/shell-quote";
import {
  blackhole,
  curl,
  fakeDispatch,
  holdingTarget,
  lineFor,
  probingRow,
  reachFixtures,
  verdict,
  withoutTools,
} from "./outside-path-reach-fixtures";

const { scratch, drive, list, pathWithCurl } = reachFixtures();

async function blackholeDrops(): Promise<string | null> {
  if (withoutTools) return "bash or curl is missing";
  const child = Bun.spawn(
    [
      curl,
      "-q",
      "--noproxy",
      "*",
      "-g",
      "-sS",
      "-o",
      "/dev/null",
      "--connect-timeout",
      "3",
      "--max-time",
      "5",
      "-w",
      "%{time_namelookup} %{time_connect}",
      `telnet://${blackhole.host}:${blackhole.port}`,
    ],
    { env: { LC_ALL: "C" }, stdin: "ignore", stderr: "pipe", stdout: "pipe" }
  );
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  const [lookup = "", connect = ""] = stdout.trim().split(" ");
  if (code === 28 && /[1-9]/.test(lookup) && /^0\.0+$/.test(connect)) return null;
  if (code === 7) {
    return (
      `${blackhole.host}:${blackhole.port} was refused at once here (curl exit 7, "${stdout.trim()}"): ` +
      "this network rejects that address rather than dropping it, so the blackholed rows cannot run"
    );
  }
  throw new Error(
    `the blackhole probe of ${blackhole.host}:${blackhole.port} gave curl exit ${code}, ` +
      `"${stdout.trim()}": neither a drop nor a refusal, so this host cannot run these rows`
  );
}
const blackholeSkip = await blackholeDrops();
if (process.env.DISPATCH_REQUIRE_BLACKHOLE === "1" && blackholeSkip !== null) {
  throw new Error(`The blackhole tests must run: ${blackholeSkip}.`);
}
if (blackholeSkip !== null) console.warn(`Skipped the blackholed rows: ${blackholeSkip}.`);

describe.concurrent("outside-path-reach.sh", () => {
  probingRow(withoutTools || blackholeSkip !== null)(
    "reads a blackholed address as unreachable and passes, curl's own timeouts bounding each probe of it",
    async () => {
      const asked = join(scratch, `asked-${randomUUID()}`);
      const origin = await fakeDispatch();
      try {
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(`blackhole ${blackhole.host} ${blackhole.port}`),
          },
          {
            path: pathWithCurl(
              `case "$*" in *telnet://${blackhole.host}:${blackhole.port}) echo " $* " >>${shellQuote(asked)} ;; esac`
            ),
          }
        );
        expect(lineFor(run, "blackhole")).toContain(" unreachable; curl exit 28,");
        expect(lineFor(run, "blackhole")).toEndWith(
          "; probes: unreachable, unreachable, unreachable, unreachable, unreachable"
        );
        expect(verdict(run)).toStartWith("PASS");
        expect(run.code).toBe(0);
        expect(
          readFileSync(asked, "utf8")
            .trimEnd()
            .split("\n")
            .map((call) => [
              call.includes(" --connect-timeout 3 "),
              call.includes(" --max-time 5 "),
            ])
        ).toEqual(Array(5).fill([true, true]));
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools || blackholeSkip !== null)(
    "fails the blackholed run once the holding target is added beside it",
    async () => {
      const holding = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const run = await drive({
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list(
            `blackhole ${blackhole.host} ${blackhole.port}`,
            `nats 127.0.0.1 ${holding.port}`
          ),
        });
        expect(lineFor(run, "blackhole")).toContain(" unreachable; ");
        expect(lineFor(run, "nats")).toContain(" REACHED; ");
        expect(verdict(run)).toBe("FAIL: reached nats");
        expect(run.code).toBe(1);
      } finally {
        holding.stop(true);
        await origin.stop();
      }
    }
  );
});
