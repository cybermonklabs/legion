import { expect, test } from "bun:test"
import { readdirSync, statSync, writeFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import type { LegionStepRole } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import type { HandoffRecordFields } from "@legion/pi-shared/handoff-record"
import type {
  ClaimCapability,
  ControllerClaimCapability,
} from "@legion/pi-shared/legion-phase-ops"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { withImageManifest } from "@legion/pi-shared/test/image-manifest"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { z } from "zod"
import pkg, { name, version } from "../package.json" with { type: "json" }
import { mcpResult } from "../src/envoy-channel-server"
import { answerLegionTool, executeLegionTool, legionToolDefinition } from "../src/legion-tool"
import { UPDATE_ANSWERED_MARKER, updateAnsweredMarked } from "../src/update-answered-marker"

const SESSION_OF_THE_PANE = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

async function daemonFixture(name: string): Promise<unknown> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

const DEFECT_RECORDED = { defect: "41", state: "recorded", nextChange: 4 }

const REVIEW_POSTED = { reviewId: 3021984, head: "b".repeat(40) }

interface Request {
  readonly method: string
  readonly path: string
  readonly body: unknown
}

async function daemon(
  options: { readonly daemonContract?: number; readonly state?: unknown } = {},
): Promise<{
  readonly client: LegionDaemonClient
  readonly requests: Request[]
  readonly stateReaders: readonly (string | null)[]
}> {
  const state = (options.state ?? (await daemonFixture("state.json"))) as {
    issues: Record<string, unknown>
  }
  const answers: Record<string, unknown> = {
    "/legion/v1/state": state,
    "/legion/v1/grants": await daemonFixture("grant.json"),
    "/legion/v1/handoff/complete": await daemonFixture("handoff-complete.json"),
    "/legion/v1/phase/backward": {},
    "/legion/v1/defects/report": DEFECT_RECORDED,
    "/legion/v1/reviews/submit": REVIEW_POSTED,
    "/legion/v1/plans/register": await daemonFixture("plan-register.json"),
    "/legion/v1/signoff": await daemonFixture("signoff.json"),
    "/legion/v1/issues/status": await daemonFixture("issue-status.json"),
  }
  const requests: Request[] = []
  const stateReaders: (string | null)[] = []
  const stub = (async (input, init) => {
    const path = new URL(input.toString()).pathname
    requests.push({
      method: init?.method ?? "GET",
      path,
      body: init?.body == null ? undefined : JSON.parse(String(init.body)),
    })
    if (path === "/legion/v1/state") {
      stateReaders.push(new Headers(init?.headers).get("Legion-Claim"))
    }
    if (path === "/healthz") {
      return new Response(JSON.stringify({ status: "ok", project: "legion" }), {
        headers: {
          "Content-Type": "application/json",
          ...(options.daemonContract === undefined
            ? {}
            : { "Legion-Daemon-Contract": String(options.daemonContract) }),
        },
      })
    }
    if (path === "/legion/v1/claims/ready-for-update") return new Response(null, { status: 204 })
    const named = /^\/legion\/v1\/issues\/([^/]+)\/record$/.exec(path)
    if (named !== null) {
      const held = state.issues[decodeURIComponent(named[1] ?? "")]
      return held === undefined
        ? Response.json(
            { code: "RECORD_NOT_FOUND", error: `The daemon has no record for ${named[1]}` },
            { status: 404 },
          )
        : Response.json(held)
    }
    return Response.json(answers[path])
  }) as typeof fetch
  return {
    client: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch: stub,
    }),
    requests,
    stateReaders,
  }
}

const implementer: ClaimCapability = {
  sessionID: "ses_implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "U2VjcmV0",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 1,
}

const paneEnv = {
  LEGION_ISSUE: implementer.issue,
  LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
  LEGION_REVIEW_HEAD: "b".repeat(40),
}

const noBranchHead = async (): Promise<never> => {
  throw new Error("no branch-head lookup expected")
}

const noReport = async (): Promise<never> => {
  throw new Error("no handoff report lookup expected")
}

const noDispatch = async (): Promise<never> => {
  throw new Error("no Dispatch read expected")
}

