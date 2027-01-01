import { type SessionConfigFile, sessionDispatchUrl } from "@legion/envoy-client/session-settings"

export async function pinOwnDispatchServer(
  env: Record<string, string | undefined>,
  configFile: SessionConfigFile,
  ownDirectory: string,
): Promise<boolean> {
  if ((env["DISPATCH_URL"] ?? "") !== "") return true
  delete env["DISPATCH_URL"]
  const url = await sessionDispatchUrl(configFile, env, { cwd: ownDirectory })
  if (url === undefined) return false
  env["DISPATCH_URL"] = url
  return true
}
