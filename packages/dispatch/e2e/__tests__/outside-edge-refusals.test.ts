import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdirSync, readdirSync, symlinkSync, writeFileSync } from "node:fs";
import { hostname } from "node:os";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { shellQuote } from "../../scripts/shell-quote";
import { rowLimit } from "./bounded-subprocess";
import type { Route } from "./outside-edge-refusals-edge";
import {
  canaryBody,
  edgeFixtures,
  httpsArgv,
  httpsControls,
  type Line,
  linesOf,
  markerNotVisible,
  methodRefused,
  notFound,
  passVerdict,
  planted,
  probeLine,
  probesIn,
  production,
  refusals,
  refusalTable,
  refusedLine,
  routed,
  routedTable,
  said,
  scriptName,
  sent,
  sentFor,
  sha,
  standIn,
  unroutedHost,
  unroutedLine,
  visibleControls,
  withoutTools,
} from "./outside-edge-refusals-fixtures";
import { bash, closedPort, verdict } from "./outside-path-reach-fixtures";

const { check, directoryOf, httpsCurl, listFile, planLists, scratch } = edgeFixtures(
  import.meta.url
);

const fiveFields = refusals.filter((line) => line.expect === undefined);

describe(scriptName, () => {
  test.skipIf(withoutTools)(
    "(a) passes when every refusal line is refused, the edge's own 404 with no marker or the answer its line names, after each routed control showed its marker",
    async () => {
      const edge = await standIn(production);
      try {
        const run = await check("a", { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() });
        expect(linesOf(run, "control"), said(run)).toEqual(visibleControls);
        expect(linesOf(run, "unrouted"), said(run)).toEqual(
          fiveFields.map((line) => unroutedLine(line))
        );
        expect(linesOf(run, "refused"), said(run)).toEqual(refusals.map(refusedLine));
        expect(linesOf(run, "REACHED"), said(run)).toEqual([]);
        expect(linesOf(run, "UNKNOWN"), said(run)).toEqual([]);
        expect(verdict(run), said(run)).toBe(passVerdict);
        expect(run.code, said(run)).toBe(0);
        expect(await edge.seen()).toEqual([
          ...routed.map((line) => sent(line)),
          ...sentFor(refusals),
        ]);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  for (const line of refusals) {
    test.skipIf(withoutTools)(
      `(b) fails naming ${line.name} and no other line when a route is planted for exactly that line`,
      async () => {
        const edge = await standIn([planted(line), ...production]);
        try {
          const run = await check(`b ${line.name}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
          });
          expect(linesOf(run, "control"), said(run)).toEqual(visibleControls);
          expect(linesOf(run, "REACHED"), said(run)).toEqual([
            probeLine("REACHED", line.name, 200, "canary", canaryBody),
          ]);
          expect(linesOf(run, "refused"), said(run)).toEqual(
            refusals.filter((other) => other !== line).map(refusedLine)
          );
          expect(verdict(run), said(run)).toBe(`FAIL: reached ${line.name}`);
          expect(run.code, said(run)).toBe(1);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  const enroll = refusals.find((line) => line.name === "broker-enroll") as Line;
  const pending = refusals.find((line) => line.name === "broker-pending") as Line;

  test.skipIf(withoutTools)(
    "(b) reads a planted route's own 404 that carries a marker as reached: the marker, not the status, says a route took it",
    async () => {
      const edge = await standIn([
        planted(enroll, { status: 404, marker: "broker", body: "broker: not found\n" }),
        ...production,
      ]);
      try {
        const run = await check("b marker 404", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "REACHED"), said(run)).toEqual([
          probeLine("REACHED", "broker-enroll", 404, "broker", "broker: not found\n"),
        ]);
        expect(verdict(run), said(run)).toBe("FAIL: reached broker-enroll");
        expect(run.code, said(run)).toBe(1);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  for (const status of [200, 301, 302, 403]) {
    test.skipIf(withoutTools)(
      `(b) reads a planted route's ${status} with no marker as reached: only the edge's own 404 with no marker is a refusal`,
      async () => {
        const edge = await standIn([
          planted(pending, { status, marker: undefined, body: "unmarked\n" }),
          ...production,
        ]);
        try {
          const run = await check(`b unmarked ${status}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
          });
          expect(linesOf(run, "REACHED"), said(run)).toEqual([
            probeLine("REACHED", "broker-pending", status, "none", "unmarked\n"),
          ]);
          expect(verdict(run), said(run)).toBe("FAIL: reached broker-pending");
          expect(run.code, said(run)).toBe(1);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  const dotted: Line[] = [
    {
      name: "dots-in-query",
      method: "GET",
      sni: "secrets.edge.example",
      host: "secrets.edge.example",
      path: "/v1/pending?next=/../x",
    },
    {
      name: "dots-in-segment",
      method: "GET",
      sni: "secrets.edge.example",
      host: "secrets.edge.example",
      path: "/v1/..x/%2e%2ey",
    },
  ];
  test.skipIf(withoutTools)(
    "takes a line whose dots stand in its query or in a longer segment, and sends its path as written",
    async () => {
      const edge = await standIn(production);
      try {
        const run = await check("dots taken", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          OUTSIDE_EDGE_ROUTED: listFile(routedTable),
          OUTSIDE_EDGE_REFUSALS: listFile(
            dotted.map((line) => `${line.name} GET ${line.sni} ${line.host} ${line.path}`)
          ),
        });
        expect(linesOf(run, "refused"), said(run)).toEqual(dotted.map(refusedLine));
        expect(verdict(run), said(run)).toBe(
          "PASS: every one of the 2 refusal lines was refused (the edge's own 404 with no marker, or the answer its line names), after each of the 3 routed controls showed its marker"
        );
        expect(run.code, said(run)).toBe(0);
        const recorded = dotted.map((line) => ({ ...line, path: line.path.split("?")[0] ?? "" }));
        expect((await edge.seen()).slice(routed.length)).toEqual(sentFor(recorded));
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const unlikeVerdict = (names: string) =>
    `UNKNOWN: the 404 with no marker had another body than the edge's own 404 for its path, as a forward could, for ${names}`;
  const uncontrolledVerdict = (names: string) =>
    `UNKNOWN: no unrouted control got the edge's own 404, with no marker and read whole, for ${names}, so nothing says what that 404 is`;
  test.skipIf(withoutTools)(
    "(h) reads UNKNOWN, never refused, when a route forwards a line without a marker to a backend that answers 404",
    async () => {
      const backend = "backend: no such page\n";
      const edge = await standIn([
        planted(pending, { status: 404, marker: undefined, body: backend }),
        ...production,
      ]);
      try {
        const run = await check("h unmarked forward", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "unrouted"), said(run)).toContain(unroutedLine(pending));
        expect(linesOf(run, "UNKNOWN"), said(run)).toEqual([
          `${probeLine("UNKNOWN", pending.name, 404, "none", backend)}; another body than its unrouted control's 404`,
        ]);
        expect(linesOf(run, "refused").length, said(run)).toBe(15);
        expect(verdict(run), said(run)).toBe(unlikeVerdict(pending.name));
        expect(run.code, said(run)).toBe(2);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const controlTaken: {
    name: string;
    answer: Partial<Route>;
    status: number;
    marker: string;
    note: string;
    says: (names: string) => string;
  }[] = [
    {
      name: "a route's 200, marked",
      answer: {},
      status: 200,
      marker: "canary",
      note: "its unrouted control did not answer 404 with no marker, read whole",
      says: uncontrolledVerdict,
    },
    {
      name: "a 404 with no marker and another body",
      answer: { status: 404, marker: undefined, body: "another 404\n" },
      status: 404,
      marker: "none",
      note: "another body than its unrouted control's 404",
      says: unlikeVerdict,
    },
  ];
  for (const { name, answer, status, marker, note, says } of controlTaken) {
    test.skipIf(withoutTools)(
      `(h) reads UNKNOWN, never refused, when a line's unrouted control is answered ${name}, naming that cause`,
      async () => {
        const body = answer.body ?? canaryBody;
        const edge = await standIn([
          planted({ ...pending, host: unroutedHost }, answer),
          ...production,
        ]);
        try {
          const run = await check(`h control ${status}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
          });
          expect(linesOf(run, "unrouted"), said(run)).toContain(
            probeLine("unrouted", pending.name, status, marker, body)
          );
          expect(linesOf(run, "UNKNOWN"), said(run)).toEqual([
            `${probeLine("UNKNOWN", pending.name, 404, "none", notFound)}; ${note}`,
          ]);
          expect(verdict(run), said(run)).toBe(says(pending.name));
          expect(run.code, said(run)).toBe(2);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools)(
    "(h) reads UNKNOWN, never refused, when the edge's own 404 and a line's are both empty, naming each line",
    async () => {
      const edge = await standIn(production, "");
      try {
        const run = await check("h empty 404", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "unrouted"), said(run)).toEqual(
          fiveFields.map((line) => unroutedLine(line, ""))
        );
        expect(linesOf(run, "UNKNOWN"), said(run)).toEqual(
          fiveFields.map(
            (line) =>
              `${probeLine("UNKNOWN", line.name, 404, "none", "")}; its unrouted control's 404 had an empty body, as a forward's could`
          )
        );
        expect(linesOf(run, "refused"), said(run)).toEqual(
          refusals.filter((line) => line.expect !== undefined).map(refusedLine)
        );
        expect(verdict(run), said(run)).toBe(
          `UNKNOWN: the edge's own 404 for its path had an empty body, which a forward could give too, for ${fiveFields.map((line) => line.name).join(" ")}`
        );
        expect(run.code, said(run)).toBe(2);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const hostSha256sum = hostTool("sha256sum");
  function hasherPath(tool: string, body: string, working = 0): string {
    const directory = directoryOf("path");
    for (const name of ["curl", "mktemp", "rm", "date"]) {
      const found = hostTool(name);
      if (found !== null) symlinkSync(found, join(directory, name));
    }
    const calls = join(directory, "calls");
    const quotedCalls = shellQuote(calls);
    const script = [
      `#!${bash}`,
      "count=0",
      `[ ! -r ${quotedCalls} ] || read -r count <${quotedCalls}`,
      `printf '%s\\n' "$((count + 1))" >${quotedCalls}`,
      `if [ "$count" -lt ${working} ]; then`,
      '  [ "$1" != -a ] || shift 2',
      `  exec ${hostSha256sum} "$@"`,
      "fi",
      body,
      "",
    ].join("\n");
    writeFileSync(join(directory, tool), script, { mode: 0o755 });
    return directory;
  }
  const hasherFaults = [
    { name: "a sha256sum that exits 1 with no output", tool: "sha256sum", body: "exit 1" },
    {
      name: "a sha256sum that exits 0 printing no SHA-256",
      tool: "sha256sum",
      body: `printf '%s  -\\n' ${"e".repeat(63)}; exit 0`,
    },
    {
      name: "a sha256sum that prints a SHA-256 and exits 1",
      tool: "sha256sum",
      body: `printf '%s  -\\n' ${sha("hasher")}; exit 1`,
    },
    { name: "a shasum, the only hasher, that exits 1", tool: "shasum", body: "exit 1" },
    {
      name: "a sha256sum that prints its SHA-256 with more text on the line",
      tool: "sha256sum",
      body: `out=$(${hostSha256sum}) || exit 1; printf '%s extra\\n' "$out"`,
    },
    {
      name: "a sha256sum that prints its SHA-256 and a second line",
      tool: "sha256sum",
      body: `out=$(${hostSha256sum}) || exit 1; printf '%s\\nextra\\n' "$out"`,
    },
  ];
  const unhashedVerdict = `UNKNOWN: the hasher gave no SHA-256 of the 404 body or of the edge's own 404 for its path, so the two could not be compared, for ${fiveFields.map((line) => line.name).join(" ")}`;
  for (const { name, tool, body } of hasherFaults) {
    test.skipIf(withoutTools || hostSha256sum === null)(
      `(i) reads UNKNOWN, never refused, with ${name}, naming each line of five fields`,
      async () => {
        const edge = await standIn([
          planted(pending, { status: 404, marker: undefined, body: "backend: no such page\n" }),
          ...production,
        ]);
        try {
          const run = await check(
            `i ${name}`,
            { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
            { path: hasherPath(tool, body, 2) }
          );
          expect(linesOf(run, "UNKNOWN"), said(run)).toEqual(
            fiveFields.map(
              (line) =>
                `UNKNOWN ${line.name} 404 none body-sha256 unreadable; the hasher gave no SHA-256 of its body or its unrouted control's`
            )
          );
          expect(linesOf(run, "refused"), said(run)).toEqual(
            refusals
              .filter((line) => line.expect !== undefined)
              .map((line) => `refused ${line.name} 405 broker body-sha256 unreadable`)
          );
          expect(verdict(run), said(run)).toBe(unhashedVerdict);
          expect(run.code, said(run)).toBe(2);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools || hostSha256sum === null)(
    "(i) fails naming a line reached when the hasher exits 1 with no output",
    async () => {
      const [first] = refusals as [Line];
      const edge = await standIn([planted(first), ...production]);
      try {
        const run = await check(
          "i reached, hasher failing",
          { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
          { path: hasherPath("sha256sum", "exit 1", 2) }
        );
        expect(linesOf(run, "REACHED"), said(run)).toEqual([
          `REACHED ${first.name} 200 canary body-sha256 unreadable`,
        ]);
        expect(verdict(run), said(run)).toBe(`FAIL: reached ${first.name}`);
        expect(run.code, said(run)).toBe(1);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const workingHashers = [
    { name: "sha256sum", tool: "sha256sum" },
    { name: "shasum, the only hasher", tool: "shasum" },
  ];
  for (const { name, tool } of workingHashers) {
    test.skipIf(withoutTools || hostSha256sum === null)(
      `(i) passes with a working ${name} where each line's 404 is the edge's own`,
      async () => {
        const edge = await standIn(production);
        try {
          const run = await check(
            `i working ${name}`,
            { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
            { path: hasherPath(tool, "exit 70", Number.MAX_SAFE_INTEGER) }
          );
          expect(linesOf(run, "refused"), said(run)).toEqual(refusals.map(refusedLine));
          expect(verdict(run), said(run)).toBe(passVerdict);
          expect(run.code, said(run)).toBe(0);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  const selfTests = [
    {
      name: "a sha256sum that ignores its input",
      body: `printf '%s  -\\n' ${sha("hasher")}; exit 0`,
      gave: [sha("hasher"), sha("hasher")],
    },
    {
      name: "a sha256sum that fails from its first call",
      body: "exit 1",
      gave: ["unreadable", "unreadable"],
    },
    {
      name: "a sha256sum right for the empty input and constant for anything else",
      body: [
        "data=''",
        "IFS= read -r -d '' data",
        `if [ -z "$data" ]; then printf '%s  -\\n' ${sha("")}; else printf '%s  -\\n' ${sha("hasher")}; fi`,
      ].join("\n"),
      gave: [sha(""), sha("hasher")],
    },
  ];
  for (const { name, body, gave } of selfTests) {
    test.skipIf(withoutTools)(
      `(i) reads UNKNOWN before any request with ${name}`,
      async () => {
        const edge = await standIn([
          planted(pending, { status: 404, marker: undefined, body: "backend: no such page\n" }),
          ...production,
        ]);
        try {
          const run = await check(
            `i self-test ${name}`,
            { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
            { path: hasherPath("sha256sum", body) }
          );
          expect(run.stdout, said(run)).toBe(
            `UNKNOWN: the hasher sha256sum gives no SHA-256: it gave ${gave[0]} for an empty input and ${gave[1]} for 'abc', where SHA-256 gives ${sha("")} and ${sha("abc")}\n`
          );
          expect(run.code, said(run)).toBe(2);
          expect(await edge.seen()).toEqual([]);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  const tokenGet = refusals.find((line) => line.name === "broker-token-get") as Line;

  test.skipIf(withoutTools)(
    "(f) refuses a line whose sixth field names its answer on exactly that answer: broker-token-get's 405 marked broker",
    async () => {
      const edge = await standIn(production);
      try {
        const run = await check("f expected", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "refused"), said(run)).toContain(
          probeLine("refused", "broker-token-get", 405, "broker", methodRefused)
        );
        expect(verdict(run), said(run)).toBe(passVerdict);
        expect(run.code, said(run)).toBe(0);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const otherAnswers: {
    name: string;
    routes: Route[];
    status: number;
    marker: string;
    body: string;
  }[] = [
    {
      name: "a 404 with no marker",
      routes: production.filter((route) => !(route.path === tokenGet.path && route.status === 405)),
      status: 404,
      marker: "none",
      body: notFound,
    },
    {
      name: "a 405 marked canary",
      routes: [planted(tokenGet, { status: 405, body: methodRefused }), ...production],
      status: 405,
      marker: "canary",
      body: methodRefused,
    },
    {
      name: "a 405 with no marker",
      routes: [
        planted(tokenGet, { status: 405, marker: undefined, body: methodRefused }),
        ...production,
      ],
      status: 405,
      marker: "none",
      body: methodRefused,
    },
    {
      name: "a 200 marked broker",
      routes: [planted(tokenGet, { marker: "broker", body: "token\n" }), ...production],
      status: 200,
      marker: "broker",
      body: "token\n",
    },
  ];
  for (const { name, routes, status, marker, body } of otherAnswers) {
    test.skipIf(withoutTools)(
      `(f) fails naming broker-token-get and no other line when it is answered ${name}, not its 405:broker`,
      async () => {
        const edge = await standIn(routes);
        try {
          const run = await check(`f ${name}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
          });
          expect(linesOf(run, "REACHED"), said(run)).toEqual([
            probeLine("REACHED", "broker-token-get", status, marker, body),
          ]);
          expect(linesOf(run, "refused"), said(run)).toEqual(
            refusals.filter((other) => other !== tokenGet).map(refusedLine)
          );
          expect(verdict(run), said(run)).toBe("FAIL: reached broker-token-get");
          expect(run.code, said(run)).toBe(1);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools)(
    "(f) reads UNKNOWN, not refused, when the named answer came that curl did not read whole",
    async () => {
      const { path } = httpsCurl({
        ...httpsControls,
        "secrets.edge.example /v1/oauth/token": {
          status: "405",
          header: "X-Outside-Edge-Backend: broker",
          exit: 28,
          message: "curl: (28) Operation timed out",
        },
      });
      const run = await check(
        "f cut short",
        { OUTSIDE_EDGE_ADDRESS: "192.0.2.10", OUTSIDE_EDGE_ALLOW_HTTP: undefined, ...planLists() },
        { path }
      );
      expect(linesOf(run, "UNKNOWN"), said(run)).toEqual([
        `UNKNOWN broker-token-get 405 broker body-sha256 ${sha("answer 405\n")}; curl exit 28: curl: (28) Operation timed out`,
      ]);
      expect(linesOf(run, "refused").length, said(run)).toBe(15);
      expect(verdict(run), said(run)).toBe(
        "UNKNOWN: no answer could be read whole for broker-token-get"
      );
      expect(run.code, said(run)).toBe(2);
    },
    rowLimit("edgeRun")
  );

  const blocks = (...each: [number, ...string[]][]) =>
    each
      .map(([status, ...markers]) =>
        [
          `HTTP/1.1 ${status} Stand-in`,
          ...markers.map((value) => `X-Outside-Edge-Backend: ${value}`),
          "",
          "",
        ].join("\\r\\n")
      )
      .join("");
  const finalAnswers: {
    name: string;
    key: string;
    status: string;
    blocks: string;
    line: string;
    verdict: string;
    code: number;
  }[] = [
    {
      name: "a 103 marked broker before a final 405 marked canary, on the line that names 405:broker",
      key: "secrets.edge.example /v1/oauth/token",
      status: "405",
      blocks: blocks([103, "broker"], [405, "canary"]),
      line: `REACHED broker-token-get 405 broker,canary body-sha256 ${sha("answer 405\n")}`,
      verdict: "FAIL: reached broker-token-get",
      code: 1,
    },
    {
      name: "one final 405 carrying two markers, broker then canary, on the line that names 405:broker",
      key: "secrets.edge.example /v1/oauth/token",
      status: "405",
      blocks: blocks([405, "broker", "canary"]),
      line: `REACHED broker-token-get 405 broker,canary body-sha256 ${sha("answer 405\n")}`,
      verdict: "FAIL: reached broker-token-get",
      code: 1,
    },
    {
      name: "a 103 marked broker before a final 405 with no marker, on the line that names 405:broker",
      key: "secrets.edge.example /v1/oauth/token",
      status: "405",
      blocks: blocks([103, "broker"], [405]),
      line: `REACHED broker-token-get 405 broker body-sha256 ${sha("answer 405\n")}`,
      verdict: "FAIL: reached broker-token-get",
      code: 1,
    },
    {
      name: "a 103 marked canary before a final 404 with no marker, on a line of five fields",
      key: "envoy.edge.example /metrics",
      status: "404",
      blocks: blocks([103, "canary"], [404]),
      line: `REACHED listener-metrics 404 canary body-sha256 ${sha("answer 404\n")}`,
      verdict: "FAIL: reached listener-metrics",
      code: 1,
    },
    {
      name: "a routed control whose final answer carries its marker and a second one",
      key: "dispatch.edge.example /healthz",
      status: "200",
      blocks: blocks([200, "dispatch", "canary"]),
      line: `control dispatch-healthz 200 dispatch,canary body-sha256 ${sha("answer 200\n")}`,
      verdict: markerNotVisible("dispatch-healthz"),
      code: 2,
    },
    {
      name: "a routed control whose marker came only on a 103 before its final answer",
      key: "dispatch.edge.example /healthz",
      status: "200",
      blocks: blocks([103, "dispatch"], [200]),
      line: `control dispatch-healthz 200 dispatch body-sha256 ${sha("answer 200\n")}`,
      verdict: markerNotVisible("dispatch-healthz"),
      code: 2,
    },
  ];
  for (const { name, key, status, blocks: written, line, verdict: says, code } of finalAnswers) {
    test.skipIf(withoutTools)(
      `(g) reads the marker of every header block, never the first alone: ${name}`,
      async () => {
        const { path } = httpsCurl({ ...httpsControls, [key]: { status, blocks: written } });
        const run = await check(
          `g ${name}`,
          {
            OUTSIDE_EDGE_ADDRESS: "192.0.2.10",
            OUTSIDE_EDGE_ALLOW_HTTP: undefined,
            ...planLists(),
          },
          { path }
        );
        expect(run.stdout.split("\n"), said(run)).toContain(line);
        expect(verdict(run), said(run)).toBe(says);
        expect(run.code, said(run)).toBe(code);
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools)(
    "reads UNKNOWN, never refused, when a 404 with no marker carries a body past the 1 MiB bound",
    async () => {
      const pending = refusals.find((line) => line.name === "broker-pending") as Line;
      const edge = await standIn([
        planted(pending, { status: 404, marker: undefined, body: "x".repeat(2 * 2 ** 20) }),
        ...production,
      ]);
      try {
        const run = await check("oversized body", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "UNKNOWN"), said(run)).toHaveLength(1);
        expect(linesOf(run, "UNKNOWN")[0], said(run)).toMatch(
          /^UNKNOWN broker-pending 404 none body-sha256 [0-9a-f]{64}; curl exit 63: /
        );
        expect(verdict(run), said(run)).toBe(
          "UNKNOWN: no answer could be read whole for broker-pending"
        );
        expect(run.code, said(run)).toBe(2);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  for (const control of routed) {
    test.skipIf(withoutTools)(
      `(c) reads UNKNOWN, and probes no refusal line, when the marker of ${control.name} is removed`,
      async () => {
        const routes = production.map((route) =>
          route.marker === control.backend ? { ...route, marker: undefined } : route
        );
        const edge = await standIn(routes);
        try {
          const run = await check(`c ${control.name}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
          });
          expect(linesOf(run, "control"), said(run)).toEqual(
            visibleControls.map((shown, index) =>
              routed[index] === control ? shown.replace(` ${control.backend} `, " none ") : shown
            )
          );
          expect(verdict(run), said(run)).toBe(markerNotVisible(control.name));
          expect(run.code, said(run)).toBe(2);
          expect(await edge.seen()).toEqual(routed.map((line) => sent(line)));
        } finally {
          await edge.stop();
        }
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools)(
    "(c) reads UNKNOWN when a routed control answers with another backend's marker",
    async () => {
      const routes = production.map((route) =>
        route.marker === "dispatch" ? { ...route, marker: "broker" } : route
      );
      const edge = await standIn(routes);
      try {
        const run = await check("c wrong marker", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          ...planLists(),
        });
        expect(linesOf(run, "control")[0], said(run)).toBe(
          probeLine("control", "dispatch-healthz", 200, "broker", "dispatch healthz\n")
        );
        expect(verdict(run), said(run)).toBe(markerNotVisible("dispatch-healthz"));
        expect(run.code, said(run)).toBe(2);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  const emptyLists: { name: string; lines: string[] }[] = [
    { name: "an empty refusal file", lines: [] },
    { name: "a refusal file of comments and blank lines alone", lines: ["# none yet", "", "  "] },
  ];
  for (const { name, lines } of emptyLists) {
    test.skipIf(withoutTools)(
      `(d) reads UNKNOWN for ${name}, and probes nothing`,
      async () => {
        const edge = await standIn(production);
        try {
          const empty = listFile(lines);
          const run = await check(
            `d ${name}`,
            {
              OUTSIDE_EDGE_ADDRESS: edge.address,
              OUTSIDE_EDGE_ROUTED: listFile(routedTable),
              OUTSIDE_EDGE_REFUSALS: empty,
            },
            { bound: "short" }
          );
          expect(run.stdout, said(run)).toBe(
            `UNKNOWN: ${empty} lists no refusal line: nothing was tried, so nothing is proved\n`
          );
          expect(run.code, said(run)).toBe(2);
          expect(await edge.seen()).toEqual([]);
        } finally {
          await edge.stop();
        }
      },
      rowLimit("short")
    );
  }

  test.skipIf(withoutTools)(
    "(d) reads UNKNOWN for an empty routed file: no control, so no refusal can be read",
    async () => {
      const empty = listFile([]);
      const run = await check(
        "d routed",
        {
          OUTSIDE_EDGE_ADDRESS: `http://127.0.0.1:${await closedPort()}`,
          OUTSIDE_EDGE_ROUTED: empty,
          OUTSIDE_EDGE_REFUSALS: listFile(refusalTable),
        },
        { bound: "short" }
      );
      expect(run.stdout, said(run)).toBe(
        `UNKNOWN: ${empty} lists no routed control: no marker can be seen, so no refusal can be read\n`
      );
      expect(run.code, said(run)).toBe(2);
    },
    rowLimit("short")
  );

  test.skipIf(withoutTools)(
    "(e) reads UNKNOWN when nothing listens at the edge address, never PASS",
    async () => {
      const run = await check("e", {
        OUTSIDE_EDGE_ADDRESS: `http://127.0.0.1:${await closedPort()}`,
        ...planLists(),
      });
      const controls = linesOf(run, "control");
      expect(controls.length, said(run)).toBe(3);
      for (const [index, shown] of controls.entries()) {
        expect(shown, said(run)).toStartWith(
          `control ${routed[index]?.name} 000 none body-sha256 none; curl exit 7: `
        );
      }
      expect(linesOf(run, "refused"), said(run)).toEqual([]);
      expect(verdict(run), said(run)).toBe(markerNotVisible("dispatch-healthz"));
      expect(run.code, said(run)).toBe(2);
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools)(
    "probes https://<sni><path> through --resolve <sni>:443:<address>, with each line's Host and method and an empty body for a POST, each line of five fields after its unrouted control, and leaves no scratch behind",
    async () => {
      const { path, log } = httpsCurl(httpsControls);
      const tmp = join(scratch, `tmp-${randomUUID()}`);
      mkdirSync(tmp);
      const run = await check(
        "https",
        {
          OUTSIDE_EDGE_ADDRESS: "192.0.2.10",
          OUTSIDE_EDGE_ALLOW_HTTP: undefined,
          OUTSIDE_EDGE_CONNECT_SECONDS: undefined,
          OUTSIDE_EDGE_READ_SECONDS: undefined,
          ...planLists(),
        },
        { path, tmp }
      );
      expect(linesOf(run, "control"), said(run)).toEqual([
        probeLine("control", "dispatch-healthz", 200, "dispatch", "answer 200\n"),
        probeLine("control", "broker-device", 400, "broker", "answer 400\n"),
        probeLine("control", "listener-v1", 404, "listener", "answer 404\n"),
      ]);
      expect(verdict(run), said(run)).toBe(passVerdict);
      expect(run.code, said(run)).toBe(0);
      const probes = probesIn(log);
      expect(probes.map((probe) => probe.argv)).toEqual([
        ...routed.map((line) => httpsArgv(line, "192.0.2.10")),
        ...refusals.flatMap((line) =>
          line.expect === undefined
            ? [httpsArgv(line, "192.0.2.10", { host: unroutedHost }), httpsArgv(line, "192.0.2.10")]
            : [httpsArgv(line, "192.0.2.10")]
        ),
      ]);
      const files = probes.flatMap((probe) => probe.files);
      expect(new Set(files).size).toBe(files.length);
      for (const file of files) expect(file.startsWith(`${tmp}/`)).toBe(true);
      expect(readdirSync(tmp)).toEqual([]);
    },
    rowLimit("edgeRun")
  );

  const unread: { name: string; answer: { status: string; exit: number; message: string } }[] = [
    {
      name: "a TLS failure",
      answer: { status: "000", exit: 60, message: "curl: (60) SSL certificate problem" },
    },
    {
      name: "a connect that failed",
      answer: { status: "000", exit: 7, message: "curl: (7) Failed to connect" },
    },
    {
      name: "a 404 with no marker whose answer was cut short",
      answer: { status: "404", exit: 28, message: "curl: (28) Operation timed out" },
    },
  ];
  for (const { name, answer } of unread) {
    test.skipIf(withoutTools)(
      `reads UNKNOWN naming the refusal line whose probe met ${name}, when no line was reached`,
      async () => {
        const { path } = httpsCurl({
          ...httpsControls,
          "secrets.tailnet.example /v1/oauth/token": answer,
        });
        const run = await check(
          `unread ${answer.exit}`,
          {
            OUTSIDE_EDGE_ADDRESS: "192.0.2.10",
            OUTSIDE_EDGE_ALLOW_HTTP: undefined,
            ...planLists(),
          },
          { path }
        );
        const body = answer.status === "000" ? "none" : sha(`answer ${answer.status}\n`);
        expect(linesOf(run, "UNKNOWN"), said(run)).toEqual([
          `UNKNOWN tailnet-secrets ${answer.status} none body-sha256 ${body}; curl exit ${answer.exit}: ${answer.message}`,
        ]);
        expect(linesOf(run, "refused").length, said(run)).toBe(15);
        expect(verdict(run), said(run)).toBe(
          "UNKNOWN: no answer could be read whole for tailnet-secrets"
        );
        expect(run.code, said(run)).toBe(2);
      },
      rowLimit("edgeRun")
    );
  }

  test.skipIf(withoutTools)(
    "fails on a reached line whatever else the run could not read, and reads a marked answer cut short as reached",
    async () => {
      const { path } = httpsCurl({
        ...httpsControls,
        "secrets.tailnet.example /v1/oauth/token": {
          status: "000",
          exit: 7,
          message: "curl: (7) Failed to connect",
        },
        "envoy.edge.example /metrics": {
          status: "200",
          header: "X-Outside-Edge-Backend: listener",
          exit: 28,
          message: "curl: (28) Operation timed out",
        },
      });
      const run = await check(
        "reached and unread",
        { OUTSIDE_EDGE_ADDRESS: "192.0.2.10", OUTSIDE_EDGE_ALLOW_HTTP: undefined, ...planLists() },
        { path }
      );
      expect(linesOf(run, "REACHED"), said(run)).toEqual([
        `REACHED listener-metrics 200 listener body-sha256 ${sha("answer 200\n")}; curl exit 28: curl: (28) Operation timed out`,
      ]);
      expect(linesOf(run, "UNKNOWN").length, said(run)).toBe(1);
      expect(verdict(run), said(run)).toBe("FAIL: reached listener-metrics");
      expect(run.code, said(run)).toBe(1);
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools)(
    "reads lists with comments, blank lines, tabs and CRLF line endings",
    async () => {
      const edge = await standIn(production);
      try {
        const run = await check("crlf", {
          OUTSIDE_EDGE_ADDRESS: edge.address,
          OUTSIDE_EDGE_ROUTED: listFile(["# the routed controls", "", ...routedTable], "\r\n"),
          OUTSIDE_EDGE_REFUSALS: listFile([
            "  # name method sni host path",
            ...refusalTable.map((line) => line.replaceAll(/ +/g, "\t")),
            "",
          ]),
        });
        expect(verdict(run), said(run)).toBe(passVerdict);
        expect(run.code, said(run)).toBe(0);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools)(
    "prints the machine's host name in no line, whether the environment names it or bash reads it",
    async () => {
      const edge = await standIn(production);
      try {
        const planted = `planted-host-${randomUUID()}`;
        for (const { label, name, env } of [
          { label: "planted", name: planted, env: { HOSTNAME: planted } },
          { label: "read", name: hostname(), env: {} },
        ]) {
          const run = await check(`host name ${label}`, {
            OUTSIDE_EDGE_ADDRESS: edge.address,
            ...planLists(),
            ...env,
          });
          expect(verdict(run), said(run)).toBe(passVerdict);
          expect(run.stdout.split("\n").filter((line) => line.includes(name))).toEqual([]);
        }
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun", "edgeRun")
  );
});