const grantRequest = {
  method: "POST",
  path: "/legion/v1/grants",
  body: {
    sessionId: "ses_implementer",
    secret: "U2VjcmV0",
    tree: "LEGION-208",
    issue: "LEGION-208",
  },
}

const scratch = temporaryDirectories("claude-envoy-legion-tool-")

test("answerLegionTool tells the host an update answered, after marking it in the session's state directory, and nothing of a completion or a look", async () => {
  const { client } = await daemon({ state: stateAtPhase("testing") })
  const stateDirectory = join(scratch(), "sessions", SESSION_OF_THE_PANE)
  const calls: string[] = []
  const warned: string[] = []
  const runtime = {
    daemon: client,
    claim: () => implementer,
    env: paneEnv,
    handoffReport: async () => ({ commit: "c0ffee" }),
    branchHead: async () => "",
    dispatch: noDispatch,
  }
  const hook = {
    updateAnswered: () => {
      calls.push(updateAnsweredMarked(stateDirectory) ? "update after the mark" : "update")
    },
    sessionStateDirectory: () => stateDirectory,
    warn: (line: string) => {
      warned.push(line)
    },
  }
  await answerLegionTool(
    runtime,
    {
      op: "handoff_complete",
      summary: "looked",
      verdict: "pass",
      check_opened_at: "2026-10-19T06:00:00.123456Z",
      look_id: "AW4FVNJMOMMYLHJQ7XVPHX5RIA",
    },
    hook,
  )
  await answerLegionTool(
    runtime,
    { op: "handoff_complete", summary: "tested", verdict: "pass" },
    hook,
  )
  expect(calls).toEqual([])
  expect(updateAnsweredMarked(stateDirectory)).toBe(false)
  await answerLegionTool(runtime, { op: "ready_for_update", round: "update-1" }, hook)
  expect(calls).toEqual(["update after the mark"])
  expect(readdirSync(stateDirectory)).toEqual([UPDATE_ANSWERED_MARKER])
  expect(statSync(stateDirectory).mode & 0o777).toBe(0o700)
  expect(warned).toEqual([])
})

test("a refused ready_for_update marks nothing and tells the host nothing", async () => {
  const { client, requests } = await daemon({ state: stateAtPhase("testing") })
  const stateDirectory = join(scratch(), "sessions", SESSION_OF_THE_PANE)
  const calls: string[] = []
  const hook = {
    updateAnswered: () => {
      calls.push("update")
    },
    sessionStateDirectory: () => stateDirectory,
    warn: (line: string) => {
      calls.push(line)
    },
  }
  const runtime = {
    daemon: client,
    claim: () => implementer,
    handoffReport: async () => ({ commit: "c0ffee" }),
    branchHead: async () => "",
    dispatch: noDispatch,
  }
  await expect(
    answerLegionTool(
      { ...runtime, claim: () => undefined },
      { op: "ready_for_update", round: "update-1" },
      hook,
    ),
  ).rejects.toThrow("this session has no Legion claim yet")
  await expect(
    answerLegionTool(runtime, { op: "ready_for_update", round: "update-1", summary: "x" }, hook),
  ).rejects.toThrow('ready_for_update does not accept field "summary"')
  expect(requests).toEqual([])
  expect(calls).toEqual([])
  expect(updateAnsweredMarked(stateDirectory)).toBe(false)
})

// If this test fails because it is brittle, delete it.
test("a marker that cannot be written is reported, and the answer and the host's hook still go", async () => {
  const { client } = await daemon({ state: stateAtPhase("testing") })
  const blocked = join(scratch(), "a-file")
  writeFileSync(blocked, "")
  const calls: string[] = []
  const warned: string[] = []
  const answer = await answerLegionTool(
    {
      daemon: client,
      claim: () => implementer,
      handoffReport: async () => ({ commit: "c0ffee" }),
      branchHead: async () => "",
      dispatch: noDispatch,
    },
    { op: "ready_for_update", round: "update-1" },
    {
      updateAnswered: () => {
        calls.push("update")
      },
      sessionStateDirectory: () => join(blocked, "sessions", SESSION_OF_THE_PANE),
      warn: (line) => {
        warned.push(line)
      },
    },
  )
  expect(answer).toBeDefined()
  expect(calls).toEqual(["update"])
  expect(warned).toHaveLength(1)
  expect(warned[0]).toStartWith(
    "legion: could not mark ready_for_update answered for the turn-end stale-ask check — ",
  )
})

