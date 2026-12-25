import { afterAll, afterEach, beforeEach, expect, test } from "bun:test"
import { readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type RoleSkillRow as Role, roleSkills, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import {
  backgroundCommand,
  builtPlugin,
  closeWorkerRuns,
  ISSUE,
  type Request,
  type ResultDeliveryFault,
  removePluginBuilds,
  runWorker,
  userText,
  WORK,
} from "./legion-phase-hook-claude-fixture"

const claude = process.env["LEGION_TEST_CLAUDE"]
const skipped = claude === undefined && process.env["GITHUB_ACTIONS"] !== "true"

const ROW_TIMEOUT_MS = 180_000
afterAll(removePluginBuilds, 150_000)
afterEach(closeWorkerRuns, 150_000)
beforeEach(() => useRowGuard(ROW_TIMEOUT_MS))

function expectModelContinuation(request: Request | undefined): void {
  if (request === undefined) throw new Error("the native completion did not start a new turn")
  const text = userText(request)
  expect(text).toContain(WORK)
}

test.skipIf(skipped)(
  "the real binary reports Stop activity and prompts the same session after native completion",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      assignBeforeSeedCompletes: true,
      runs: 3,
      expectNotice: true,
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        [{ type: "text", text: "Still going." }],
      ],
    })

    expect(run.debug).toContain(
      `Read hooks.json for plugin legion (enabled=true): ${join(await builtPlugin(), "legion", "roles", "implementer", "legion", "hooks", "hooks.json")}`,
    )
    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
    ])

    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(run.hooks.length)
    const init = run.events.find((event) => event["subtype"] === "init")
    expect(init).toBeDefined()
    expect(init?.["mcp_servers"]).toEqual([
      { name: "legion", status: "connected", source: "dynamic" },
    ])
    expect(init?.["tools"]).toContain("mcp__legion__legion_phase_hook")

    expect(run.hooks.filter(({ event }) => event === "Stop").map(({ answer }) => answer)).toEqual([
      {},
      {},
      {},
    ])
    expect(run.stopHookActive).toEqual(["false", "false", "false"])
    expect(run.turns).toHaveLength(3)
    expectModelContinuation(run.turns[2])
    expect(run.published).toHaveLength(1)
    expect(JSON.parse(String(run.published[0]?.body["payload"]))).toMatchObject({
      lastMessage: "Still going.",
    })

    expect(run.hooks.filter(({ event }) => event === "PostToolUse")).toEqual([])
    expect(run.record).toEqual({})

    expect(run.daemonPaths).toContain("/legion/v1/claims/owed")
    expect(run.daemonPaths).not.toContain("/legion/v1/state")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "a live Claude worker notifies after the mod resends its dropped continuation result",
  async () => {
    useRowGuard(55_000)
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const resultFault: ResultDeliveryFault = {
      attempts: [],
      release: Promise.withResolvers<void>(),
      forwarded: false,
      acknowledged: false,
    }
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      assignBeforeSeedCompletes: true,
      runs: 3,
      expectNotice: true,
      resultFault,
      onResult(ended) {
        if (ended !== 3) return
        expect(resultFault.attempts.length).toBeGreaterThanOrEqual(1)
        expect(resultFault.forwarded).toBe(false)
        resultFault.release.resolve()
      },
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I started the repair." }],
        [{ type: "text", text: "The repair is still in progress." }],
      ],
    })
    expect(resultFault.attempts).toHaveLength(2)
    expect(resultFault.attempts[0]).toBe(resultFault.attempts[1])
    expect(resultFault.acknowledged).toBe(true)
    expect(run.turns).toHaveLength(3)
    expectModelContinuation(run.turns[2])
    expect(run.published).toHaveLength(1)
    expect(JSON.parse(String(run.published[0]?.body["payload"]))).toMatchObject({
      lastMessage: "The repair is still in progress.",
    })
  },
  60_000,
)

