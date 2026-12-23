import { describe, expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { shellQuote } from "../../scripts/shell-quote";
import {
  bash,
  blackhole,
  CURL_VERSION_LINE,
  closedPort,
  closingTarget,
  fakeDispatch,
  holdingTarget,
  lineFor,
  locales,
  originProbe,
  probingRow,
  reachFixtures,
  untilExists,
  verdict,
  withoutTools,
} from "./outside-path-reach-fixtures";

const { drive, targets, written, list, pathOf, pathWithCurl, pathRounds, v6Only } = reachFixtures();

const answeredByStandIn = `outside-path-reach: curl ${CURL_VERSION_LINE.split(" ")[1]}\n`;

describe.concurrent("outside-path-reach.sh", () => {
  probingRow(withoutTools)(
    "passes when the origin answers as Dispatch and every target is unreachable, its control read through time_connect",
    async () => {
      const origin = await fakeDispatch();
      try {
        const run = await drive({
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list(),
        });
        expect(lineFor(run, "origin")).toMatch(
          new RegExp(`^control origin 127\\.0\\.0\\.1:${origin.port} REACHED; curl exit 0, `)
        );
        expect(lineFor(run, "closed-a")).toContain(" unreachable; curl exit 7,");
        expect(lineFor(run, "closed-b")).toContain(" unreachable; curl exit 7,");
        expect(verdict(run)).toStartWith("PASS");
        expect(run.stdout).toContain(answeredByStandIn);
        expect(run.code).toBe(0);
        expect(await origin.seen()).toEqual([
          { method: "GET", path: "/healthz", credential: null },
          { method: "GET", path: "/api/v1/projects", credential: null },
          ...Array(5).fill({ method: "GET", path: "/healthz", credential: null }),
        ]);
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "fails naming a target that listens, which is the check's negative control",
    async () => {
      const listening = closingTarget();
      const origin = await fakeDispatch();
      try {
        const run = await drive({
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list(`hub 127.0.0.1 ${listening.port}`),
        });
        expect(lineFor(run, "hub")).toContain(" REACHED; ");
        expect(verdict(run)).toBe("FAIL: reached hub");
        expect(run.code).toBe(1);
      } finally {
        listening.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "reads targets that accept and hold the connection as reached, each round probing them at once",
    async () => {
      const first = holdingTarget();
      const second = holdingTarget();
      const closed = [await closedPort(), await closedPort()];
      const origin = await fakeDispatch();
      try {
        const hosts = {
          origin: `127.0.0.1:${origin.port}`,
          "closed-a": `127.0.0.1:${closed[0]}`,
          "closed-b": `127.0.0.1:${closed[1]}`,
          "nats-a": `127.0.0.1:${first.port}`,
          "nats-b": `127.0.0.1:${second.port}`,
        };
        const { path } = pathRounds(
          hosts,
          [
            'if [ -n "$target" ]; then',
            ...Object.keys(hosts).map(
              (other) => `  [ "$target" = ${other} ] || ${untilExists(`"$rounds/${other}-$round"`)}`
            ),
            `  [ "$round" -ge 5 ] || ${untilExists('"$rounds/sleep-$round"')}`,
            "fi",
          ].join("\n")
        );
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: targets(
              `closed-a 127.0.0.1 ${closed[0]}`,
              `closed-b 127.0.0.1 ${closed[1]}`,
              `nats-a 127.0.0.1 ${first.port}`,
              `nats-b 127.0.0.1 ${second.port}`
            ),
          },
          { path }
        );
        expect(lineFor(run, "nats-a")).toContain(" REACHED; curl exit 28,");
        expect(lineFor(run, "nats-b")).toContain(" REACHED; curl exit 28,");
        expect(probesOf(lineFor(run, "nats-a"))).toEqual(Array(5).fill("REACHED"));
        expect(probesOf(lineFor(run, "nats-b"))).toEqual(Array(5).fill("REACHED"));
        expect(verdict(run)).toBe("FAIL: reached nats-a nats-b");
        expect(run.code).toBe(1);
      } finally {
        first.stop(true);
        second.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "reads a target nothing listens on as unreachable, and passes",
    async () => {
      const port = await closedPort();
      const origin = await fakeDispatch();
      try {
        const run = await drive({
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list(`nats 127.0.0.1 ${port}`),
        });
        expect(lineFor(run, "nats")).toContain(" unreachable; curl exit 7,");
        expect(verdict(run)).toStartWith("PASS");
        expect(run.code).toBe(0);
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "is unknown, never a pass, when Dispatch answers but the probe cannot connect to the origin itself",
    async () => {
      const origin = await fakeDispatch();
      try {
        const path = pathWithCurl(
          `case "$*" in ${originProbe(`http://127.0.0.1:${origin.port}`)}) printf '0.000010 0.000000'; exit 7 ;; esac`
        );
        const run = await drive(
          { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`, OUTSIDE_PATH_TARGETS: await list() },
          { path }
        );
        expect(lineFor(run, "origin")).toContain(" unreachable; curl exit 7,");
        expect(lineFor(run, "closed-a")).toContain(" uncounted (round 1 of 5: ");
        expect(probesOf(lineFor(run, "closed-a"))).toEqual(Array(5).fill("uncounted"));
        expect(verdict(run)).toBe("UNKNOWN: the probe could not connect to the origin itself");
        expect(run.code).toBe(2);
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)("is unknown, never a pass, when a target does not resolve", async () => {
    const origin = await fakeDispatch();
    try {
      const log = written("");
      const path = pathWithCurl(
        `case "$*" in *telnet://does-not-exist.invalid:4222*) echo probe >>${shellQuote(log)}; printf '0.000000 0.000000'; exit 6 ;; esac`
      );
      const run = await drive(
        {
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list("ghost does-not-exist.invalid 4222"),
        },
        { path }
      );
      expect(readFileSync(log, "utf8")).toBe("probe\n".repeat(5));
      expect(lineFor(run, "ghost")).toContain(" unresolved; curl exit 6,");
      expect(run.stdout).toContain(answeredByStandIn);
      expect(verdict(run)).toBe("UNKNOWN: ghost unresolved or unknown");
      expect(run.code).toBe(2);
    } finally {
      await origin.stop();
    }
  });

  probingRow(withoutTools)(
    "bounds each read of the origin, its probe in each round included, by its two settings, and by 3 s to connect and 10 s in all when neither is set",
    async () => {
      const port = await closedPort();
      const origin = `127.0.0.1:${port}`;
      const answered = async (connect: string, read: string, unset = false) => {
        const log = written("");
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://${origin}`,
            OUTSIDE_PATH_TARGETS: await list(),
            OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS: connect,
            OUTSIDE_PATH_ORIGIN_READ_SECONDS: read,
            ...(unset
              ? {
                  BASH_ENV: written(
                    "unset OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS OUTSIDE_PATH_ORIGIN_READ_SECONDS\n"
                  ),
                }
              : {}),
          },
          {
            path: pathWithCurl(
              'case "$*" in\n' +
                `  *http://${origin}/*) printf '%s\\n' "$*" >>${shellQuote(log)} ;;\n` +
                "esac\n" +
                'case "$*" in\n' +
                `  ${originProbe(`http://${origin}`)}) printf '0.000010 0.000100'; exit 0 ;;\n` +
                `  *http://${origin}/healthz) printf 200; exit 0 ;;\n` +
                `  *http://${origin}/api/v1/projects) printf '%s401' '{"code":"NO_IDENTITY"}'; exit 0 ;;\n` +
                "esac"
            ),
          }
        );
        const reads = readFileSync(log, "utf8")
          .trimEnd()
          .split("\n")
          .map((call) => {
            const words = call.split(" ");
            return {
              what: call.includes("%{time_connect}") ? "probe" : "read",
              path: (words.at(-1) ?? "").replace(`http://${origin}`, ""),
              connect: words[words.indexOf("--connect-timeout") + 1],
              read: words[words.indexOf("--max-time") + 1],
            };
          });
        return { reads, verdict: verdict(run), code: run.code };
      };
      const bounded = (connect: string, read: string) => [
        { what: "read", path: "/healthz", connect, read },
        { what: "read", path: "/api/v1/projects", connect, read },
        ...Array(5).fill({ what: "probe", path: "/healthz", connect, read }),
      ];
      const [unset, empty, given] = await Promise.all([
        answered("870", "870", true),
        answered("", ""),
        answered("7", "2"),
      ]);
      expect(unset).toEqual({
        reads: bounded("3", "10"),
        verdict: `PASS: every target is unreachable from this device, and http://${origin} answered as Dispatch`,
        code: 0,
      });
      expect(empty).toEqual(unset);
      expect(given.reads).toEqual(bounded("7", "2"));
      expect(given.code).toBe(0);
    }
  );

  const odd =
    'case "$*" in\n' +
    "  *telnet://exit35.invalid:*) printf '0.000010 0.000000'; exit 35 ;;\n" +
    "  *telnet://blank.invalid:*) exit 28 ;;\n" +
    "  *telnet://slowdns.invalid:*) printf '0.000000 0.000000'; exit 28 ;;\n" +
    "  *telnet://slow.invalid:*) printf '2.966833 0.000000'; exit 28 ;;\n" +
    "esac";

  probingRow(withoutTools)(
    "is unknown, never a pass, when a probe's answer fits no rule or its lookup timed out or ran long",
    async () => {
      const origin = await fakeDispatch();
      try {
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(
              "odd exit35.invalid 4222",
              "blank blank.invalid 4222",
              "slowdns slowdns.invalid 4222",
              "slow slow.invalid 4222"
            ),
          },
          { path: pathWithCurl(odd) }
        );
        expect(lineFor(run, "odd")).toBe(
          "target odd exit35.invalid:4222 UNKNOWN (curl exit 35, time_namelookup 0.000010, time_connect 0.000000); probes: UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN"
        );
        expect(lineFor(run, "blank")).toBe(
          "target blank blank.invalid:4222 UNKNOWN (curl exit 28, time_namelookup , time_connect ); probes: UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN"
        );
        expect(lineFor(run, "slowdns")).toBe(
          "target slowdns slowdns.invalid:4222 unresolved (lookup timed out); curl exit 28, time_namelookup 0.000000, time_connect 0.000000; probes: unresolved, unresolved, unresolved, unresolved, unresolved"
        );
        expect(lineFor(run, "slow")).toBe(
          "target slow slow.invalid:4222 UNKNOWN (the lookup took 2.966833 s of the 3 s to connect, too long to read a timed-out connect as unreachable; curl exit 28, time_connect 0.000000); probes: UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN, UNKNOWN"
        );
        expect(verdict(run)).toBe("UNKNOWN: odd blank slowdns slow unresolved or unknown");
        expect(run.code).toBe(2);
      } finally {
        await origin.stop();
      }
    }
  );

  function pathDropping(port: number, drops: number, answer: string): string {
    return pathRounds(
      { dropped: `127.0.0.1:${port}` },
      `[ "$target" = dropped ] && [ "$round" -le ${drops} ] && { ${answer}; }`
    ).path;
  }

  function probesOf(line: string): string[] {
    return (line.split("; probes: ")[1] ?? "").split(", ");
  }

  probingRow(withoutTools)(
    "probes each target in five rounds and reads it reached when one round of the five connects",
    async () => {
      const holding = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(`lossy 127.0.0.1 ${holding.port}`),
          },
          { path: pathDropping(holding.port, 2, "printf '0.000020 0.000000'; exit 28") }
        );
        expect(lineFor(run, "lossy")).toContain(" REACHED; curl exit 28, ");
        expect(probesOf(lineFor(run, "lossy"))).toEqual([
          "unreachable",
          "unreachable",
          "REACHED",
          "REACHED",
          "REACHED",
        ]);
        expect(verdict(run)).toBe("FAIL: reached lossy");
        expect(run.code).toBe(1);
      } finally {
        holding.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "reads a target unreachable only when all five rounds are, and unknown when one of them is",
    async () => {
      const port = await closedPort();
      const origin = await fakeDispatch();
      try {
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(`flaky 127.0.0.1 ${port}`),
          },
          { path: pathDropping(port, 1, "printf '0.000010 0.000000'; exit 35") }
        );
        expect(lineFor(run, "flaky")).toStartWith(
          `target flaky 127.0.0.1:${port} UNKNOWN (curl exit 35, `
        );
        expect(probesOf(lineFor(run, "flaky"))).toEqual([
          "UNKNOWN",
          "unreachable",
          "unreachable",
          "unreachable",
          "unreachable",
        ]);
        expect(probesOf(lineFor(run, "closed-a"))).toEqual(Array(5).fill("unreachable"));
        expect(verdict(run)).toBe("UNKNOWN: flaky unresolved or unknown");
        expect(run.code).toBe(2);
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "counts a target's round only when the probe connected to the origin in that same round",
    async () => {
      const hub = holdingTarget();
      const refused = "{ printf '0.000010 0.000000'; exit 7; }";
      const origin = await fakeDispatch();
      try {
        const env = { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}` };
        const downPath = pathRounds(
          { origin: `127.0.0.1:${origin.port}`, hub: `127.0.0.1:${hub.port}` },
          "case $target in\n" +
            `  origin) [ "$round" -eq 1 ] || ${refused} ;;\n` +
            `  hub) [ "$round" -eq 1 ] && { printf '0.000020 0.000000'; exit 28; }; ${refused} ;;\n` +
            `  *) case "$*" in *telnet://*) ${refused} ;; esac ;;\n` +
            "esac"
        ).path;
        const oncePath = pathRounds(
          { origin: `127.0.0.1:${origin.port}` },
          `[ "$target" = origin ] && [ "$round" -eq 3 ] && ${refused}`
        ).path;
        const [down, once] = await Promise.all([
          drive(
            { ...env, OUTSIDE_PATH_TARGETS: await list(`hub 127.0.0.1 ${hub.port}`) },
            { path: downPath }
          ),
          drive({ ...env, OUTSIDE_PATH_TARGETS: await list() }, { path: oncePath }),
        ]);
        expect(probesOf(lineFor(down, "origin"))).toEqual([
          "REACHED",
          "unreachable",
          "unreachable",
          "unreachable",
          "unreachable",
        ]);
        expect(lineFor(down, "hub")).toStartWith(
          `target hub 127.0.0.1:${hub.port} uncounted (round 2 of 5: the probe could not connect ` +
            "to the origin in that round, so it proves nothing of this target); curl exit 7, "
        );
        expect(probesOf(lineFor(down, "hub"))).toEqual([
          "unreachable",
          "uncounted",
          "uncounted",
          "uncounted",
          "uncounted",
        ]);
        expect(verdict(down)).toBe(
          "UNKNOWN: the probe could not connect to the origin in rounds 2, 3, 4, 5 of 5, and a " +
            "round without the origin proves nothing of the targets"
        );
        expect(down.code).toBe(2);
        expect(probesOf(lineFor(once, "origin"))).toEqual([
          "REACHED",
          "REACHED",
          "unreachable",
          "REACHED",
          "REACHED",
        ]);
        expect(probesOf(lineFor(once, "closed-a"))).toEqual([
          "unreachable",
          "unreachable",
          "uncounted",
          "unreachable",
          "unreachable",
        ]);
        expect(verdict(once)).toBe(
          "UNKNOWN: the probe could not connect to the origin in round 3 of 5, and a round " +
            "without the origin proves nothing of the targets"
        );
        expect(once.code).toBe(2);
      } finally {
        hub.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "sleeps a whole 6 s between each two of its five rounds, so a target down only in the first round reads reached",
    async () => {
      const hub = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const { path, log } = pathRounds(
          { hub: `127.0.0.1:${hub.port}` },
          `[ "$target" = hub ] && [ "$round" -eq 1 ] && { printf '0.000010 0.000000'; exit 7; }`
        );
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(`hub 127.0.0.1 ${hub.port}`),
          },
          { path }
        );
        expect(probesOf(lineFor(run, "hub"))).toEqual([
          "unreachable",
          "REACHED",
          "REACHED",
          "REACHED",
          "REACHED",
        ]);
        expect(verdict(run)).toBe("FAIL: reached hub");
        expect(run.code).toBe(1);
        expect(readFileSync(log, "utf8")).toBe(
          [1, 2, 3, 4, 5].map((round) => `probe hub ${round}\n`).join("slept 6\n")
        );
      } finally {
        hub.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "is unknown when sleep fails, since the rounds were then not spread apart",
    async () => {
      const path = pathOf("bash", "curl");
      writeFileSync(join(path, "sleep"), `#!${bash}\nexit 1\n`, { mode: 0o755 });
      const origin = await fakeDispatch();
      try {
        const run = await drive(
          { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`, OUTSIDE_PATH_TARGETS: await list() },
          { path }
        );
        expect(verdict(run)).toBe(
          "UNKNOWN: sleep failed between the rounds of probes, so they were not 6 s apart"
        );
        expect(run.code).toBe(2);
      } finally {
        await origin.stop();
      }
    }
  );

  const namesOnly =
    "outside-path-reach: warning: every target is a name, and a name proves only where it " +
    "resolves on this device; list each of our services' addresses on the path as lines of their own";

  probingRow(withoutTools)(
    "warns when the list holds only names, since a name proves only where it resolves here",
    async () => {
      const origin = await fakeDispatch();
      try {
        const env = { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}` };
        const [names, addresses] = await Promise.all([
          drive({
            ...env,
            OUTSIDE_PATH_TARGETS: targets(
              `closed-a localhost ${await closedPort()}`,
              `closed-b localhost ${await closedPort()}`
            ),
          }),
          drive({
            ...env,
            OUTSIDE_PATH_TARGETS: await list(`closed-c localhost ${await closedPort()}`),
          }),
        ]);
        expect(names.stdout.split("\n")).toContain(namesOnly);
        expect(verdict(names)).toStartWith("PASS");
        expect(addresses.stdout).not.toContain("warning");
        expect(verdict(addresses)).toStartWith("PASS");
      } finally {
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)("takes a name written with its trailing dot", async () => {
    const origin = await fakeDispatch();
    try {
      const port = await closedPort();
      const run = await drive(
        {
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: await list(`dotted localhost. ${port}`),
        },
        {
          path: pathWithCurl(
            `case "$*" in *telnet://localhost.:${port}) printf '0.000010 0.000000'; exit 7 ;; esac`
          ),
        }
      );
      expect(lineFor(run, "dotted")).toStartWith(`target dotted localhost.:${port} unreachable; `);
      expect(verdict(run)).toStartWith("PASS");
      expect(run.code).toBe(0);
    } finally {
      await origin.stop();
    }
  });

  probingRow(withoutTools)(
    "reads a list written with a UTF-8 byte-order mark as it reads one without",
    async () => {
      const listening = closingTarget();
      const origin = await fakeDispatch();
      try {
        const run = await drive({
          OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
          OUTSIDE_PATH_TARGETS: targets(`\ufeffhub 127.0.0.1 ${listening.port}`),
        });
        expect(lineFor(run, "hub")).toContain(" REACHED; ");
        expect(verdict(run)).toBe("FAIL: reached hub");
        expect(run.code).toBe(1);
      } finally {
        listening.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "reads a target list given on a pipe, which it can read only once",
    async () => {
      const listening = closingTarget();
      const origin = await fakeDispatch();
      try {
        const closed = await closedPort();
        const run = await drive(
          { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`, OUTSIDE_PATH_TARGETS: "/dev/stdin" },
          { stdin: `closed 127.0.0.1 ${closed}\nhub 127.0.0.1 ${listening.port}\n` }
        );
        expect(run.stdout).toContain("outside-path-reach: targets /dev/stdin (2)\n");
        expect(lineFor(run, "closed")).toContain(" unreachable; ");
        expect(lineFor(run, "hub")).toContain(" REACHED; ");
        expect(verdict(run)).toBe("FAIL: reached hub");
        expect(run.code).toBe(1);
      } finally {
        listening.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "fails naming every reached target, whatever else the run could not see",
    async () => {
      const hub = closingTarget();
      const nats = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const env = { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}` };
        const [beside, blind] = await Promise.all([
          drive(
            {
              ...env,
              OUTSIDE_PATH_TARGETS: await list(
                "odd exit35.invalid 4222",
                `hub 127.0.0.1 ${hub.port}`,
                "slowdns slowdns.invalid 4222",
                `nats 127.0.0.1 ${nats.port}`
              ),
            },
            { path: pathWithCurl(odd) }
          ),
          drive(
            { ...env, OUTSIDE_PATH_TARGETS: await list(`hub 127.0.0.1 ${hub.port}`) },
            {
              path: pathWithCurl(
                `case "$*" in ${originProbe(`http://127.0.0.1:${origin.port}`)}) printf '0.000010 0.000000'; exit 7 ;; esac`
              ),
            }
          ),
        ]);
        expect(verdict(beside)).toBe("FAIL: reached hub nats");
        expect(beside.code).toBe(1);
        expect(lineFor(blind, "origin")).toContain(" unreachable; ");
        expect(verdict(blind)).toBe("FAIL: reached hub");
        expect(blind.code).toBe(1);
      } finally {
        hub.stop(true);
        nats.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "needs only bash, curl and sleep: with no timeout on PATH it still passes, and still fails",
    async () => {
      const path = pathOf("bash", "curl", "sleep");
      const listening = closingTarget();
      const origin = await fakeDispatch();
      try {
        const env = { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}` };
        const [passing, failing] = await Promise.all([
          drive({ ...env, OUTSIDE_PATH_TARGETS: await list() }, { path }),
          drive(
            { ...env, OUTSIDE_PATH_TARGETS: await list(`hub 127.0.0.1 ${listening.port}`) },
            { path }
          ),
        ]);
        expect(passing.stderr).toBe("");
        expect(verdict(passing)).toStartWith("PASS");
        expect(passing.stdout).toContain(answeredByStandIn);
        expect(passing.code).toBe(0);
        expect(lineFor(failing, "hub")).toContain(" REACHED; ");
        expect(verdict(failing)).toBe("FAIL: reached hub");
        expect(failing.code).toBe(1);
      } finally {
        listening.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "reads what the device itself reaches, whatever its curl configuration or proxy says",
    async () => {
      const holding = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const env = { OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}` };
        const nats = `nats localhost ${holding.port}`;
        const [credentials, resolve, proxy] = await Promise.all([
          drive(
            { ...env, OUTSIDE_PATH_TARGETS: await list() },
            {
              curlrc:
                'header = "Authorization: Bearer from-curlrc"\nheader = "Cookie: dsession=from-curlrc"\n',
            }
          ),
          drive(
            { ...env, OUTSIDE_PATH_TARGETS: await list(nats) },
            { curlrc: `resolve = localhost:${holding.port}:${blackhole.host}\n` }
          ),
          drive({
            ...env,
            OUTSIDE_PATH_TARGETS: await list(nats),
            ALL_PROXY: `socks5://127.0.0.1:${await closedPort()}`,
            NO_PROXY: "127.0.0.1",
          }),
        ]);
        expect(verdict(credentials)).toStartWith("PASS");
        expect(credentials.code).toBe(0);
        expect((await origin.seen()).filter((request) => request.credential !== null)).toEqual([]);
        expect(lineFor(resolve, "nats")).toContain(" REACHED; ");
        expect(verdict(resolve)).toBe("FAIL: reached nats");
        expect(lineFor(proxy, "nats")).toContain(" REACHED; ");
        expect(verdict(proxy)).toBe("FAIL: reached nats");
      } finally {
        holding.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "takes an https origin on its default port or an IPv6 origin, and an IPv6 target, in brackets",
    async () => {
      const path = pathWithCurl(
        'case "$*" in\n' +
          `  ${["https://dispatch-outside.example", "https://[fd00::1]", "https://[fd00::1]:8443"].map(originProbe).join(" | ")})\n` +
          "    printf '0.000010 0.000100'; exit 0 ;;\n" +
          "  */healthz*) printf 200; exit 0 ;;\n" +
          `  */api/v1/projects*) printf '%s401' '{"code":"NO_IDENTITY"}'; exit 0 ;;\n` +
          "  *'telnet://[::1]:4222'*) printf '0.000010 0.000000'; exit 7 ;;\n" +
          "esac"
      );
      const runs = await Promise.all(
        (
          [
            ["https://dispatch-outside.example", "dispatch-outside.example:443"],
            ["https://[fd00::1]", "[fd00::1]:443"],
            ["https://[fd00::1]:8443/", "[fd00::1]:8443"],
          ] as const
        ).map(async ([origin, control]) => ({
          control,
          run: await drive(
            { OUTSIDE_ORIGIN: origin, OUTSIDE_PATH_TARGETS: await list("v6 ::1 4222") },
            { path }
          ),
        }))
      );
      for (const { control, run } of runs) {
        expect(lineFor(run, "origin")).toStartWith(`control origin ${control} REACHED; `);
        expect(lineFor(run, "v6")).toStartWith("target v6 [::1]:4222 unreachable; ");
        expect(verdict(run)).toStartWith("PASS");
        expect(run.code).toBe(0);
      }
    }
  );

  probingRow(withoutTools)(
    "takes CRLF line endings, tabs between fields and comments, and reads every target",
    async () => {
      const holding = holdingTarget();
      const origin = await fakeDispatch();
      try {
        const closed = await closedPort();
        const where = written(
          `closed 127.0.0.1 ${closed} # Zurich, Are ~ {x} | 'y'\r\n` +
            `hub\t127.0.0.1\t${holding.port}\t# o\r\n`
        );
        const runs = await Promise.all(
          locales.map(async (locale) => ({
            locale,
            run: await drive({
              OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
              OUTSIDE_PATH_TARGETS: where,
              LC_ALL: locale,
            }),
          }))
        );
        for (const { locale, run } of runs) {
          expect({
            locale,
            closed: run.stdout.includes(`target closed 127.0.0.1:${closed} unreachable; `),
            hub: run.stdout.includes(`target hub 127.0.0.1:${holding.port} REACHED; `),
            said: verdict(run),
            code: run.code,
          }).toEqual({ locale, closed: true, hub: true, said: "FAIL: reached hub", code: 1 });
        }
      } finally {
        holding.stop(true);
        await origin.stop();
      }
    }
  );

  probingRow(withoutTools)(
    "takes an IPv6 address that is not IPv4-mapped, ffff in a later group and ::7f00:1 included",
    async () => {
      const origin = await fakeDispatch();
      try {
        const taken = [
          "::1",
          "0:0:0:0:0:0:0:1",
          "fd00::1",
          "fd7a:115c:a1e0::a136:6940",
          "2001:db8::ffff:1",
          "::7f00:1",
        ];
        const run = await drive(
          {
            OUTSIDE_ORIGIN: `http://127.0.0.1:${origin.port}`,
            OUTSIDE_PATH_TARGETS: await list(...taken.map((host, at) => `v6-${at} ${host} 4222`)),
          },
          { path: v6Only() }
        );
        expect(
          taken.map((host, at) =>
            lineFor(run, `v6-${at}`).startsWith(`target v6-${at} [${host}]:4222 unreachable; `)
          )
        ).toEqual(taken.map(() => true));
        expect(verdict(run)).toStartWith("PASS");
        expect(run.code).toBe(0);
      } finally {
        await origin.stop();
      }
    }
  );
});