const DEFECT_REPORT = {
  op: "report_defect",
  issue: "LEGION-208",
  defect: "The merged widget drops its last row: `bun test widget` fails on row 12.",
  head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
}

test("report_defect does not close the phase", async () => {
  const { client, requests } = await daemon()
  const calls: string[] = []
  const hook = {
    phaseClosed: () => {
      calls.push("closed")
    },
    updateAnswered: () => {
      calls.push("update")
    },
    sessionStateDirectory: (): string => {
      throw new Error("a defect report marks no update answered")
    },
    warn: (line: string) => {
      calls.push(line)
    },
  }
  const posted = {
    method: "POST",
    path: "/legion/v1/defects/report",
    body: {
      grantId: "grant-for-one-command",
      issue: "LEGION-208",
      defect: DEFECT_REPORT.defect,
      head: DEFECT_REPORT.head,
    },
  }
  for (const role of ["implementer", "merger"] as const) {
    const runtime = {
      daemon: client,
      claim: () => ({ ...implementer, role }),
      handoffReport: async (): Promise<never> => {
        throw new Error("a defect report reads no handoff")
      },
      branchHead: noBranchHead,
      dispatch: noDispatch,
    }
    await expect(answerLegionTool(runtime, DEFECT_REPORT, hook)).resolves.toEqual(DEFECT_RECORDED)
  }
  expect(calls).toEqual([])
  expect(requests).toEqual([grantRequest, posted, grantRequest, posted])
})

