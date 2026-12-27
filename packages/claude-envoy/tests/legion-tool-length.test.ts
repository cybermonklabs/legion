import { expect, test } from "bun:test"
import { readFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { LEGION_ROLES } from "@legion/contracts"
import { ROLE_OPERATIONS } from "@legion/pi-shared/legion-role-ops"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import { legionToolDefinition } from "../src/legion-tool"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const ROLES = [...new Set([...Object.keys(ROLE_OPERATIONS), ...LEGION_ROLES])]
const CODEX_ROLE_SERVER = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
const CLAUDE_SETTINGS = "packages/daemon/internal/claudelaunch/settings.go"
const CODEX_SCHEMA_BYTES = 5_000
const CODEX_READ_BYTES = 40_000

const scratch = temporaryDirectories("legion-tool-length-")
const CodexTool = z.object({
  name: z.literal("legion"),
  description: z.string(),
  inputSchema: z.looseObject({}),
})

async function claudeDescriptionLimit(): Promise<number> {
  const file = resolve(import.meta.dir, "../../..", CLAUDE_SETTINGS)
  const source = await readFile(file, "utf8").catch((cause: unknown) => {
    throw new Error(
      `This check lost its source and measured nothing: it cannot read ${CLAUDE_SETTINGS}. ` +
        "Point it at the file that sets CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH, and list that file in " +
        "the reads_claude_envoy filegroup of its Bazel package.",
      { cause },
    )
  })
  const limit = /^\s*toolDescriptionLimit\s*=\s*"(\d+)"$/m.exec(source)?.[1]
  if (limit === undefined) {
    throw new Error(
      `This check lost its source and measured nothing: ${CLAUDE_SETTINGS} declares no toolDescriptionLimit. ` +
        "Read here the value the daemon now writes for CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH.",
    )
  }
  return Number(limit)
}

async function codexTool(role: string): Promise<z.output<typeof CodexTool>> {
  const home = scratch()
  const client = new Client({ name: "legion-tool-length", version: "0" })
  try {
    await client.connect(
      new StdioClientTransport({
        command: process.execPath,
        args: [CODEX_ROLE_SERVER],
        cwd: home,
        env: {
          ...NO_TRANSPILER_CACHE,
          HOME: home,
          CODEX_HOME: home,
          LEGION_BOOT_TOKEN_FILE: join(home, "boot-token"),
          LEGION_CODEX_CLAIM_FILE: join(home, "claim.json"),
          LEGION_CODEX_THREAD_FILE: join(home, "thread.json"),
          LEGION_DAEMON_URL: "http://daemon.invalid",
          LEGION_GENERATION: "1",
          LEGION_ISSUE: "LEGION-208",
          LEGION_ROLE: role,
        },
      }),
    )
    const { tools } = await client.listTools()
    return CodexTool.parse(tools[0])
  } finally {
    await client.close()
  }
}

function overLimit(subject: string, length: number, limit: number, remedy: string): string[] {
  if (length <= limit) return []
  const count = (value: number) => value.toLocaleString("en-US")
  return [
    `${subject}: ${count(length)}, over the limit of ${count(limit)} by ${count(length - limit)}. ${remedy}`,
  ]
}

for (const role of ROLES) {
  test(`Claude Code gives the ${role} its whole Legion tool`, async () => {
    const { description } = legionToolDefinition(role)
    expect(
      overLimit(
        `${role} on Claude Code, characters of the tool's description`,
        description.length,
        await claudeDescriptionLimit(),
        `Claude Code drops the rest. Shorten the text, or raise toolDescriptionLimit in ${CLAUDE_SETTINGS}.`,
      ),
    ).toEqual([])
  })

  test(`Codex gives the ${role} its whole Legion tool`, async () => {
    const { description, inputSchema } = await codexTool(role)
    const schemaBytes = Buffer.byteLength(JSON.stringify(inputSchema))
    expect([
      ...overLimit(
        `${role} on Codex, bytes of the tool's parameter schema`,
        schemaBytes,
        CODEX_SCHEMA_BYTES,
        "Codex drops the description of every parameter (DEFAULT_COMPACT_TOOL_SCHEMA_BYTES). Shorten the parameters' descriptions.",
      ),
      ...overLimit(
        `${role} on Codex, bytes of the tool's description and parameter schema`,
        Buffer.byteLength(description) + schemaBytes,
        CODEX_READ_BYTES,
        "One exec call prints 10,000 tokens of 4 bytes and drops the middle (DEFAULT_MAX_OUTPUT_TOKENS). Shorten the text.",
      ),
    ]).toEqual([])
  })
}
