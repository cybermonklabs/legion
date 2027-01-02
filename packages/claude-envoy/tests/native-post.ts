import { afterAll, beforeAll } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { pathToFileURL } from "node:url"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ServerWebSocket } from "bun"
import type { NativeCall, NativeSettings } from "./codex-native-build"
import { NativeLink } from "./codex-native-link"
import { nativeEnvironment } from "./native-server"

const nativeEntry = pathToFileURL(join(import.meta.dir, "codex-native-entry.ts")).href

interface PostedLink {
  readonly link: NativeLink
  readonly ended: PromiseWithResolvers<false>
}

export interface NativePost {
  env(): Readonly<Record<string, string>>
  standIn(plugin: string, host: "claude" | "codex"): void
  opened(session: string): Promise<NativeLink>
}

export function nativePost(skip: boolean): NativePost {
  const directory = temporaryDirectory("native-post")
  const links: PostedLink[] = []
  let env: Readonly<Record<string, string>> = {}
  let calls = ""
  const stops: (() => unknown)[] = []

  beforeAll(async () => {
    if (skip) return
    const posts = Bun.serve<PostedLink>({
      port: 0,
      hostname: loopbackHost(),
      fetch(request, server) {
        const data: PostedLink = { link: new NativeLink(), ended: Promise.withResolvers() }
        return server.upgrade(request, { data })
          ? undefined
          : new Response("a stand-in connects with a WebSocket", { status: 400 })
      },
      websocket: {
        open(socket: ServerWebSocket<PostedLink>) {
          links.push(socket.data)
          socket.data.link.opened((call: NativeCall) => void socket.send(JSON.stringify(call)))
        },
        message(socket, said) {
          socket.data.link.answered(JSON.parse(String(said)))
        },
        close(socket) {
          socket.data.link.closed()
          socket.data.ended.resolve(false)
          links.splice(links.indexOf(socket.data), 1)
        },
      },
    })
    stops.push(() => posts.stop(true))
    calls = `ws://${posts.hostname}:${posts.port}`
    const environment = await nativeEnvironment(directory)
    stops.push(environment.stop)
    env = environment.env
  })
  afterAll(async () => {
    for (const stop of stops.splice(0).reverse()) await stop()
  })

  async function openedLink(session: string): Promise<NativeLink | undefined> {
    for (const { link, ended } of [...links].reverse()) {
      if (await Promise.race([link.hasOpened(session), ended.promise])) return link
    }
    return undefined
  }

  return {
    env: () => env,
    standIn(plugin, host) {
      const settings: NativeSettings = { path: "native", calls }
      writeFileSync(
        join(plugin, "dist", "envoy-channel.js"),
        [
          `process.env["LEGION_TEST_CODEX_NATIVE"] = ${JSON.stringify(JSON.stringify(settings))}`,
          ...(host === "claude" ? ['process.argv.push("--claude")'] : []),
          `await import(${JSON.stringify(nativeEntry)})`,
          "",
        ].join("\n"),
      )
    },
    opened: (session) => until(`the native path of ${session} to open`, () => openedLink(session)),
  }
}
