/** `e2e/acceptance/restricted-sweep.sh` run with no deployment to read: with no SWEEP_ORIGIN it
 *  reads UNKNOWN and exits 2 before any request, and each input it refuses is refused by name,
 *  exit 2, before the network. Those rows name an origin at a port this process holds closed
 *  (`refusingOrigin`), so a row that reached the network would read another UNKNOWN than its own;
 *  the last row, every input whole, is their control: it reaches the closed port and says so. */

import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const sweepScript = fileURLToPath(new URL("../acceptance/restricted-sweep.sh", import.meta.url));
const bash = hostTool("bash") ?? "bash";
const scratch = temporaryDirectories("restricted-sweep-dry-run");
const withoutTools = skipWithout("curl", "jq", "bun");

/** The script run alone, with these variables and PATH and a TMPDIR of the row's own, and no
 *  other variable of this process's. */
function sweep(env: Readonly<Record<string, string | undefined>>) {
  return runBounded({
    argv: [bash, sweepScript],
    bound: "short",
    env: {
      PATH: process.env.PATH ?? "",
      TMPDIR: scratch("tmp"),
      ...Object.fromEntries(Object.entries(env).filter(([, value]) => value !== undefined)),
    },
    from: import.meta.url,
  });
}

/** Inputs of a one run whole, which each refusal row changes one of; the origin is the row's
 *  closed port. */
const inputs = {
  SWEEP_PROJECT: "TGT",
  SWEEP_FULL_TOKEN: "a-full-members-token",
  SWEEP_VIEWER_COOKIE: "dsession=a-viewers-cookie",
  SWEEP_VIEWER_SESSION: "ses-own-worker",
  SWEEP_WRITE_ISSUE: "TGT-1",
};

