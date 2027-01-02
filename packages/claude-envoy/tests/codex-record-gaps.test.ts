import { expect, test } from "bun:test"
import { mkdirSync, rmdirSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { forgetShownLines } from "../src/codex/codex-hook-output"
import {
  codexInboxDirectory,
  discardWaiting,
  hookTakes,
  noteHookTake,
  putInbox,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"
import { processIdentity } from "../src/codex/codex-process-reads"
import {
  codexConversations,
  hookContextRow,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnStarted,
} from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"

test("a stopped hook returns its status line to the same thread until another hook writes it", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const directory = codexInboxDirectory(run.state, THREAD)
  await run.start(journal)
  await putInbox(directory, { status: true, shell: true, content: "First status" })
  const hook = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  try {
    const take = {
      id: crypto.randomUUID(),
      hook: processIdentity(hook.pid),
      codex: processIdentity(process.pid),
      turnId: null,
      toolUseId: null,
    }
    const held = await takeInbox(directory, "hook", undefined, (name) =>
      noteHookTake(directory, name, take),
    )
    expect(held).toHaveLength(1)
    await discardWaiting(directory)
    expect(await takeInbox(directory, "prompt hook")).toEqual([])
    const name = held[0]?.name
    if (name === undefined) throw new Error("the hook took no status line")
    expect(await hookTakes(directory, name)).toHaveLength(1)
    const destination = join(directory, "waiting", name)
    mkdirSync(destination)
    try {
      expect(() => retryHookTake(directory, name)).toThrow()
    } finally {
      rmdirSync(destination)
    }
    expect(await hookTakes(directory, name)).toEqual([take])
  } finally {
    hook.stdin.end()
    await hook.exited
  }
  expect(await takeInbox(directory, "server")).toEqual([])
  await putInbox(directory, { status: true, content: "Next status" })
  journal.append(turnStarted, toolCallRow())
  const context = await run.postToolUse()
  expect(context).toContain("Next status")
  expect(context.match(/First status/g)).toHaveLength(1)
  journal.append(hookContextRow(context), toolResultRow("done"), turnEnded)
  expect(await takeInbox(directory, "prompt hook")).toEqual([])
  expect(run.queuedRuns()).toBe(0)
})

const interrupted = temporaryDirectory("codex-github-interruption")

test("a GitHub warning survives a restart while a hook holds it and is returned only after the hook exits", async () => {
  const directory = codexInboxDirectory(interrupted, THREAD)
  const content = "Check GitHub for updates"
  const name = await putInbox(directory, { content, status: true, githubWithheld: true })
  const ordinary = await putInbox(directory, { content: "Temporary status", status: true })
  const shown = await putInbox(directory, {
    content: "Already shown",
    status: true,
    githubWithheld: true,
  })
  const hook = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  try {
    const taken = await takeInbox(directory, "hook")
    expect(taken).toHaveLength(3)
    const take = {
      id: crypto.randomUUID(),
      hook: processIdentity(hook.pid),
      codex: processIdentity(process.pid),
      turnId: null,
      toolUseId: null,
    }
    for (const item of taken) await noteHookTake(directory, item.name, take)
    forgetShownLines(
      directory,
      taken.filter((item) => item.name === shown),
    )
    await discardWaiting(directory)
    expect(await hookTakes(directory, ordinary)).toHaveLength(0)
    expect(await hookTakes(directory, shown)).toHaveLength(0)
    expect(await hookTakes(directory, name)).toHaveLength(1)
    expect(await takeInbox(directory, "prompt hook")).toEqual([])
  } finally {
    hook.stdin.end()
    await hook.exited
  }
  await discardWaiting(directory)
  expect(await takeInbox(directory, "server")).toEqual([])
  const next = await takeInbox(directory, "prompt hook")
  expect(next.map(({ item }) => item.content)).toEqual([content])
  expect(await takeInbox(directory, "prompt hook")).toEqual([])
})
