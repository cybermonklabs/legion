import { expect, test } from "bun:test"
import { copyFileSync } from "node:fs"
import { join } from "node:path"
import { span } from "@legion/test-fixtures/wait"
import { codexInboxDirectory, hookTakeState } from "../src/codex/codex-inbox"
import { codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { readCodexPhaseNews, releaseCodexHookTake } from "../src/legion/codex-phase-news"
import { codexConversations, hookContextRow, toolCallRow, turnEnded, turnStarted } from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const MANAGED_ROLE = "managed-codex-role"

for (const [what, late] of [["after the turn's end", true], ["before the turn's end, and a kill before the confirmation", false]] as const) {
  test(`F3 a managed worker's message whose row comes ${what} shows once over a new generation`, async () => {
    const run = open(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    journal.append(...(late ? [turnStarted] : [turnStarted, toolCallRow()]))
    const env = { ...run.managedRole(journal), ...run.nativeQueue() }
    await run.start(journal, { env })
    const frame = run.person("019c0000-0000-7000-8000-000000000001", "Ship it.")
    const sent = run.send(frame)
    const context = await run.postToolUse(env)
    expect(context).toContain("Ship it.")
    if (late) {
      journal.append(turnEnded)
      await span(1_500, "the end of the turn")
      journal.append(hookContextRow(context))
      await span(8_000, "the answer")
      console.log("F3 first process", late, sent.answers(), JSON.stringify(run.recorded()))
    } else journal.append(hookContextRow(context), turnEnded)
    await run.kill()

    const source = { home: run.home, sessionID: THREAD, claimToken: MANAGED_ROLE, generation: 2, retryLockedUntil: new AbortController().signal }
    const inbox = codexInboxDirectory(run.state, THREAD)
    const phase = await readCodexPhaseNews(source, true)
    for (const receipt of phase.hooks) {
      const take = await hookTakeState(receipt.inbox, receipt.entry)
      console.log("F3 owed at generation 2", receipt.generation, receipt.hostConfirmed, take, receipt.reservation !== null)
      if (take === "waiting" && receipt.reservation !== null)
        await releaseCodexHookTake(source, receipt.inbox, receipt.entry, receipt.reservation)
    }
    console.log("F3 waiting", run.waiting(), join(inbox, "waiting").slice(-20))
    const marker = env.LEGION_CODEX_THREAD_FILE ?? ""
    const next = join(run.home, "thread-2.json")
    copyFileSync(marker, next)
    copyFileSync(codexRoleBindingPath(marker), codexRoleBindingPath(next))
    let again: { message: string } | undefined
    void run.nextNativeRun().then((one) => (again = one), () => undefined)
    await run.start(journal, { env: { ...env, LEGION_GENERATION: "2", LEGION_CODEX_THREAD_FILE: next } })
    const repeat = run.send(frame)
    await span(8_000, "a second showing")
    console.log("F3 second process", late, repeat.answers(), JSON.stringify(run.recorded()), JSON.stringify(again))
    expect(again).toBeUndefined()
  })
}
