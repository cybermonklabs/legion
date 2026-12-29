import { HostAbiClient } from "@legion/host-abi";
import { configuredValue } from "./claude-session";

const ENVOY_PLUGIN_NAME = "claude-envoy";

const HOST_ABI_POINTER_VARIABLE = "ENVOY_HOST_ABI_POINTER";

const HOST_ABI_SOCKET_VARIABLE = "ENVOY_HOST_ABI_SOCKET";

export function requireEnvoyPlugin(
  env: Readonly<Record<string, string | undefined>>
): HostAbiClient {
  const socketPath = configuredValue(env[HOST_ABI_SOCKET_VARIABLE]);
  if (socketPath !== undefined) {
    return new HostAbiClient({ socketPath });
  }
  const pointerFile = configuredValue(env[HOST_ABI_POINTER_VARIABLE]);
  if (pointerFile !== undefined) {
    return new HostAbiClient({ pointerFile });
  }
  throw new EnvoyPluginMissingError();
}

export class EnvoyPluginMissingError extends Error {
  readonly name = "EnvoyPluginMissingError";

  constructor() {
    super(
      `The ${ENVOY_PLUGIN_NAME} plugin must be loaded before the dispatch plugin. ` +
        `Add ${ENVOY_PLUGIN_NAME} to your Claude Code plugins and restart the session.`
    );
  }
}
