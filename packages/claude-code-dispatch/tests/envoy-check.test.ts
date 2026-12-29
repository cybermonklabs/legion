import { describe, expect, test } from "bun:test";
import { HostAbiClient } from "@legion/host-abi";
import { EnvoyPluginMissingError, requireEnvoyPlugin } from "../src/envoy-check";

describe("requireEnvoyPlugin", () => {
  test("returns HostAbiClient when socket path env var is set", () => {
    const env = { ENVOY_HOST_ABI_SOCKET: "/tmp/host-abi.sock" };
    const client = requireEnvoyPlugin(env);
    expect(client).toBeInstanceOf(HostAbiClient);
  });

  test("returns HostAbiClient when pointer file env var is set", () => {
    const env = { ENVOY_HOST_ABI_POINTER: "/tmp/host-abi-pointer" };
    const client = requireEnvoyPlugin(env);
    expect(client).toBeInstanceOf(HostAbiClient);
  });

  test("throws EnvoyPluginMissingError when no env var is set", () => {
    expect(() => requireEnvoyPlugin({})).toThrow(EnvoyPluginMissingError);
  });

  test("throws EnvoyPluginMissingError when env vars are empty", () => {
    expect(() =>
      requireEnvoyPlugin({
        ENVOY_HOST_ABI_SOCKET: "",
        ENVOY_HOST_ABI_POINTER: "",
      })
    ).toThrow(EnvoyPluginMissingError);
  });

  test("throws EnvoyPluginMissingError when env vars are whitespace", () => {
    expect(() =>
      requireEnvoyPlugin({
        ENVOY_HOST_ABI_SOCKET: "  ",
        ENVOY_HOST_ABI_POINTER: "  ",
      })
    ).toThrow(EnvoyPluginMissingError);
  });

  test("error message names the claude-envoy plugin", () => {
    try {
      requireEnvoyPlugin({});
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(EnvoyPluginMissingError);
      expect((error as Error).message).toContain("claude-envoy");
    }
  });
});
