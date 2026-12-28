import { dirname, join, sep } from "node:path"
import { clientBuild, clientConnectionName } from "@legion/envoy-client/nats-connection"

function pluginCacheSegments(bundlePath: string): string[] | undefined {
  const parts = bundlePath.split(sep)
  for (let index = 0; index + 1 < parts.length; index++) {
    if (parts[index] === "plugins" && parts[index + 1] === "cache") return parts.slice(index + 2)
  }
  return undefined
}

export function installedPluginVersion(bundlePath: string): string | undefined {
  return pluginCacheSegments(bundlePath)?.[2]
}

export function channelConnectionName(
  name: string,
  bundlePath: string,
  packageName: string,
): string {
  const version = installedPluginVersion(bundlePath)
  return clientConnectionName(
    name,
    clientBuild(
      join(dirname(bundlePath), "build-commit"),
      version === undefined ? undefined : { name: packageName, version },
    ),
  )
}
