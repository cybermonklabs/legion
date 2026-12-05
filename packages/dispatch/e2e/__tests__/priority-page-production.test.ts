/** What `e2e/acceptance/priority-page-production.sh` decides, the look at production's priority
 *  page that the check c-paged-page-production runs: each look that waits (exit 3), each look that
 *  cannot measure (exit 2), and the verdict a look reads from the browser run and the probe's
 *  access log lines (exit 0 or 1).
 *
 *  Every row runs the script with stand-ins for each program that reaches past this host, as
 *  `priority-list-production.test.ts` does (`production-look-fixture.ts`'s `standInFunctions`):
 *  `curl`, which answers /healthz and the priorities and records each URL; `gh`, which answers
 *  GitHub's compare; `gcloud`, which answers the read of the fleet's announcement with the row's
 *  entries and each read of the access log with the row's lines, the probe id its filter names put
 *  in each; `sleep`, which records its argument and returns at once; `bunx`, the browser run,
 *  which records the user agent and the priority the script hands it and writes the row's
 *  record of the loads where the script asks for it; and, where a row names one, `date`, the
 *  host's clock. */

import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  type Announcement,
  announcementAnswer,
  announcementEntry,
  curlArguments,
  dispatchPackage,
  distinct,
  fleetSha,
  gcloudRecord,
  gh,
  healthz,
  lookEnv,
  type Printed,
  printed,
  probeLineWith,
  probeLogAnswer,
  recorded,
  requestLine,
  requiredInputs,
  said,
  stamp,
  standInFunctions,
  times,
} from "./production-look-fixture";

const directories = temporaryDirectories("priority-page-production");

const required: Readonly<Record<string, string>> = {
  ...requiredInputs,
  DISPATCH_TOKEN: "not-a-real-bearer",
};

/** GET /api/v1/priorities as the stand-in answers it: the second priority holds the most open
 *  issues, 609, counted over every status of `work.by_status`, which names the open ones alone. */
const priorities = JSON.stringify({
  priorities: [
    { id: "small-priority", work: { by_status: { todo: 3, in_progress: 1 } } },
    {
      id: "largest-priority",
      work: { by_status: { todo: 400, in_progress: 100, backlog: 100, icebox: 9 } },
    },
  ],
});

/** One load as the browser run records it (`e2e/priority-page-production.e2e.ts`). */
interface Load {
  readonly sent: number;
  readonly behind: number;
  readonly limits: readonly (number | null)[];
  readonly readMs: number;
  readonly firstRowMs: number | null;
}
const pagedLoad: Load = { sent: 1, behind: 1, limits: [200], readMs: 40, firstRowMs: 700 };

/** What the stand-ins answer in one look. */
interface Production {
  readonly compare?: string;
  readonly announcement?: Announcement;
  /** The browser run's record, or undefined for a run that writes none. */
  readonly browser?: { signedIn: boolean; stopped: number | null; loads: readonly Load[] };
  readonly sendsNothing?: boolean;
  /** The access log's lines, `@PROBE@` standing for the probe id. */
  readonly log?: readonly string[];
  /** What the host's clock answers `date -u +%s`, where a row names it; else the clock's own. */
  readonly clock?: string;
}

/** An access log line of a read behind the first rows that took `elapsed`. */
function line(elapsed: number, status = 200): string {
  return requestLine({
    method: "GET",
    route: "/api/v1/issues",
    path: "/api/v1/issues",
    callerKind: "shared-token",
    caller: '""',
    agent: "priority-page-production/@PROBE@",
    status,
    elapsed,
    bytes: 48211,
  });
}

