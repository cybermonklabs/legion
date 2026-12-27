import { join } from "node:path"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { codexPhaseNewsDirectory } from "../src/legion/codex-phase-news"
import { registration, startPhaseFixture, threadId } from "./codex-role-fixture"

export type Routes = Readonly<Record<string, (body: unknown) => Response | Promise<Response>>>

export const databaseIn = (home: string): string =>
  join(codexPhaseNewsDirectory(home, threadId), "phase-inputs.sqlite")

export async function startLifecycle(
  home: string,
  routes: Routes = {},
  options: { readonly env?: Record<string, string>; readonly lifecyclePreload?: string } = {},
) {
  const answers: Routes = {
    register: () => Response.json(registration),
    ready: () => new Response(null, { status: 204 }),
    owed: () => Response.json({ owes: true, work: "the implementation" }),
    task: () => Response.json({ task: "" }),
    ...routes,
  }
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const answer = answers[new URL(request.url).pathname.replace("/legion/v1/claims/", "")]
      return answer?.(await request.json()) ?? new Response(null, { status: 404 })
    },
  })
  try {
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      ...options,
    })
    return {
      ...role,
      async [Symbol.asyncDispose]() {
        await role.kill()
        await daemon.stop(true)
      },
    }
  } catch (error) {
    await daemon.stop(true)
    throw error
  }
}
