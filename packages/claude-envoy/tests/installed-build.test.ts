import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { channelConnectionName, installedPluginVersion } from "../src/installed-build"

const makeDirectory = temporaryDirectories("installed-build")

test("the installed build is the version of the plugin cache path", () => {
  const installed =
    "/home/me/.claude/plugins/cache/legion-plugins/claude-envoy/afe10b2f3e1b/dist/envoy-channel.js"

  expect(installedPluginVersion(installed)).toBe("afe10b2f3e1b")
})

test("a bundle outside the plugin cache names no installed build", () => {
  const checkout = "/work/legion/packages/claude-envoy/dist/envoy-channel.js"

  expect(installedPluginVersion(checkout)).toBeUndefined()
})

test("the connection name ends with the channel's build", async () => {
  const commit = "0123456789abcdef0123456789abcdef01234567"
  const image = join(makeDirectory(), "dist")
  await mkdir(image, { recursive: true })
  await writeFile(join(image, "build-commit"), `${commit}\n`)

  expect(
    channelConnectionName(
      "claude-envoy-channel-ses_build",
      join(image, "envoy-channel.js"),
      "@sjawhar/claude-envoy",
    ),
  ).toBe(`claude-envoy-channel-ses_build legion@${commit}`)
  expect(
    channelConnectionName(
      "codex-envoy-channel-ses_build",
      "/home/me/.codex/plugins/cache/legion-plugins/codex-envoy/6.0.0/dist/envoy-channel.js",
      "@sjawhar/codex-envoy",
    ),
  ).toBe("codex-envoy-channel-ses_build @sjawhar/codex-envoy@6.0.0")
  expect(
    channelConnectionName(
      "claude-envoy-channel-ses_build",
      "/work/legion/packages/claude-envoy/dist/envoy-channel.js",
      "@sjawhar/claude-envoy",
    ),
  ).toBe("claude-envoy-channel-ses_build")
})