function standIns(dir: string, production: Production): Record<string, string> {
  const curl = [
    ...curlArguments,
    `printf '%s\\n' "$url" >>'${join(dir, "curl-calls")}'`,
    ...(production.sendsNothing
      ? ["echo 'curl: this look was to send nothing' >&2", "return 7"]
      : []),
    "case $url in",
    `  */healthz) printf '%s' '${healthz(undefined)}' >"$out"; echo '200 0.012000' ;;`,
    `  */api/v1/priorities) printf '%s' '${priorities}' >"$out"; echo '200 0.031000' ;;`,
    `  *) echo "curl: no answer for $url" >&2; return 6 ;;`,
    "esac",
  ];
  const gcloud = [
    `local dir='${dir}' probe='' argument='' text=''`,
    gcloudRecord(dir),
    ...announcementAnswer(production.announcement),
    ...probeLogAnswer("priority-page-production", ""),
  ];
  const record = production.browser === undefined ? "" : JSON.stringify(production.browser);
  const bunx = [
    `printf '%s %s %s\\n' "$PRIORITY_PAGE_PRODUCTION_AGENT" "$PRIORITY_PAGE_PRODUCTION_PRIORITY" "$*" >>'${join(dir, "bunx-calls")}'`,
    ...(record === ""
      ? ["return 1"]
      : [`printf '%s' '${record}' >"$PRIORITY_PAGE_PRODUCTION_OUT"`]),
  ];
  const sleep = [`printf '%s\\n' "$*" >>'${join(dir, "sleeps")}'`];
  const date: Record<string, string[]> =
    production.clock === undefined ? {} : { date: [`echo '${production.clock}'`] };
  return standInFunctions(
    dir,
    { curl, gh: gh(dir, production.compare), gcloud, sleep, bunx, ...date },
    production.log
  );
}

interface Look extends Printed {
  readonly curl: readonly string[];
  readonly bunx: readonly string[];
  readonly sleeps: readonly string[];
}

