import { expect, test } from "bun:test"
import { mkdir, mkdtemp, readdir, readFile, rm, utimes, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import {
  processReads,
  pruneStaleSessionHandoffs,
  pruneStaleSessionRoles,
  readForkedFrom,
  readPersistedRole,
  readSessionHandoff,
  roleStateFile,
  type ServedBefore,
  sessionHandoffDirectory,
  sessionHandoffFile,
  takeSessionHandoff,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  pruneStaleSessionTitles,
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeChosenTitle,
} from "../src/session-state"

test("the handoff file round-trips the current session id per Claude process", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-identity-"))
  try {
    const file = sessionHandoffFile(stateDirectory, 4242)
    expect(file).toBe(join(stateDirectory, "sessions", "4242", "session-id"))
    expect(await readSessionHandoff(file)).toBeUndefined()

    await writeSessionHandoff(file, "ses_new\n")

    expect(await readSessionHandoff(file)).toBe("ses_new")
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})

test("a fork names the sessions of its process that it came from, and any other start names none", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-forked-from-"))
  try {
    const file = sessionHandoffFile(stateDirectory, 4242)
    await writeSessionHandoff(file, "ses_first", true)
    expect(await readForkedFrom(file, "ses_first")).toEqual([])

    await writeSessionHandoff(file, "ses_fork", true)
    expect(await readForkedFrom(file, "ses_fork")).toEqual(["ses_first"])
    await writeSessionHandoff(file, "ses_fork")
    expect(await readForkedFrom(file, "ses_fork")).toEqual(["ses_first"])

    await writeSessionHandoff(file, "ses_second", true)
    expect(await readForkedFrom(file, "ses_second")).toEqual(["ses_fork", "ses_first"])
    expect(await readForkedFrom(file, "ses_fork")).toEqual([])

    await writeSessionHandoff(file, "ses_fork")
    expect(await readSessionHandoff(file)).toBe("ses_fork")
    expect(await readForkedFrom(file, "ses_fork")).toEqual([])
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})

test.each<[string, (file: string) => Promise<unknown>, ServedBefore]>([
  ["nothing where there is no handoff", async () => {}, { kind: "nothing" }],
  [
    "the session that this process served",
    (file) => writeSessionHandoff(file, "ses_a"),
    { id: "ses_a", kind: "session" },
  ],
  [
    "nothing where an earlier process with its id left a handoff",
    async (file) => {
      await writeSessionHandoff(file, "ses_a")
      await utimes(file, new Date(0), new Date(0))
    },
    { kind: "nothing" },
  ],
  [
    "that it cannot tell where the handoff names no session",
    (file) => writeSessionHandoff(file, ""),
    { kind: "unknown" },
  ],
  [
    "that it cannot tell where nothing says when the process started",
    async (file) => {
      await writeSessionHandoff(file, "ses_a")
      processReads.proc = dirname(file)
    },
    { kind: "unknown" },
  ],
])("a session that takes a handoff learns %s", async (_answer, leave, before) => {
  const { proc } = processReads
  const state = await mkdtemp(join(tmpdir(), "claude-envoy-handoff-"))
  try {
    const file = sessionHandoffFile(state, process.pid)
    await mkdir(dirname(file), { recursive: true })
    await leave(file)
    expect(await takeSessionHandoff(file, process.pid, "ses_b")).toEqual(before)
    expect(await readSessionHandoff(file)).toBe("ses_b")
  } finally {
    processReads.proc = proc
    await rm(state, { recursive: true, force: true })
  }
})

test("a handoff that cannot be written leaves no earlier session behind", async () => {
  const state = await mkdtemp(join(tmpdir(), "claude-envoy-handoff-"))
  try {
    const file = join(state, "s".repeat(240))
    await writeFile(file, "ses_a\n")
    await expect(takeSessionHandoff(file, process.pid, "ses_b")).rejects.toThrow("ENAMETOOLONG")
    expect(await readdir(state)).toEqual([])
  } finally {
    await rm(state, { recursive: true, force: true })
  }
})

test("writes a separate role record for each session, including dotted and slash IDs", async () => {
  const state = await mkdtemp(join(tmpdir(), "claude-envoy-role-paths-"))
  const records = [
    ["ses_a", "ses_a.json", "reviewer"],
    ["qa/override", "qa%2Foverride.json", "tester"],
    ["..", "...json", "planner"],
  ] as const
  try {
    for (const [session_id, , role] of records) {
      await writePersistedRole(roleStateFile(state, session_id), { session_id, role })
    }
    const directory = join(state, "roles")
    expect(await readdir(state)).toEqual(["roles"])
    expect((await readdir(directory)).sort()).toEqual(records.map(([, file]) => file).sort())
    for (const [session_id, file, role] of records) {
      expect(await readPersistedRole(join(directory, file))).toEqual({ session_id, role })
    }
  } finally {
    await rm(state, { recursive: true, force: true })
  }
})

test("a role record carries the process that wrote it, and one written before it still loads", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-role-record-"))
  try {
    const file = roleStateFile(stateDirectory, "ses_a")
    await writePersistedRole(file, {
      session_id: "ses_a",
      role: "reviewer",
      client_instance_id: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
    })

    expect(await readPersistedRole(file)).toEqual({
      session_id: "ses_a",
      role: "reviewer",
      client_instance_id: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
    })

    const older = roleStateFile(stateDirectory, "ses_b")
    await mkdir(dirname(older), { recursive: true })
    await writeFile(older, `${JSON.stringify({ session_id: "ses_b", role: "tester" })}\n`)

    const record = await readPersistedRole(older)
    expect(record).toEqual({ session_id: "ses_b", role: "tester" })
    expect(record?.client_instance_id).toBeUndefined()
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})

test("writes each session's title inside the title directory", async () => {
  const state = await mkdtemp(join(tmpdir(), "claude-envoy-title-paths-"))
  const titles = [
    ["ses_a", "ses_a.txt", "Ordinary session"],
    ["qa/override", "qa%2Foverride.txt", "QA override"],
    ["..", "...txt", "Dotted session"],
  ] as const
  try {
    for (const [id, , title] of titles) {
      await writeChosenTitle(sessionTitleFile(state, id), title)
    }
    const directory = join(state, "titles")
    expect(await readdir(state)).toEqual(["titles"])
    expect((await readdir(directory)).sort()).toEqual(titles.map(([, file]) => file).sort())
    for (const [, file, title] of titles) {
      expect(await readFile(join(directory, file), "utf8")).toBe(`${title}\n`)
    }
  } finally {
    await rm(state, { recursive: true, force: true })
  }
})

test("pruning removes handoff directories whose Claude process is gone and keeps live ones", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-prune-"))
  try {
    const live = sessionHandoffDirectory(stateDirectory, process.pid)
    const dead = sessionHandoffDirectory(stateDirectory, Bun.spawnSync(["true"]).pid)
    const junk = join(stateDirectory, "sessions", "not-a-pid")
    for (const directory of [live, dead, junk]) await mkdir(directory, { recursive: true })
    await writeFile(join(dead, "session-id"), "ses_dead")

    await pruneStaleSessionHandoffs(stateDirectory)

    expect((await readdir(join(stateDirectory, "sessions"))).sort()).toEqual(
      [String(process.pid), "not-a-pid"].sort(),
    )
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})

test("pruning drops title files older than the age, keeps fresh ones, and tolerates no directory", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-titles-"))
  try {
    await pruneStaleSessionTitles(stateDirectory)

    const fresh = sessionTitleFile(stateDirectory, "ses_fresh")
    const old = sessionTitleFile(stateDirectory, "ses_old")
    await writeChosenTitle(fresh, "review the listener")
    await writeChosenTitle(old, "last month")
    const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(old, past, past)

    await pruneStaleSessionTitles(stateDirectory)

    expect(await readdir(join(stateDirectory, "titles"))).toEqual(["ses_fresh.txt"])
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})

test("pruning drops role files older than the age, keeps fresh ones and the sweeper's own, and tolerates no directory", async () => {
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-roles-"))
  try {
    await pruneStaleSessionRoles(stateDirectory, "ses_running")

    const fresh = roleStateFile(stateDirectory, "ses_fresh")
    const old = roleStateFile(stateDirectory, "ses_old")
    const own = roleStateFile(stateDirectory, "ses_running")
    await writePersistedRole(fresh, { session_id: "ses_fresh", role: "implementer" })
    await writePersistedRole(old, { session_id: "ses_old", role: "reviewer" })
    await writePersistedRole(own, { session_id: "ses_running", role: "tester" })
    const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(old, past, past)
    await utimes(own, past, past)

    await pruneStaleSessionRoles(stateDirectory, "ses_running")

    expect((await readdir(join(stateDirectory, "roles"))).sort()).toEqual([
      "ses_fresh.json",
      "ses_running.json",
    ])
  } finally {
    await rm(stateDirectory, { recursive: true, force: true })
  }
})
