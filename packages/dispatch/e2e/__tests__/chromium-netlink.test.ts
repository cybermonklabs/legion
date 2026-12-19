import { beforeAll, expect, test } from "bun:test";
import { hostTool } from "@legion/test-fixtures/host-tools";

import { buildChromiumNetlinkLibrary, chromiumNetlinkLibrary } from "../chromium-network";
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
