import type { CommandStarters } from "@legion/envoy-client/host/record-delivery"
import { TakeUnansweredError } from "@legion/pi-shared/accept-user-turn"
import { hasProcessEnded, processStartedLater } from "./codex/codex-process-reads"

export class CommandAtWorkError extends Error {
  override readonly name = "CommandAtWorkError"

  constructor() {
    super("the process that started this command still works on it")
  }
}

export const commandStarters: CommandStarters = {
  async own() {
    const { pid } = process
    const started = await processStartedLater(pid)
    return started === undefined ? undefined : { pid, started }
  },
  async refuseAtWork(starter) {
    if (starter.pid === process.pid) return
    if ((await processStartedLater(starter.pid)) !== starter.started) return
    if (await hasProcessEnded(starter)) return
    const atWork = new CommandAtWorkError()
    if (process.env["LEGION_CONTROL"] === "at-work-unanswered") {
      throw new TakeUnansweredError(atWork.message)
    }
    throw atWork
  },
}
