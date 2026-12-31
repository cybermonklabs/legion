import type { CommandStarters } from "@legion/envoy-client/host/record-delivery"
import { TakeUnansweredError } from "@legion/pi-shared/accept-user-turn"
import { hasProcessEnded, processStartedLater } from "./codex/codex-process-reads"

export const commandStarters: CommandStarters = {
  async own() {
    const { pid } = process
    const started = await processStartedLater(pid)
    return started === undefined ? undefined : { pid, started }
  },
  async refuseAtWork(starter) {
    if (!(process.env["LEGION_CONTROL"] === "start-own") && starter.pid === process.pid) return
    if (!(process.env["LEGION_CONTROL"] === "start-unreadable") && (await processStartedLater(starter.pid)) !== starter.started) return
    if (await hasProcessEnded(starter)) return
    throw new ((process.env["LEGION_CONTROL"] === "start-plain-error") ? Error : TakeUnansweredError)("the process that started this command still works on it")
  },
}
