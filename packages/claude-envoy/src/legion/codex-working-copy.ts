import { execFile } from "node:child_process"
import { lstat } from "node:fs/promises"
import { isAbsolute, normalize } from "node:path"
import { promisify } from "node:util"
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { stepCopy } from "@legion/pi-shared/handoff-record"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { z } from "zod"

export const WORKING_COPY_PARAMETERS = {
  from: z.string().trim().min(1).optional(),
  base: z.string().trim().min(1).optional(),
  merged_head: z.string().trim().min(1).optional(),
}

const WorkingCopyInput = z
  .strictObject({ op: z.literal("prepare_working_copy"), ...WORKING_COPY_PARAMETERS })
  .refine(({ base, merged_head }) => (base === undefined) === (merged_head === undefined), {
    error: "base and merged_head must be sent together",
  })
  .refine(({ from, base }) => from === undefined || base === undefined, {
    error: "from cannot be used with base and merged_head",
  })

const runFile = promisify(execFile)

/** Prepare the branch assigned to the authenticated Codex parent claim. */
export async function prepareWorkingCopy(
  runtime: {
    readonly claim: ClaimCapability
    readonly daemon: LegionDaemonClient
    readonly env: NodeJS.ProcessEnv
    readonly signal: AbortSignal
  },
  input: unknown,
): Promise<{ workspace: string; instruction: string }> {
  const parsed = WorkingCopyInput.safeParse(input)
  if (!parsed.success) throw new Error(parsed.error.issues.map(({ message }) => message).join(". "))
  const { claim, daemon, env, signal } = runtime
  const legion = env["LEGION_CODEX_LEGION_BINARY"]
  const issueWorkspace = env["LEGION_WORKSPACE"]
  if (legion === undefined || !isAbsolute(legion)) {
    throw new Error("LEGION_CODEX_LEGION_BINARY must name the runtime’s absolute Legion executable")
  }
  if (issueWorkspace === undefined || !isAbsolute(issueWorkspace)) {
    throw new Error("LEGION_WORKSPACE must name the runtime’s absolute issue working copy")
  }

  const record = await daemon.record(claim.issue, {
    reader: claim,
    claim: claim.claimToken,
    signal,
  })
  const assigned = record?.tasks?.filter(
    (task) =>
      task.claim === claim.claimToken &&
      task.role === claim.role &&
      task.state === "running" &&
      task.wait === undefined,
  )
  const task = assigned?.[0]
  if (record?.key !== claim.issue || assigned?.length !== 1 || task?.branch === undefined) {
    throw new Error("The daemon must name one active implementer task with a branch for this claim")
  }
  const repository = env["LEGION_CODEX_REPOSITORY"]
  if (repository === undefined || repository === "") {
    throw new Error("The Codex runtime must name the repository for the assigned working copy")
  }
  const copy = stepCopy(env, { ...record, tasks: [task] }, claim.claimToken)
  const { from, base, merged_head: mergedHead } = parsed.data
  const args = ["working-copy", "--branch", copy.bookmark]
  if (from !== undefined) args.push("--from", from)
  if (base !== undefined && mergedHead !== undefined) {
    args.push("--base", base, "--merged-head", mergedHead)
  }
  const commandEnv = { ...env }
  commandEnv["LEGION_CODEX_WORKING_COPY_REPOSITORY"] = repository
  delete commandEnv["LEGION_CODEX_WORKING_COPY_VIEW"]
  delete commandEnv["LEGION_BOOT_TOKEN_FILE"]
  delete commandEnv["LEGION_CODEX_CLAIM_FILE"]
  const { stdout } = await runFile(legion, args, { cwd: issueWorkspace, env: commandEnv, signal })
  const workspace = stdout.trim()
  if (
    !isAbsolute(workspace) ||
    normalize(workspace) !== workspace ||
    workspace !== copy.workspace
  ) {
    throw new Error(
      "legion working-copy returned a different directory than the assigned working copy",
    )
  }
  if (!(await lstat(workspace)).isDirectory()) {
    throw new Error("legion working-copy did not return a directory for the assigned working copy")
  }
  return { workspace, instruction: "Use this directory as the working directory for this task." }
}
