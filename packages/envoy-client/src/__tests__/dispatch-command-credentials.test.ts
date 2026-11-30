import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { commandDispatchSettings, dispatchSettings } from "../dispatch-config";
import { readEnvoyConfig } from "../envoy-config";
import type { sessionDispatchSettings } from "../session-settings";

type NoCommandOptions<T> =
  Extract<"tokenFileFlag" | "tokenFiles", keyof NonNullable<T>> extends never ? true : false;
const pluginOptions: NoCommandOptions<Parameters<typeof dispatchSettings>[2]> = true;
const sessionOptions: NoCommandOptions<Parameters<typeof sessionDispatchSettings>[2]> = true;
const directory = temporaryDirectories("command-credentials");

test("plugin entry points expose no command credential options", () => {
  expect(pluginOptions && sessionOptions).toBe(true);
});

test("a call's owner credential does not change a later command or plugin resolution", async () => {
  const cwd = directory();
  const env = {
    HOME: cwd,
    DISPATCH_URL: "https://dispatch.example",
    DISPATCH_TOKEN: fixtureSecret("default"),
  };
  const config = await readEnvoyConfig(`${cwd}/envoy.json`, env, { cwd });
  const owner = fixtureSecret("owner");
  const path = `${cwd}/owner-token`;
  writeFileSync(path, owner);
  const before = await commandDispatchSettings(env, config, {
    kind: "session",
    session: undefined,
  });
  const flagged = await commandDispatchSettings(env, config, { kind: "token-file", path });
  const after = await commandDispatchSettings(env, config, { kind: "session", session: undefined });
  const plugin = await dispatchSettings(env, config);
  for (const resolution of [before, flagged, after, plugin]) {
    if (!resolution.enabled) throw new Error(resolution.error ?? resolution.notice);
    expect(resolution.url).toBe("https://dispatch.example");
    expect(resolution.credential.scheme).toBe("Bearer");
    expect(resolution.credential.approveRoute).toBeUndefined();
  }
  if (!before.enabled || !flagged.enabled || !after.enabled || !plugin.enabled)
    throw new Error("unreachable");
  expect(before.credential.secret()).toBe(env.DISPATCH_TOKEN);
  expect(flagged.credential.secret()).toBe(owner);
  expect(after.credential.secret()).toBe(env.DISPATCH_TOKEN);
  expect(plugin.credential.secret()).toBe(env.DISPATCH_TOKEN);
});
