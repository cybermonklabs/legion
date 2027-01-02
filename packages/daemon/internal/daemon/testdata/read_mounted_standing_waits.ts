import { z } from "zod";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { createLegionTool, type LegionClaimToolSession } from "./src/tools";

interface Probe {
  daemon: string;
  dispatch: string;
  dispatchToken: string;
  contract: number;
  claim: LegionClaimToolSession;
  onlyIssue?: boolean;
}

async function main() {
  const probe: Probe = await Bun.stdin.json();
  const loopback = (input: string) => {
    const url = new URL(input);
    if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || url.username || url.password) {
      throw new Error("non-fixture-address");
    }
  };
  loopback(probe.daemon);
  loopback(probe.dispatch);
  const chunks: string[] = [];
  const issueExit = await runDispatchCli(
    ["read", "--issue", probe.claim.issue],
    { DISPATCH_URL: probe.dispatch, DISPATCH_TOKEN: probe.dispatchToken },
    {
      cwd: process.cwd(),
      readText: () => { throw new Error("unexpected-read-text"); },
      stdout: (text) => { chunks.push(text); },
      stderr: () => {},
      nearestAncestorNamed: () => undefined,
    },
  );
  if (issueExit !== 0) throw new Error(`dispatch-cli-exit-${issueExit}`);
  const issueText = chunks.join("");
  if (probe.onlyIssue) return { issueText };

  const daemon = createLegionDaemonClient(probe.daemon, { pluginContract: probe.contract, fetch });
  function unused(): never { throw new Error("unrelated-tool-dependency"); }
  const tool = createLegionTool({
    pi: { zod: z } as unknown as PiApi,
    daemon: () => daemon,
    session: () => probe.claim,
    dispatch: async (_sessionID, options) => new DispatchClient(probe.dispatch, bearerCredential(probe.dispatchToken), fetch, options),
    controllerGrant: unused,
    onUpdateAnswered: unused,
    handoffReport: unused,
    branchHead: unused,
  });
  const context: SessionContext = {
    cwd: process.cwd(), hasUI: false, agent: { kind: "main" },
    sessionManager: {
      getSessionId: () => probe.claim.sessionID, getSessionFile: () => undefined,
      ensureOnDisk: unused, getEntries: () => [],
    },
    setInterval: unused, setTimeout: unused, ui: { notify: unused },
  };
  const out = await tool.execute("mounted-wait-record", { op: "read_record", issue: probe.claim.issue }, undefined, undefined, context);
  if (out.isError || out.details == null || !("record" in out.details)) throw new Error("record-tool-did-not-read");
  return { record: out.details.record, issueText };
}

try {
  console.log(JSON.stringify(await main()));
} catch {
  console.error("mounted-wait-probe-failed");
  process.exitCode = 1;
}
