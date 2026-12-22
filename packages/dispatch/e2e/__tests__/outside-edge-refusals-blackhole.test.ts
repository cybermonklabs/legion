import { expect, test } from "bun:test";
import { rowLimit } from "./bounded-subprocess";
import {
  edgeFixtures,
  linesOf,
  markerNotVisible,
  said,
  scriptName,
  withoutTools,
} from "./outside-edge-refusals-fixtures";
import { verdict } from "./outside-path-reach-fixtures";

const { check, planLists } = edgeFixtures(import.meta.url);
const requireBlackhole =
  process.env.GITHUB_ACTIONS === "true" && process.env.DISPATCH_REQUIRE_BLACKHOLE === "1";

if (requireBlackhole && withoutTools) {
  throw new Error("the blackhole tests require the edge script's host tools");
}

test.skipIf(withoutTools)(
  `${scriptName} (e) reads UNKNOWN at an edge address that answers nothing, under the script's own bounds`,
  async () => {
    // TEST-NET-1 (RFC 5737), reserved for documentation: a network drops the connect or
    // refuses it, and either way no marker is seen. The default bounds are 3 s to connect, so
    // the three controls take at most about 9 s.
    const run = await check("e blackhole", {
      OUTSIDE_EDGE_ADDRESS: "192.0.2.1",
      OUTSIDE_EDGE_ALLOW_HTTP: undefined,
      OUTSIDE_EDGE_CONNECT_SECONDS: undefined,
      OUTSIDE_EDGE_READ_SECONDS: undefined,
      ...planLists(),
    });
    expect(linesOf(run, "control").length, said(run)).toBe(3);
    for (const shown of linesOf(run, "control")) {
      expect(shown, said(run)).toMatch(/^control \S+ 000 none body-sha256 none; curl exit \d+: /);
      if (requireBlackhole) {
        expect(shown, said(run)).toMatch(/^control \S+ 000 none body-sha256 none; curl exit 28: /);
      }
    }
    expect(verdict(run), said(run)).toBe(markerNotVisible("dispatch-healthz"));
    expect(run.code, said(run)).toBe(2);
  },
  // The script, a bounded child under the bound of a run that probes.
  rowLimit("edgeRun")
);
