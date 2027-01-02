import { expect, test } from "bun:test"
import { mkdir, symlink, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import {
  claudeProjectDirectory,
  claudeSessionId,
  findClaudeTranscript,
  waitForTranscript,
} from "../src/claude-session"

const temp = temporaryDirectories("claude-transcript-lookup-")
const SESSION = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"

test("prefers an explicit Envoy session ID for controlled channel QA", () => {
  expect(
    claudeSessionId({ ENVOY_SESSION_ID: "claude-qa", CLAUDE_CODE_SESSION_ID: "claude-native" }),
  ).toBe("claude-qa")
})

test("uses the project directory rather than the plugin working directory", () => {
  expect(claudeProjectDirectory({ CLAUDE_PROJECT_DIR: "/work/project" }, "/plugin/root")).toBe(
    "/work/project",
  )
})

// If this test fails because it is brittle, delete it.
test("rejects a missing session identity instead of inventing one", () => {
  expect(() => claudeSessionId({})).toThrow(
    "Envoy channel requires ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID; Claude Code did not provide a session identity",
  )
})

test("strict transcript lookup skips a projects child linked to a regular file", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const target = join(configDir, "not-a-project")
  await mkdir(projects)
  await writeFile(target, "")
  await symlink(target, join(projects, "linked-file"))
  expect(await findClaudeTranscript(configDir, "native-a", true)).toBeUndefined()

  const project = join(projects, "real-project")
  const native = join(project, "native-a.jsonl")
  await mkdir(project)
  await writeFile(native, "")
  expect(await findClaudeTranscript(configDir, "native-a", true)).toBe(native)
})

test("strict transcript lookup fails when projects itself is not a directory", async () => {
  const configDir = temp()
  await writeFile(join(configDir, "projects"), "")
  await expect(findClaudeTranscript(configDir, "native-a", true)).rejects.toMatchObject({
    code: "ENOTDIR",
  })
})

test("the transcript wait answers the file Claude Code wrote under any project, and stops when aborted", async () => {
  const configDir = temp()
  const aborted = new AbortController()
  const waiting = waitForTranscript(configDir, SESSION, aborted.signal, 5)
  aborted.abort()
  await expect(waiting).rejects.toThrow()
  const file = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  await mkdir(join(configDir, "projects", "-work"), { recursive: true })
  await writeFile(file, "{}\n")
  await mkdir(join(configDir, "projects", "-other"), { recursive: true })
  await expect(waitForTranscript(configDir, SESSION, new AbortController().signal)).resolves.toBe(
    file,
  )
})

test.each(["project folder", "transcript"] as const)(
  "the transcript wait follows a linked %s to the file Claude Code wrote",
  async (linked) => {
    const configDir = temp()
    const elsewhere = join(configDir, "elsewhere")
    const written = join(elsewhere, `${SESSION}.jsonl`)
    await mkdir(elsewhere, { recursive: true })
    await writeFile(written, "{}\n")
    const project = join(configDir, "projects", "-work")
    if (linked === "project folder") {
      await mkdir(join(configDir, "projects"), { recursive: true })
      await symlink(elsewhere, project)
    } else {
      await mkdir(project, { recursive: true })
      await symlink(written, join(project, `${SESSION}.jsonl`))
    }
    const stop = new AbortController()
    try {
      expect(
        await settled(
          `the wait for the transcript behind the linked ${linked}`,
          waitForTranscript(configDir, SESSION, stop.signal, 5),
        ),
      ).toBe(join(project, `${SESSION}.jsonl`))
    } finally {
      stop.abort()
    }
  },
)