describe("with no deployment to read", () => {
  test(
    "no SWEEP_ORIGIN is UNKNOWN, exit 2, before any request",
    async () => {
      const { code, stdout } = await sweep({});
      expect(stdout).toBe(
        "UNKNOWN: SWEEP_ORIGIN is required: the deployment origin, https://<host>[:<port>]\n"
      );
      expect(code).toBe(2);
    },
    rowLimit("short")
  );

  test.each([
    [
      "plain http to a host off this machine",
      { SWEEP_ORIGIN: "http://dispatch.example" },
      "UNKNOWN: SWEEP_ORIGIN must be https://",
    ],
    [
      "an origin with a path",
      { SWEEP_ORIGIN: "https://dispatch.example/api" },
      "UNKNOWN: SWEEP_ORIGIN must be an origin alone",
    ],
    [
      "a project key Dispatch refuses",
      { SWEEP_PROJECT: "tgt" },
      "UNKNOWN: SWEEP_PROJECT is no project key: tgt",
    ],
    [
      "neither a full member's token nor a fills file",
      { SWEEP_FULL_TOKEN: undefined },
      "UNKNOWN: SWEEP_FULL_TOKEN is required",
    ],
    [
      "a mode the sweep has none of",
      { SWEEP_MODE: "runner" },
      "UNKNOWN: SWEEP_MODE must be fills or writer",
    ],
    [
      "fills mode with no viewer named",
      { SWEEP_MODE: "fills", SWEEP_FILLS_FILE: "fills.tsv" },
      "UNKNOWN: SWEEP_VIEWER is required in fills mode",
    ],
    [
      "fills mode with no file to write",
      { SWEEP_MODE: "fills", SWEEP_VIEWER: "bob@outside.example" },
      "UNKNOWN: SWEEP_FILLS_FILE is required in fills mode",
    ],
    [
      "fills mode with a viewer that is no login",
      { SWEEP_MODE: "fills", SWEEP_FILLS_FILE: "fills.tsv", SWEEP_VIEWER: "bob" },
      "UNKNOWN: SWEEP_VIEWER is no login: bob",
    ],
    [
      "a viewer's cookie with no name",
      { SWEEP_VIEWER_COOKIE: "a-value" },
      "UNKNOWN: SWEEP_VIEWER_COOKIE must be <name>=<value>",
    ],
    [
      "no viewer's cookie",
      { SWEEP_VIEWER_COOKIE: undefined },
      "UNKNOWN: SWEEP_VIEWER_COOKIE is required",
    ],
    [
      "a full member's cookie with no name",
      { SWEEP_FULL_COOKIE: "a-value" },
      "UNKNOWN: SWEEP_FULL_COOKIE must be <name>=<value>",
    ],
    [
      "an issue of another project to write on",
      { SWEEP_WRITE_ISSUE: "OWN-1" },
      "UNKNOWN: SWEEP_WRITE_ISSUE is no issue of TGT: OWN-1",
    ],
    [
      "a window of no seconds",
      { SWEEP_LIVE_SECONDS: "0" },
      "UNKNOWN: SWEEP_LIVE_SECONDS must be a whole number of seconds",
    ],
    [
      "neither a session nor an issue of the viewer's own for the live check's control",
      { SWEEP_VIEWER_SESSION: undefined },
      "UNKNOWN: SWEEP_VIEWER_SESSION or SWEEP_VIEWER_ISSUE is required",
    ],
    [
      "both a session and an issue of the viewer's own",
      { SWEEP_VIEWER_ISSUE: "OWN-1" },
      "UNKNOWN: SWEEP_VIEWER_SESSION and SWEEP_VIEWER_ISSUE each name a control",
    ],
    [
      "an issue of the swept project as the viewer's own",
      { SWEEP_VIEWER_SESSION: undefined, SWEEP_VIEWER_ISSUE: "TGT-2" },
      "UNKNOWN: SWEEP_VIEWER_ISSUE is an issue of TGT, which the viewer must not see: TGT-2",
    ],
    [
      "a session of the viewer's that is no session id",
      { SWEEP_VIEWER_SESSION: "ses own" },
      "UNKNOWN: SWEEP_VIEWER_SESSION is no session id: ses own",
    ],
    [
      "a writer with no fills to send its direct messages by",
      { SWEEP_MODE: "writer" },
      "UNKNOWN: SWEEP_FILLS_FILE is required in writer mode",
    ],
    [
      "a runner that holds a full member's token",
      { SWEEP_FILLS_FILE: "fills.tsv" },
      "UNKNOWN: a runner holds no full member's credential",
    ],
    [
      "a runner's window shorter than the writer's delivery bound and two writes",
      { SWEEP_FILLS_FILE: "fills.tsv", SWEEP_FULL_TOKEN: undefined, SWEEP_LIVE_SECONDS: "44" },
      "UNKNOWN: SWEEP_LIVE_SECONDS must be at least 45 on a runner",
    ],
    [
      "a conversation file that names no session",
      { SWEEP_CONVERSATION_FILE: "a-slug" },
      "UNKNOWN: SWEEP_CONVERSATION_FILE must be <session id>/<slug>: a-slug",
    ],
  ] as const)(
    "%s is UNKNOWN, exit 2, named, before any request",
    async (_what, change, message) => {
      const { code, stdout } = await sweep({
        SWEEP_ORIGIN: refusingOrigin(),
        ...inputs,
        ...change,
      });
      expect(stdout).toStartWith(message);
      expect(stdout.split("\n").filter((line) => line !== "")).toHaveLength(1);
      expect(code).toBe(2);
    },
    rowLimit("short")
  );

  test.skipIf(withoutTools)(
    "every input whole, at an origin that answers nothing, is UNKNOWN, never PASS",
    async () => {
      const { code, stdout } = await sweep({ SWEEP_ORIGIN: refusingOrigin(), ...inputs });
      expect(stdout).toContain("UNKNOWN: GET /api/v1/whoami as the viewer answered curl failed");
      expect(code).toBe(2);
    },
    rowLimit("short")
  );
});
