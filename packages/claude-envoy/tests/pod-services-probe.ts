/**
 * Run by no-pod-services.test.ts as a `bun test` of its own from this package's directory, so this
 * package's bunfig.toml preloads apply to it as they do to every row here: one Dispatch call whose
 * settings and credential come from the process's own environment, as the plugin's calls do.
 */
import { test } from "bun:test"
import { join } from "node:path"
import { dispatchSettings } from "@legion/envoy-client/dispatch-config"
import { readEnvoyConfig } from "@legion/envoy-client/envoy-config"

test("a Dispatch call made from this process's own environment", async () => {
  const { HOME } = process.env
  if (HOME === undefined) throw new Error("HOME is not set")
  const config = await readEnvoyConfig(join(HOME, "envoy.json"), process.env, { cwd: HOME })
  const dispatch = await dispatchSettings(process.env, config, { session: "pod-services-probe" })
  if (!dispatch.enabled) return
  try {
    await dispatch.credential.headers("GET", `${dispatch.url}/api/v1/whoami`)
  } catch {
    // The row reads the requests its stand-in received, never this call's answer, a refusal
    // included.
  }
})
