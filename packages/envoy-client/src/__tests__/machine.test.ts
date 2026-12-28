import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { hostname } from "node:os";
import { machineID, machineLabel } from "../machine";

const KEYS = ["HOSTNAME", "ENVOY_MACHINE_ID", "ENVOY_MACHINE_LABEL"] as const;

describe("machineID", () => {
  let saved: Partial<Record<(typeof KEYS)[number], string>>;
  beforeEach(() => {
    saved = {};
    for (const key of KEYS) {
      if (process.env[key] !== undefined) saved[key] = process.env[key];
      delete process.env[key];
    }
  });
  afterEach(() => {
    for (const key of KEYS) {
      const value = saved[key];
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  });

  test("uses the OS hostname instead of the HOSTNAME environment variable", () => {
    process.env.HOSTNAME = "envoy-test-hostname-override";
    expect(machineID()).toBe(hostname());
    expect(machineID()).not.toBe(process.env.HOSTNAME);
  });

  test("honors the listener's logical machine name when ENVOY_MACHINE_ID is set", () => {
    process.env.ENVOY_MACHINE_ID = "logical-machine-name";
    expect(machineID()).toBe("logical-machine-name");
  });

  test("the machine label is the launch's ENVOY_MACHINE_LABEL, trimmed, and never the machine id", () => {
    process.env.ENVOY_MACHINE_ID = "example-pod-a";
    process.env.ENVOY_MACHINE_LABEL = " example-devpods\n";
    expect(machineLabel()).toBe("example-devpods");
    expect(machineID()).toBe("example-pod-a");
  });

  test("a launch that names no label, or a blank one, gives no machine label", () => {
    process.env.ENVOY_MACHINE_ID = "example-pod-a";
    expect(machineLabel()).toBeUndefined();
    process.env.ENVOY_MACHINE_LABEL = "  ";
    expect(machineLabel()).toBeUndefined();
  });
});