async function look(
  label: string,
  production: Production,
  inputs: Readonly<Record<string, string | undefined>> = {}
): Promise<Look> {
  const dir = directories();
  const run = await runBounded({
    argv: ["bash", "e2e/acceptance/priority-page-production.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: lookEnv(label, standIns(dir, production), { ...required, ...inputs }),
    from: import.meta.url,
  });
  return {
    ...printed(run),
    curl: recorded(dir, "curl-calls"),
    bunx: recorded(dir, "bunx-calls"),
    sleeps: recorded(dir, "sleeps"),
  };
}

/** The fleet's announcement four hours ago: its three hours have passed. */
const servedLong = (): Announcement => [
  announcementEntry(Math.floor(Date.now() / 1000) - 4 * 3600, fleetSha),
];

/** The regular expressions of the check's `run`, each line it greps the log for. */
const passing = [
  /^the first rows: p90 [0-9]+ ms over 200 loads, at most 200 ms$/,
  /^paged: every read behind the first rows carries a limit of at most 200$/,
];

/** The line that ends a probe: its id, when it began, where it stopped, and the paged verdict its
 *  browser saw, each a value the next look takes. */
const probeLine = probeLineWith("PROBE_PAGED");

test(
  "a fleet that does not carry the merge waits, and loads nothing",
  async () => {
    const run = await look("not carried", { compare: "behind" });
    expect(run.code, said(run)).toBe(3);
    expect(run.lines.at(-1)).toContain(
      `production's fleet serves ${fleetSha}, which does not carry`
    );
    expect(run.bunx).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a fleet that has served the merge less than three hours waits for them, and loads nothing",
  async () => {
    const run = await look("young fleet", {
      announcement: [announcementEntry(Math.floor(Date.now() / 1000) - 3600, fleetSha)],
    });
    expect(run.code, said(run)).toBe(3);
    expect(run.lines.at(-1)).toMatch(
      /three hours start at .* read again at or after .* with FLEET_SINCE=/
    );
    expect(run.bunx).toEqual([]);
  },
  rowLimit("short")
);

test(
  "200 loads whose first rows come from pages of at most 200 rows, within the bound, pass",
  async () => {
    const run = await look("passes", {
      announcement: servedLong(),
      browser: { signedIn: true, stopped: null, loads: times(200, pagedLoad) },
      log: distinct.map((ms) => line(ms)),
    });
    expect(run.code, said(run)).toBe(0);
    for (const pattern of passing)
      expect(
        run.lines.some((text) => pattern.test(text)),
        said(run)
      ).toBe(true);
    expect(run.lines).toContain("priority largest-priority: 609 open issues");
    expect(run.lines).toContain("navigation to the first row: p90 700 ms over 200 loads");
    expect(run.lines).toContain("the first rows: p90 180 ms over 200 loads, at most 200 ms");
    const probe = run.lines.map((text) => probeLine.exec(text)).find((found) => found !== null);
    expect(probe?.[3]).toBe("none");
    expect(probe?.[4]).toBe("yes");
    // The browser run names each load by the probe's own id, and loads the largest priority.
    expect(run.bunx).toHaveLength(1);
    expect(run.bunx[0]).toStartWith(`priority-page-production/${probe?.[1]} largest-priority `);
  },
  rowLimit("short")
);

test(
  "a read behind the first rows that names no limit of at most 200 fails",
  async () => {
    for (const limits of [[null], [500]]) {
      const run = await look(`limit ${limits[0]}`, {
        announcement: servedLong(),
        browser: { signedIn: true, stopped: null, loads: times(200, { ...pagedLoad, limits }) },
        log: distinct.map((ms) => line(ms)),
      });
      expect(run.code, said(run)).toBe(1);
      expect(run.lines).toContain("paged: a read behind the first rows carries no limit");
      const probe = run.lines.map((text) => probeLine.exec(text)).find((found) => found !== null);
      expect(probe?.[4]).toBe("no");
    }
  },
  rowLimit("short")
);

test(
  "first rows over 200 ms at p90 fail",
  async () => {
    const run = await look("slow", {
      announcement: servedLong(),
      browser: { signedIn: true, stopped: null, loads: times(200, pagedLoad) },
      log: times(200, line(254)),
    });
    expect(run.code, said(run)).toBe(1);
    expect(run.lines).toContain("the first rows: p90 254 ms over 200 loads, over 200 ms");
  },
  rowLimit("short")
);

test(
  "a page that shows the sign-in screen cannot measure",
  async () => {
    const run = await look("signed out", {
      announcement: servedLong(),
      browser: { signedIn: false, stopped: null, loads: [] },
    });
    expect(run.code, said(run)).toBe(2);
    expect(run.stderr).toContain("the page is not signed in with the bearer");
  },
  rowLimit("short")
);

test(
  "a probe that stopped after 21 loads slow in the browser fails where the server was slow too",
  async () => {
    const slow = { ...pagedLoad, readMs: 1500 };
    const run = await look("stopped", {
      announcement: servedLong(),
      browser: { signedIn: true, stopped: 21, loads: times(21, slow) },
      log: times(21, line(1500)),
    });
    expect(run.code, said(run)).toBe(1);
    expect(run.lines.find((text) => probeLine.test(text))).toEndWith(
      "PROBE_STOPPED=loads:21 PROBE_PAGED=yes"
    );
    expect(run.lines).toContain("the first rows: p90 1500 ms over 21 loads, over 200 ms");
  },
  rowLimit("short")
);

/** The values of an earlier probe of the fleet's commit, ten minutes ago, as a replay takes them. */
const replayed = () => ({
  PROBE_ID: `${fleetSha}/0123456789abcdef`,
  PROBE_AT: stamp(Math.floor(Date.now() / 1000) - 600),
  PROBE_STOPPED: "none",
});

test(
  "a look that replays a probe sends and loads nothing, reads its lines back, and prints the paged verdict the probe carried",
  async () => {
    const run = await look(
      "replay",
      { sendsNothing: true, log: distinct.map((ms) => line(ms)) },
      { ...replayed(), PROBE_PAGED: "yes" }
    );
    expect(run.code, said(run)).toBe(0);
    expect(run.curl).toEqual([]);
    expect(run.bunx).toEqual([]);
    for (const pattern of passing)
      expect(
        run.lines.some((text) => pattern.test(text)),
        said(run)
      ).toBe(true);
  },
  rowLimit("short")
);

test(
  "a replay of a probe whose reads were not paged prints that they carry no limit, and fails",
  async () => {
    const run = await look(
      "replay unpaged",
      { sendsNothing: true, log: distinct.map((ms) => line(ms)) },
      { ...replayed(), PROBE_PAGED: "no" }
    );
    expect(run.code, said(run)).toBe(1);
    expect(run.lines).toContain("paged: a read behind the first rows carries no limit");
    expect(run.lines).toContain("the first rows: p90 180 ms over 200 loads, at most 200 ms");
    expect(run.curl).toEqual([]);
    expect(run.bunx).toEqual([]);
  },
  rowLimit("short")
);

// PROBE_PAGED is one of the probe's four values: a value the line that ends a look never prints,
// one given without the other three, and the other three given without it, each cannot measure,
// and the look sends and loads nothing.
for (const [label, inputs, reason] of [
  [
    "a PROBE_PAGED other than yes or no",
    { ...replayed(), PROBE_PAGED: "maybe" },
    "PROBE_PAGED is maybe, not yes or no",
  ],
  [
    "a PROBE_PAGED without PROBE_ID, PROBE_AT and PROBE_STOPPED",
    { PROBE_PAGED: "yes" },
    "PROBE_PAGED comes with PROBE_ID, PROBE_AT and PROBE_STOPPED",
  ],
  [
    "a PROBE_PAGED with PROBE_ID alone",
    { PROBE_ID: replayed().PROBE_ID, PROBE_PAGED: "yes" },
    "PROBE_ID, PROBE_AT and PROBE_STOPPED come together",
  ],
  [
    "PROBE_ID, PROBE_AT and PROBE_STOPPED without PROBE_PAGED",
    replayed(),
    "PROBE_ID, PROBE_AT, PROBE_STOPPED and PROBE_PAGED come together",
  ],
] as const) {
  test(
    `${label} cannot measure, and the look sends and loads nothing`,
    async () => {
      const run = await look(`refused ${label}`, { sendsNothing: true }, inputs);
      expect(
        {
          code: run.code,
          reason: run.stderr.includes(reason),
          sent: run.curl.length + run.bunx.length,
        },
        said(run)
      ).toEqual({ code: 2, reason: true, sent: 0 });
    },
    rowLimit("short")
  );
}

test(
  "lines the log lacks are read again every 30 s, and a look still lacking them waits for them",
  async () => {
    const run = await look("late", {
      announcement: servedLong(),
      browser: { signedIn: true, stopped: null, loads: times(200, pagedLoad) },
      log: distinct.slice(0, 150).map((ms) => line(ms)),
    });
    expect(run.code, said(run)).toBe(3);
    expect(run.sleeps).toEqual(times(20, "30"));
    expect(run.lines).toContain("the first rows: 150 of the 200 loads sent are in the log");
    expect(run.lines.at(-1)).toMatch(
      /^read again at or after \S+ with PROBE_ID=\S+ PROBE_AT=\S+ PROBE_STOPPED=none PROBE_PAGED=yes$/
    );
  },
  rowLimit("short")
);

// A replay of a probe that stopped where the server was not slow owes a new probe, an hour from
// now by the host's clock: a clock that answers no count of seconds there ends the look, which
// cannot measure, rather than naming a time an hour after the epoch.
test(
  "a clock that answers no count of seconds for the line a waiting look ends on cannot measure",
  async () => {
    const run = await look(
      "no clock",
      { sendsNothing: true, clock: "not-a-clock", log: times(21, line(40)) },
      { ...replayed(), PROBE_STOPPED: "loads:21", PROBE_PAGED: "yes" }
    );
    expect(run.code, said(run)).toBe(2);
    expect(run.lines).toContain(
      "the first rows: stopped after 21 loads, 0 of them over 200 ms on the server"
    );
    expect(run.stderr).toContain("date -u +%s answered not-a-clock, not a count of seconds");
    expect(run.lines.filter((text) => text.startsWith("read again"))).toEqual([]);
  },
  rowLimit("short")
);

test(
  "BEFORE_DEPLOY=1 measures a fleet that does not carry the merge, with no wait, and today's unpaged page fails",
  async () => {
    const run = await look(
      "before deploy",
      {
        compare: "behind",
        browser: {
          signedIn: true,
          stopped: null,
          loads: times(200, { ...pagedLoad, limits: [null] }),
        },
        log: times(200, line(254)),
      },
      { BEFORE_DEPLOY: "1" }
    );
    expect(run.code, said(run)).toBe(1);
    expect(run.lines).toContain(
      `production's fleet serves ${fleetSha}, which does not carry ${requiredInputs.MERGE_SHA} (GitHub's compare: behind): BEFORE_DEPLOY=1 measures it`
    );
    expect(run.lines).toContain("paged: a read behind the first rows carries no limit");
    expect(run.lines).toContain("the first rows: p90 254 ms over 200 loads, over 200 ms");
  },
  rowLimit("short")
);
