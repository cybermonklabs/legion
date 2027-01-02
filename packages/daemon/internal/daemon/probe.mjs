export default function probeControllerPlugins() {
  const loaded = globalThis[Symbol.for("legion.pi-legion.loaded")];
  const envoy = globalThis[Symbol.for("legion.pi-shared.envoy-plugin-interface")];
  const legacy = globalThis[Symbol.for("legion.pi-envoy.legion-loaded")];
  let answer = loaded
    ? `LEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=${loaded.from}\nLEGION_PLUGIN_ENVOY_INTERFACE=${loaded.envoyInterface}\n`
    : "LEGION_PLUGIN_LOADED=no\n";
  const publisher = envoy?.publishers?.[0];
  answer +=
    publisher === undefined
      ? "LEGION_ENVOY_INTERFACE=none\n"
      : `LEGION_ENVOY_INTERFACE=${envoy.version}\nLEGION_ENVOY_LOADED_FROM=${publisher}\n`;
  if (legacy !== undefined) answer += `LEGION_LEGACY_PLUGIN_LOADED_FROM=${legacy}\n`;
  process.stderr.write(answer);
}
