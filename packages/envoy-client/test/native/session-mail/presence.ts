import type { EnvoyPresence } from "@legion/contracts/envoy-native";

/** @internal The presence of a program in these tests. */
export const presenceOf = (session: string, program: string): EnvoyPresence => ({
  protocol: 1,
  session_id: session,
  client_instance_id: program,
  instance_missing: false,
  plugin: "test",
  plugin_version: "1",
  machine_id: "machine",
  host: "host",
  dir: "/work",
  title: "session",
  capabilities: [],
});