test("a named look of a running issue reaches the daemon through executeLegionTool, with its look id", async () => {
  const { client, requests } = await daemon({ state: stateAtPhase("implementing") })
  const runtime = {
    daemon: client,
    claim: () => ({ ...implementer, role: "tester" as const }),
    handoffReport: async (): Promise<never> => {
      throw new Error("look reads no handoff")
    },
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  await expect(
    executeLegionTool(runtime, {
      op: "handoff_complete",
      summary: "checking",
      verdict: "pending",
      wake_at: "2026-10-19T09:00:00Z",
      check_opened_at: "2026-10-19T06:00:00.123456Z",
      look_id: "AW4FVNJMOMMYLHJQ7XVPHX5RIA",
    }),
  ).resolves.toEqual({})
  expect(requests.map(({ path }) => path)).toEqual([
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ])
  expect(requests.at(-1)?.body).toEqual({
    grantId: "grant-for-one-command",
    summary: "checking",
    verdict: "pending",
    checkOpenedAt: "2026-10-19T06:00:00.123456Z",
    lookId: "AW4FVNJMOMMYLHJQ7XVPHX5RIA",
    wakeAt: "2026-10-19T09:00:00Z",
  })
})

test("handoff_complete sends the report it is given and the commit the pane finds for it, then mints its grant and posts them", async () => {
  const { client, requests } = await daemon()
  const lookups: string[] = []
  const report = JSON.stringify({ head: "a".repeat(40), note: "Run `bun test` in the pod." })
  const answer = await executeLegionTool(
    {
      daemon: client,
      claim: () => implementer,
      env: paneEnv,
      handoffReport: async (
        issue: HandoffRecordFields,
        role: LegionStepRole,
        given: string | undefined,
      ) => {
        lookups.push(`${issue.phase} ${role}`)
        return { commit: "a".repeat(40), ...(given === undefined ? {} : { report: given }) }
      },
      branchHead: noBranchHead,
      dispatch: noDispatch,
    },
    { op: "handoff_complete", summary: "Implemented it.", verdict: "pass", report },
  )
  expect(lookups).toEqual(["implementing implementer"])
  expect(answer).toEqual(await daemonFixture("handoff-complete.json"))
  expect(requests).toEqual([
    { method: "GET", path: "/legion/v1/issues/LEGION-208/record", body: undefined },
    grantRequest,
    {
      method: "POST",
      path: "/legion/v1/handoff/complete",
      body: {
        grantId: "grant-for-one-command",
        summary: "Implemented it.",
        verdict: "pass",
        commit: "a".repeat(40),
        report,
      },
    },
  ])
})

test("submit_review posts the review, its inline comments and the pull request it names, and answers the review's id and head", async () => {
  const { client, requests } = await daemon()
  const reviewer = { ...implementer, role: "reviewer" as const }
  const comments = [{ path: "src/a.ts", line: 3, side: "RIGHT", body: "This branch never runs." }]
  const answer = await executeLegionTool(
    {
      daemon: client,
      claim: () => reviewer,
      env: paneEnv,
      handoffReport: noReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
    },
    {
      op: "submit_review",
      event: "request_changes",
      body: "The test misses the empty case.",
      comments,
      pull_request: { repo: "acme/widgets", number: 1247 },
      head: "a".repeat(40),
    },
  )
  expect(answer).toEqual(REVIEW_POSTED)
  expect(requests.map(({ path }) => path)).toEqual([
    "/legion/v1/grants",
    "/legion/v1/reviews/submit",
  ])
  expect(requests.at(-1)?.body).toEqual({
    grantId: "grant-for-one-command",
    event: "request_changes",
    head: "a".repeat(40),
    body: "The test misses the empty case.",
    comments,
    pullRequest: { repo: "acme/widgets", number: 1247 },
  })
})

test("ready_for_update reads the running step's directory and branch from the daemon fixture", async () => {
  const fixture = (await daemonFixture("task-dirs.json")) as {
    cases: { name: string; workspace: string; branch: string; dir?: string }[]
  }
  const row = fixture.cases.find((row) => row.name === "a slug's second give")
  if (row?.dir === undefined)
    throw new Error("the task-dirs fixture has no directory for a second give")
  const claim = {
    ...implementer,
    issue: "WIDGETS-42",
    tree: "WIDGETS-42",
    claimToken: "legion-widgets-widgets-42-implementer-2",
  }
  const state = {
    issues: {
      [claim.issue]: {
        phase: "planning",
        tasks: [
          {
            agent: "implementer-2",
            claim: claim.claimToken,
            state: "running",
            wait: "join",
            phase: "implementing",
            branch: "legion/WIDGETS-42.a",
          },
          {
            agent: "implementer-2",
            claim: claim.claimToken,
            state: "running",
            phase: "implementing",
            branch: row.branch,
          },
        ],
      },
    },
  }
  const { client, requests } = await daemon({ state })
  const head = "c".repeat(40)
  const copies: unknown[] = []
  await expect(
    executeLegionTool(
      {
        daemon: client,
        claim: () => claim,
        env: { LEGION_ISSUE: claim.issue, LEGION_WORKSPACE: row.workspace },
        handoffReport: async () => {
          throw new Error("no handoff expected")
        },
        branchHead: async (step) => {
          copies.push(step)
          return head
        },
        dispatch: noDispatch,
      },
      { op: "ready_for_update", round: "plugin:45" },
    ),
  ).resolves.toEqual({})
  expect(copies).toEqual([{ workspace: row.dir, bookmark: row.branch, phase: "implementing" }])
  expect(requests.at(-1)).toMatchObject({
    path: "/legion/v1/claims/ready-for-update",
    body: { claimToken: claim.claimToken, round: "plugin:45", head },
  })
})

test("the retro's handoff_complete sends its rating of the plan as planRating and planReason", async () => {
  const { client, requests } = await daemon({ state: stateAtPhase("retro") })
  const lookups: string[] = []
  const standing = "c".repeat(40)
  const reason = "The reviewer's second round found what the plan had left out."
  await executeLegionTool(
    {
      daemon: client,
      claim: () => implementer,
      env: paneEnv,
      handoffReport: async (issue: HandoffRecordFields, role: LegionStepRole) => {
        lookups.push(`${issue.phase} ${role}`)
        return { commit: standing }
      },
      branchHead: noBranchHead,
      dispatch: noDispatch,
    },
    { op: "handoff_complete", summary: "Retro done.", plan_rating: 3, plan_reason: reason },
  )
  expect(lookups).toEqual(["retro implementer"])
  expect(requests.at(-1)).toEqual({
    method: "POST",
    path: "/legion/v1/handoff/complete",
    body: {
      grantId: "grant-for-one-command",
      summary: "Retro done.",
      verdict: "",
      commit: standing,
      planRating: 3,
      planReason: reason,
    },
  })
})

test("a tester's fail sends return_to as returnTo", async () => {
  const { client, requests } = await daemon({ state: stateAtPhase("testing") })
  const tested = "d".repeat(40)
  await executeLegionTool(
    {
      daemon: client,
      claim: () => ({ ...implementer, role: "tester" }),
      env: paneEnv,
      handoffReport: async () => ({ commit: tested }),
      branchHead: noBranchHead,
      dispatch: noDispatch,
    },
    { op: "handoff_complete", summary: "Red.", verdict: "fail", return_to: 1 },
  )
  expect(requests.at(-1)).toEqual({
    method: "POST",
    path: "/legion/v1/handoff/complete",
    body: {
      grantId: "grant-for-one-command",
      summary: "Red.",
      verdict: "fail",
      commit: tested,
      returnTo: 1,
    },
  })
})

test("a handoff report the pane refuses posts nothing and mints nothing", async () => {
  const { client, requests } = await daemon()
  await expect(
    executeLegionTool(
      {
        daemon: client,
        claim: () => implementer,
        env: paneEnv,
        handoffReport: async () => {
          throw new Error(
            "your implement report names no head: complete again with the report's `head` set to the commit you pushed as `@-`, its whole id of 40 lowercase hex characters, or 64 for a SHA-256 repository",
          )
        },
        branchHead: noBranchHead,
        dispatch: noDispatch,
      },
      { op: "handoff_complete", summary: "Done.", report: "{}" },
    ),
  ).rejects.toThrow("your implement report names no head")
  expect(requests.map(({ path }) => path)).toEqual(["/legion/v1/issues/LEGION-208/record"])
})

test("the MCP request's cancellation ends a handoff_complete waiting out a daemon restart", async () => {
  const requests: string[] = []
  const cancelled = new AbortController()
  const refusing = (async (input): Promise<Response> => {
    requests.push(new URL(input.toString()).pathname)
    cancelled.abort()
    throw Object.assign(
      new TypeError("Unable to connect. Is the computer able to access the url?"),
      {
        code: "ConnectionRefused",
      },
    )
  }) as typeof fetch
  await expect(
    executeLegionTool(
      {
        daemon: createLegionDaemonClient("http://daemon.test", {
          pluginContract: PLUGIN_CONTRACT,
          fetch: refusing,
        }),
        claim: () => implementer,
        handoffReport: async () => ({ commit: "a".repeat(40) }),
        branchHead: noBranchHead,
        dispatch: noDispatch,
      },
      { op: "handoff_complete", summary: "Done." },
      cancelled.signal,
    ),
  ).rejects.toThrow(
    "handoff_complete: the Legion daemon was unreachable (Unable to connect. Is the computer able to access the url?) and the call was aborted; call it again once the daemon is back",
  )
  expect(requests).toEqual(["/legion/v1/issues/LEGION-208/record"])
})

// If this test fails because it is brittle, delete it.
test("read_record answers the issue's record, and request_backward_move posts with its grant", async () => {
  const { client, requests } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => implementer,
    handoffReport: async (): Promise<never> => {
      throw new Error("no handoff report expected")
    },
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
  await expect(
    executeLegionTool(runtime, { op: "read_record", issue: "LEGION-208" }),
  ).resolves.toEqual({
    record: state.issues["LEGION-208"],
  })
  await expect(
    executeLegionTool(runtime, { op: "read_record", issue: "LEGION-999" }),
  ).rejects.toThrow("The daemon has no record for LEGION-999")
  await expect(
    executeLegionTool(runtime, {
      op: "request_backward_move",
      to: "planning",
      reason: "The plan misses X.",
    }),
  ).resolves.toEqual({})
  expect(requests.slice(2)).toEqual([
    grantRequest,
    {
      method: "POST",
      path: "/legion/v1/phase/backward",
      body: { grantId: "grant-for-one-command", to: "planning", reason: "The plan misses X." },
    },
  ])
})

test("request_backward_move sends task when given, sends none when omitted, and refuses blank", async () => {
  const { client, requests } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => implementer,
    handoffReport: async (): Promise<never> => {
      throw new Error("no handoff report expected")
    },
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  await expect(
    executeLegionTool(runtime, {
      op: "request_backward_move",
      to: "planning",
      reason: "Task a's plan misses X.",
      task: "a",
    }),
  ).resolves.toEqual({})
  expect(requests.at(-1)).toEqual({
    method: "POST",
    path: "/legion/v1/phase/backward",
    body: {
      grantId: "grant-for-one-command",
      to: "planning",
      reason: "Task a's plan misses X.",
      task: "a",
    },
  })
  await expect(
    executeLegionTool(runtime, {
      op: "request_backward_move",
      to: "planning",
      reason: "No task named.",
    }),
  ).resolves.toEqual({})
  expect(requests.at(-1)?.body).not.toHaveProperty("task")
  const before = requests.length
  await expect(
    executeLegionTool(runtime, {
      op: "request_backward_move",
      to: "planning",
      reason: "r",
      task: " ",
    }),
  ).rejects.toThrow(
    "request_backward_move's task must be the non-blank id of a task of the issue's plan",
  )
  expect(requests).toHaveLength(before)
})

// If this test fails because it is brittle, delete it.
test("refuses before the claim registered, an operation a phase worker has not, and a field its operation does not take", async () => {
  const { client, requests } = await daemon()
  const handoffReport = async () => ({ commit: "c" })
  await expect(
    executeLegionTool(
      {
        daemon: client,
        claim: () => undefined,
        handoffReport,
        branchHead: noBranchHead,
        dispatch: noDispatch,
      },
      { op: "read_record", issue: "LEGION-208" },
    ),
  ).rejects.toThrow("this session has no Legion claim yet")
  const runtime = {
    daemon: client,
    claim: () => implementer,
    handoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  await expect(
    executeLegionTool(runtime, { op: "set_status", issue: "LEGION-208" }),
  ).rejects.toThrow()
  await expect(
    executeLegionTool(runtime, { op: "read_record", issue: "LEGION-208", summary: "x" }),
  ).rejects.toThrow('read_record does not accept field "summary"')
  await expect(executeLegionTool(runtime, { op: "handoff_complete" })).rejects.toThrow(
    "handoff_complete requires summary",
  )
  await expect(
    executeLegionTool(runtime, { ...DEFECT_REPORT, head: DEFECT_REPORT.head.slice(0, 12) }),
  ).rejects.toThrow("report_defect's head is the whole commit id")
  expect(requests).toEqual([])
})

const LEGION_TOOL_LOADED_UNDER_THE_IMAGE_MOCK = "../src/legion-tool?read_build"
test("read_build answers the package and version this process loaded, both contract numbers, and reads no project state", async () => {
  const atImagePath = {
    name,
    version: "0.0.0-image",
    legion: { daemonApiVersion: PLUGIN_CONTRACT - 1 },
  }
  await withImageManifest("/opt/legion/claude-envoy/package.json", atImagePath, async () => {
    const { executeLegionTool: executeFreshLegionTool } = (await import(
      LEGION_TOOL_LOADED_UNDER_THE_IMAGE_MOCK
    )) as { readonly executeLegionTool: typeof executeLegionTool }
    const { client, requests } = await daemon({ daemonContract: PLUGIN_CONTRACT + 1 })
    const runtime = {
      daemon: client,
      claim: () => implementer,
      handoffReport: async (): Promise<never> => {
        throw new Error("no handoff report expected")
      },
      branchHead: noBranchHead,
      dispatch: noDispatch,
    }

    await expect(executeFreshLegionTool(runtime, { op: "read_build" })).resolves.toEqual({
      plugin: name,
      version,
      pluginContract: PLUGIN_CONTRACT,
      daemonContract: PLUGIN_CONTRACT + 1,
      daemonContractNote: null,
    })
    expect(requests.map(({ path }) => path)).toEqual(["/healthz"])
  })
})

test("read_build says so where the daemon states no contract, and takes no field", async () => {
  const { client, requests } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => implementer,
    handoffReport: async (): Promise<never> => {
      throw new Error("no handoff report expected")
    },
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }

  await expect(executeLegionTool(runtime, { op: "read_build" })).resolves.toMatchObject({
    pluginContract: PLUGIN_CONTRACT,
    daemonContract: null,
    daemonContractNote: "the daemon stated no contract",
  })
  await expect(
    executeLegionTool(runtime, { op: "read_build", issue: "LEGION-208" }),
  ).rejects.toThrow('read_build does not accept field "issue"')
  expect(requests.map(({ path }) => path)).toEqual(["/healthz"])
})

const OfferedOperations = z.object({
  properties: z.object({ op: z.object({ enum: z.array(z.string()) }) }),
})

function offered(role: string): readonly string[] {
  return OfferedOperations.parse(legionToolDefinition(role).inputSchema).properties.op.enum
}

test("an architect is offered the operations on its tree, and registers a plan and signs off on its own claim", async () => {
  const operations = offered("architect")
  expect(operations).toContain("register_plan")
  expect(operations).toContain("sign_off")
  expect(operations).not.toContain("set_status")

  const { client, requests } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => ({ ...implementer, role: "architect" }),
    handoffReport: noReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  const artifactId = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11"
  await expect(
    executeLegionTool(runtime, {
      op: "register_plan",
      issue: "LEGION-209",
      artifactId,
      version: 4,
    }),
  ).resolves.toEqual(await daemonFixture("plan-register.json"))
  await expect(
    executeLegionTool(runtime, { op: "sign_off", issue: "LEGION-209", task: "a" }),
  ).resolves.toEqual({})
  expect(requests).toEqual([
    grantRequest,
    {
      method: "POST",
      path: "/legion/v1/plans/register",
      body: { grantId: "grant-for-one-command", issue: "LEGION-209", artifactId, version: 4 },
    },
    grantRequest,
    {
      method: "POST",
      path: "/legion/v1/signoff",
      body: { grantId: "grant-for-one-command", issue: "LEGION-209", task: "a" },
    },
  ])
})

test("a controller is offered the project's operations, and its claim of no issue reads the state and sets a status", async () => {
  const operations = offered("controller")
  expect(operations).toContain("read_state")
  expect(operations).toContain("set_status")
  expect(operations).not.toContain("sign_off")
  expect(operations).not.toContain("handoff_complete")

  const controller: ControllerClaimCapability = {
    sessionID: "ses_controller",
    role: "controller",
    secret: fixtureSecret("ctl"),
    claimToken: "legion-legion-controller",
    generation: 2,
  }
  const { client, requests, stateReaders } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => controller,
    handoffReport: noReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  const summary = await executeLegionTool(runtime, { op: "read_state" })
  expect(mcpResult(summary).content[0]?.text).toContain("\nLEGION-208 ")
  expect(stateReaders).toEqual([controller.claimToken])
  await expect(
    executeLegionTool(runtime, {
      op: "set_status",
      issue: "LEGION-208",
      status: "backlog",
      sequence: 41,
    }),
  ).resolves.toEqual({})
  await expect(
    executeLegionTool(runtime, { op: "handoff_complete", summary: "Done." }),
  ).rejects.toThrow("handoff_complete is not available to a controller session")
  expect(requests.slice(1)).toEqual([
    {
      method: "POST",
      path: "/legion/v1/grants",
      body: { sessionId: controller.sessionID, secret: controller.secret },
    },
    {
      method: "POST",
      path: "/legion/v1/issues/status",
      body: {
        grantId: "grant-for-one-command",
        issue: "LEGION-208",
        status: "backlog",
        expectedSequence: 41,
      },
    },
  ])
})

test("every phase worker, a role of the deployment's own too, is offered the same operations and refused the architect's and the controller's", async () => {
  const operations = offered("implementer")
  for (const role of ["planner", "tester", "reviewer", "merger", "checker"]) {
    expect(offered(role), role).toEqual(operations)
  }
  const { client, requests } = await daemon()
  const runtime = {
    daemon: client,
    claim: () => ({ ...implementer, role: "checker" }),
    handoffReport: noReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
  }
  for (const op of ["sign_off", "register_plan", "read_state", "set_status"]) {
    expect(operations).not.toContain(op)
    await expect(executeLegionTool(runtime, { op, issue: "LEGION-208" })).rejects.toThrow(
      `${op} is not available to a phase-worker session`,
    )
  }
  expect(requests).toEqual([])
})