test.skipIf(skipped)(
  "PostToolUse fires for the model's own tool call and for no call the hook itself makes",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      runs: 3,
      expectNotice: true,
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        [{ type: "tool_use", name: "Bash", input: { command: "echo working" } }],
        [{ type: "text", text: "Done for now." }],
      ],
    })

    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "PostToolUse",
      "Stop",
    ])
    expect(
      run.hooks.filter(({ event }) => event === "PostToolUse").map(({ matcher }) => matcher),
    ).toEqual(["PostToolUse:Bash"])
    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(7)
    expect(run.record).toEqual({})
    expect(run.stopHookActive.slice(-2)).toEqual(["false", "false"])
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "a completed turn with a background task running defers the worker prompt until its result starts a turn",
  async () => {
    useRowGuard(60_000)
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const background = backgroundCommand()
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      runs: 4,
      expectNotice: true,
      onResult: (ended) => {
        if (ended === 2) background.finish()
      },
      replies: [
        [{ type: "text", text: "Seeded." }],
        [background.tool],
        [{ type: "text", text: "I started the build; I will be woken when it is done." }],
        [{ type: "text", text: "The build completed." }],
        [{ type: "text", text: "I will finish the report." }],
      ],
    })

    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "PostToolUse",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
    ])
    expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
    expect(run.hooks.every(({ answer }) => Object.keys(answer).length === 0)).toBe(true)
    expect(run.stopHookActive.slice(-3)).toEqual(["false", "false", "false"])
    expect(run.turns).toHaveLength(5)
    const notification = run.events.find(
      (event) => event["type"] === "system" && event["subtype"] === "task_notification",
    )
    const taskId = notification?.["task_id"]
    const output = notification?.["output_file"]
    if (typeof taskId !== "string" || typeof output !== "string") {
      throw new Error("the background completion did not name its task and output file")
    }
    expect(notification?.["status"]).toBe("completed")
    expect(userText(run.turns[3] as Request)).toContain(`<task-id>${taskId}</task-id>`)
    expect((await readFile(output, "utf8")).split("\n")[0]).toBe("background-done")
    expectModelContinuation(run.turns[4])
    expect(run.published).toHaveLength(1)
    expect(run.published[0]?.body).toMatchObject({
      topic: "notifications.role.legion-legion-legion-208-architect",
    })
    expect(JSON.parse(String(run.published[0]?.body["payload"]))).toMatchObject({
      lastMessage: "I will finish the report.",
    })
    expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(4)
    expect(run.record).toEqual({})
  },
  60_000,
)

const resultQueued = (events: readonly Record<string, unknown>[]): boolean =>
  events.some((event) => event["type"] === "system" && event["subtype"] === "task_notification")

