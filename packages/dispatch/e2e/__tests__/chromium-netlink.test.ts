import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";

import {
  buildChromiumNetlinkLibrary,
  chromiumNetlinkLibrary,
  removeChromiumNetlinkLibrary,
} from "../chromium-network";
import { runBounded } from "./bounded-subprocess";

/** e2e/chromium-netlink.c, the library every Chromium of the browser suite preloads
 *  (e2e/chromium-network.ts), driven here through Python, whose `socket.socket` makes each socket
 *  with the C library's `socket`, the call the library takes the place of. Chromium itself is no
 *  instrument here: what it does with a socket refused is what the browser rows read, and a row
 *  here could only read whether a host's network changed while it ran. These rows hold the library
 *  to the one thing it does: of the sockets a process makes, it refuses NETLINK_ROUTE alone. */

const python = hostTool("python3");
const missing = [
  ...(process.platform === "linux" ? [] : ["Linux, whose loader reads LD_PRELOAD"]),
  ...(python === null ? ["python3 on this host's PATH"] : []),
  ...(hostTool("cc") === null ? ["cc on this host's PATH"] : []),
];
const live = missing.length === 0;
if (!live) {
  console.warn(
    `Skipped the tests in ${import.meta.path}. This host does not have: ${missing.join("; ")}.`
  );
}

beforeAll(() => {
  if (live) buildChromiumNetlinkLibrary();
});

afterAll(() => {
  if (live) removeChromiumNetlinkLibrary();
});

// The library lives in a directory of the run's own, which no other user reads, and the build
// refuses a directory already there rather than write a library into it.
test.skipIf(!live)(
  "the library is built in a directory this run made and this user alone reads",
  () => {
    expect(statSync(dirname(chromiumNetlinkLibrary)).mode & 0o777).toBe(0o700);
    expect(() => buildChromiumNetlinkLibrary()).toThrow(/EEXIST/u);
  }
);

/** Runs, in a process of its own whose environment names `named` as the run's library, the
 *  module's build and then its removal, and prints `built`, or the build's error, and then whether
 *  the named file is still there. The module names its library as it loads, so each case needs a
 *  process of its own. */
async function withNamedLibrary(named: string): Promise<string> {
  const module = fileURLToPath(new URL("../chromium-network.ts", import.meta.url));
  const script = `
    const { existsSync } = await import("node:fs");
    const network = await import(${JSON.stringify(module)});
    try {
      network.buildChromiumNetlinkLibrary();
      console.log("built");
    } catch (error) {
      console.log("refused: " + String(error).split(":")[1]);
    }
    network.removeChromiumNetlinkLibrary();
    console.log(existsSync(${JSON.stringify(named)}) ? "kept" : "removed");
  `;
  const { DISPATCH_E2E_CHROMIUM_NETLINK_OWNED: _owned, ...env } = process.env;
  const run = await runBounded({
    argv: [process.execPath, "-e", script],
    bound: "short",
    env: { ...env, DISPATCH_E2E_CHROMIUM_NETLINK: named },
    from: import.meta.url,
  });
  expect({ code: run.code, stderr: run.stderr }).toEqual({ code: 0, stderr: "" });
  return run.stdout;
}

// A library the caller names (e2e/visual-run.sh builds one on the host for the container it runs
// Playwright in) is used as given: the run builds nothing, and its teardown leaves it in place.
test("a library the caller names is neither built nor removed", async () => {
  const directory = mkdtempSync(join(tmpdir(), "chromium-netlink-named-"));
  try {
    const named = join(directory, "given.so");
    writeFileSync(named, "the caller's library");
    expect(await withNamedLibrary(named)).toBe("built\nkept\n");
  } finally {
    rmSync(directory, { force: true, recursive: true });
  }
});

// A named library this process cannot read stops the run at its setup, by name: a loader skips a
// preload it cannot open with no sound, and Chromium would then meet every change of the network.
test("a library the caller names that is missing stops the run by name", async () => {
  const directory = mkdtempSync(join(tmpdir(), "chromium-netlink-named-"));
  try {
    expect(await withNamedLibrary(join(directory, "missing.so"))).toBe(
      "refused:  DISPATCH_E2E_CHROMIUM_NETLINK names " +
        `${join(directory, "missing.so")}, which this process cannot read\nremoved\n`
    );
  } finally {
    rmSync(directory, { force: true, recursive: true });
  }
});

/** Makes a socket of each kind and prints the kind's name and `made`, or the error that refused
 *  it: a TCP socket, a NETLINK_KOBJECT_UEVENT socket (Chromium's device monitor's family) and a
 *  NETLINK_ROUTE socket, in that order. */
const sockets = `
import socket
for name, family, kind, protocol in [
    ("tcp", socket.AF_INET, socket.SOCK_STREAM, 0),
    ("netlink uevent", socket.AF_NETLINK, socket.SOCK_RAW, 15),
    ("netlink route", socket.AF_NETLINK, socket.SOCK_RAW, 0),
]:
    try:
        socket.socket(family, kind, protocol).close()
        print(name, "made")
    except OSError as error:
        print(name, type(error).__name__, error.errno)
`;

async function socketsMade(env: Record<string, string>): Promise<string> {
  const run = await runBounded({
    argv: [python ?? "python3", "-c", sockets],
    bound: "short",
    env,
    from: import.meta.url,
  });
  expect({ code: run.code, stderr: run.stderr }).toEqual({ code: 0, stderr: "" });
  return run.stdout;
}

test.skipIf(!live)(
  "with the library preloaded, a process is refused NETLINK_ROUTE alone",
  async () => {
    expect(await socketsMade({ LD_PRELOAD: chromiumNetlinkLibrary })).toBe(
      "tcp made\nnetlink uevent made\nnetlink route PermissionError 13\n"
    );
  }
);

test.skipIf(!live)("without it, the same process makes every one of those sockets", async () => {
  expect(await socketsMade({})).toBe("tcp made\nnetlink uevent made\nnetlink route made\n");
});
