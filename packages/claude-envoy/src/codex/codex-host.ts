import { join } from "node:path"
import { HOST_ABI_MAJOR, hostAbiPointerFilename, startHostAbiServer } from "@legion/host-abi"
import type { CodexSessionRecord } from "./codex-session-record"
import { findTranscript, latestTurnCwd } from "./codex-transcript"

type ThreadInfo = Pick<CodexSessionRecord, "session_id" | "codex_home" | "cwd" | "transcript_path">

export type CodexHost = Awaited<ReturnType<typeof startCodexHost>>

export async function startCodexHost(hostPid: number, stateDirectory: string) {
  const server = await startHostAbiServer({
    hostPid,
    pointerFile: join(stateDirectory, hostAbiPointerFilename(hostPid)),
  })
  const threads = new Map<string, { record: ThreadInfo; check: () => Promise<void> }>()
  server.onMethod("ping", async () => true)
  server.onMethod("lookup-thread", async (session) => {
    const binding = threads.get(session)
    if (binding === undefined) return null
    await binding.check()
    if (threads.get(session) !== binding) return null
    const { session_id, codex_home, cwd, transcript_path } = binding.record
    const transcript = await findTranscript(codex_home, session, transcript_path).catch(
      () => transcript_path,
    )
    const latest = await latestTurnCwd(transcript)
    await binding.check()
    if (threads.get(session) !== binding) return null
    return { session_id, codex_home, cwd: latest ?? cwd, transcript_path: transcript }
  })
  return {
    server,
    register(record: ThreadInfo, enabled: boolean, check: () => Promise<void>) {
      const session = record.session_id
      const binding = { record, check }
      threads.set(session, binding)
      server.register({
        session,
        major: HOST_ABI_MAJOR,
        capabilities: ["person-turn", "lookup-thread"],
        ...(enabled ? {} : { deliveryMode: "standalone" as const }),
      })
      return () => {
        if (threads.get(session) !== binding) return
        threads.delete(session)
        server.unregister(session)
      }
    },
    async stop() {
      threads.clear()
      await server.stop()
    },
  }
}
