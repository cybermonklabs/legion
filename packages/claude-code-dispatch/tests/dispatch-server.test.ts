import { describe, expect, test } from "bun:test";
import { HostAbiClient } from "@legion/host-abi";
import { configuredValue } from "../src/claude-session";

describe("dispatch-server startup check", () => {
  test("configuredValue returns undefined for empty string", () => {
    expect(configuredValue("")).toBeUndefined();
  });

  test("configuredValue returns undefined for whitespace", () => {
    expect(configuredValue("  ")).toBeUndefined();
  });

  test("configuredValue returns the value for non-empty string", () => {
    expect(configuredValue("/tmp/test")).toBe("/tmp/test");
  });

  test("HostAbiClient can be instantiated with socketPath", () => {
    const client = new HostAbiClient({ socketPath: "/tmp/host-abi.sock" });
    expect(client).toBeInstanceOf(HostAbiClient);
  });

  test("HostAbiClient can be instantiated with pointerFile", () => {
    const client = new HostAbiClient({ pointerFile: "/tmp/host-abi-pointer" });
    expect(client).toBeInstanceOf(HostAbiClient);
  });
});