for (const kind of ["a background subagent", "a backgrounded command"]) {
  test.skipIf(skipped)(
    `${kind} that finished inside its turn is reported as background work until its result starts the next turn`,
    async () => {
      if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
      const background = kind === "a backgrounded command" ? backgroundCommand() : undefined
      const run = await runWorker({
        binary: claude,
        prompts: ["Seed the session.", `Implement ${ISSUE}.`],
        runs: 4,
        expectNotice: true,
        replies: [
          [{ type: "text", text: "Seeded." }],
          [
            background?.tool ?? {
              type: "tool_use",
              name: "Agent",
              input: {
                subagent_type: "general-purpose",
                description: "Scratch check",
                prompt: "SUBAGENT-SCRATCH: run the scratch check.",
              },
            },
          ],
          [{ type: "text", text: "I will be woken when the task is done." }],
          [{ type: "text", text: "The task is done." }],
          [{ type: "text", text: "I will complete the step." }],
        ],
        holdReply: {
          reply: 2,
          until: resultQueued,
          ...(background === undefined ? {} : { onHold: background.finish }),
        },
        subagent: {
          marker: "SUBAGENT-SCRATCH",
          blocks: [{ type: "text", text: "The scratch check printed nothing." }],
        },
      })

      expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
      const activity = run.activity.slice(-3)
      expect(activity[0]?.kinds).toHaveLength(1)
      expect(activity.slice(1)).toEqual([
        { running: false, kinds: [] },
        { running: false, kinds: [] },
      ])
      expect(run.turns).toHaveLength(5)
      expect(userText(run.turns[3] as Request)).toContain("task-notification")
      expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(4)
      const stops = run.hooks.filter(({ event }) => event === "Stop").slice(-3)
      expect(stops.map(({ answer }) => answer)).toEqual([{}, {}, {}])
      expectModelContinuation(run.turns[4])
      expect(run.published).toHaveLength(1)
      expect(JSON.parse(String(run.published[0]?.body["payload"]))).toMatchObject({
        lastMessage: "I will complete the step.",
      })
    },
    180_000,
  )
}

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "each role loads its own generated plugins: the skills of its row under each source's own plugin name, and no question tool",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const prefixes = SKILL_SOURCES.map((source) => `${source}:`)
    const offered = async (role: Role) => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [[{ type: "text", text: "Seeded." }]],
      })
      const init = run.events.find((event) => event["subtype"] === "init")
      const first = run.turns[0]
      if (init === undefined || first === undefined) {
        throw new Error(`the ${role} run wrote no init event or sent no model request`)
      }
      const tools = Array.isArray(first.body["tools"]) ? first.body["tools"] : []
      const skills = (Array.isArray(init["skills"]) ? init["skills"] : []).map(String)
      const row = skills.filter((name) => prefixes.some((prefix) => name.startsWith(prefix)))
      return {
        row: row.sort(),
        others: skills.filter((name) => !row.includes(name)).sort(),
        initTools: (Array.isArray(init["tools"]) ? init["tools"] : []).map(String),
        requestTools: tools.map((tool: unknown) =>
          typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : "",
        ),
        request: JSON.stringify(first.body),
      }
    }

    const architect = await offered("architect")
    const tester = await offered("tester")
    const planner = await offered("planner")
    for (const [role, seen] of [
      ["architect", architect],
      ["tester", tester],
      ["planner", planner],
    ] as const) {
      const expected = SKILL_SOURCES.flatMap((source) =>
        roleSkills(role)[source].map((name) => `${source}:${name}`),
      )
      expect(seen.row, role).toEqual(expected.sort())
      expect(seen.others, role).not.toContain("claude-envoy:sdd")
      expect(seen.initTools, role).not.toContain("AskUserQuestion")
      expect(seen.requestTools, role).not.toContain("AskUserQuestion")
    }
    expect(architect.row).toContain("superpowers:writing-plans")
    expect(architect.request).toContain("superpowers:brainstorming")
    expect(tester.request).not.toContain("superpowers:brainstorming")
    expect(tester.others).toEqual(architect.others)
    expect(planner.others).toEqual(architect.others)
    expect(tester.others).toContain("claude-envoy:dispatch-first")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "a role loads a community skill by its package's plugin name, and a skill's script runs its sibling skill's script by its path",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const plugin = await builtPlugin()
    const own = join(plugin, "legion", "roles", "implementer", "superpowers", "skills")
    const taskStart = join(own, "executing-plans", "scripts", "task-start")
    let head = ""
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session."],
      prepare: async (workspace) => {
        const env = { PATH: process.env["PATH"] ?? "", HOME: workspace, GIT_CONFIG_NOSYSTEM: "1" }
        const git = (...args: string[]) => {
          const identity = ["-c", "user.name=t", "-c", "user.email=t@example.com"]
          const ran = Bun.spawnSync(["git", ...identity, ...args], { cwd: workspace, env })
          if (ran.exitCode !== 0) {
            throw new Error(
              `git ${args.join(" ")} exited ${ran.exitCode}: ${ran.stderr.toString()}`,
            )
          }
          return ran.stdout.toString().trim()
        }
        await writeFile(
          join(workspace, "plan.md"),
          "# Plan\n\n### Task 1: Say hello\n\nRun `true`.\n",
        )
        git("init", "-q")
        git("add", "plan.md")
        git("commit", "-q", "-m", "plan")
        head = git("rev-parse", "HEAD")
      },
      replies: [
        [
          {
            type: "tool_use",
            name: "Skill",
            input: { skill: "superpowers:test-driven-development" },
          },
        ],
        [{ type: "tool_use", name: "Skill", input: { skill: "superpowers:brainstorming" } }],
        [{ type: "tool_use", name: "Bash", input: { command: `${taskStart} plan.md 1` } }],
        [{ type: "text", text: "Ran the task brief." }],
      ],
    })

    expect(run.turns).toHaveLength(4)
    const [, loaded = "", refused = "", ran = ""] = run.turns.map(userText)
    expect(loaded).toContain(
      join("implementer", "superpowers", "skills", "test-driven-development"),
    )
    expect(refused).toContain('"is_error":true')
    expect(refused).not.toContain(join("superpowers", "skills", "brainstorming"))
    expect(ran).toContain("brief: ")
    expect(ran).toContain(`base: ${head}`)
    expect(ran).not.toContain("Permission denied")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "the tester's row loads ce-dogfood and the implementer's row refuses it",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const asks = async (role: Role): Promise<string> => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [
          [
            {
              type: "tool_use",
              name: "Skill",
              input: { skill: "compound-engineering:ce-dogfood" },
            },
          ],
          [{ type: "text", text: "Done with the skill." }],
        ],
      })
      expect(run.turns, role).toHaveLength(2)
      const [, answered = ""] = run.turns.map(userText)
      return answered
    }

    const tester = await asks("tester")
    expect(tester).toContain(join("tester", "compound-engineering", "skills", "ce-dogfood"))
    expect(tester).not.toContain('"is_error":true')
    const implementer = await asks("implementer")
    expect(implementer).toContain('"is_error":true')
    expect(implementer).not.toContain(join("compound-engineering", "skills", "ce-dogfood"))
  },
  ROW_TIMEOUT_MS,
)
