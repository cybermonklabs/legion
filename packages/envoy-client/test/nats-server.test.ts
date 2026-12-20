import { describe, expect, test } from "bun:test";
import { boundAddress } from "./nats-server";

const HOST = "127.9.8.7";

// The lines nats-server 2.10.29 writes for the two ports it binds, as `docker logs` gives them.
const LOG = [
  "[1] 2026/12/20 01:48:38.756577 [INF] Starting http monitor on 127.9.8.7:40495",
  "[1] 2026/12/20 01:48:38.759800 [INF] Listening for client connections on 127.9.8.7:44149",
  "[1] 2026/12/20 01:48:38.759896 [INF] Server is ready",
].join("\n");

describe("boundAddress", () => {
  test("reads each port the server logged on its own address", () => {
    expect(boundAddress("c", LOG, "Listening for client connections on", HOST)).toBe(
      "127.9.8.7:44149"
    );
    expect(boundAddress("c", LOG, "Starting http monitor on", HOST)).toBe("127.9.8.7:40495");
  });

  test("refuses a port logged on another address, naming the container and the line", () => {
    expect(() => boundAddress("c", LOG, "Starting http monitor on", "127.1.2.3")).toThrow(
      'NATS container c: its log names no port on 127.1.2.3 after "Starting http monitor on"'
    );
  });

  // Unescaped, "(monitor)" is a group: the pattern matches the line without the parentheses and
  // captures "monitor" as the host, and misses the line that holds the text.
  test("matches `line` as literal text, regex characters included", () => {
    const line = "Starting http (monitor) on";
    expect(boundAddress("c", `[INF] ${line} ${HOST}:40495`, line, HOST)).toBe("127.9.8.7:40495");
    expect(() => boundAddress("c", LOG, line, HOST)).toThrow(
      `NATS container c: its log names no port on ${HOST} after "${line}"`
    );
  });
});
