import { existsSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { createInterface } from "node:readline"

/**
 * The first lines of a stand-in `codex`. Its app server answers for the queues that its own `codex queue`
 * calls fill: `calls` has a directory for each, with its arguments in `args`.
 */
export const queueAppServer = (calls: string): string =>
  `if [ "$1" = app-server ]; then
  [ ! -e '${calls}.broken' ] || exit 1
  exec '${process.execPath}' '${import.meta.path}' '${calls}'
fi`

export interface QueuedCall {
  readonly id: string
  readonly thread: string
  readonly text: string
}

/** The inputs that Codex stored and that no turn or caller has taken, oldest first. */
export function queuedCalls(calls: string): readonly QueuedCall[] {
  return readdirSync(calls)
    .map((id) => ({ id, call: join(calls, id) }))
    .filter(({ call }) => {
      const answersLater = existsSync(join(call, "pid"))
      const exit = join(call, "exit")
      const isStored = !answersLater || (existsSync(exit) && readFileSync(exit, "utf8") === "0")
      return isStored && existsSync(join(call, "args")) && !existsSync(join(call, "taken"))
    })
    .map(({ id, call }) => {
      const args = join(call, "args")
      const words = readFileSync(args, "utf8").split("\0")
      return {
        id,
        at: statSync(args).mtimeMs,
        thread: words[words.indexOf("--thread") + 1] ?? "",
        text: words.find((word) => word.startsWith("--message="))?.slice("--message=".length) ?? "",
      }
    })
    .sort((left, right) => left.at - right.at)
}

export function takeCall(calls: string, id: string): void {
  writeFileSync(join(calls, id, "taken"), "")
}

/** The file that holds each reading of a queue while it is there, and the one that says that a reading waits. */
export const holdFiles = (calls: string) => ({ hold: `${calls}.hold`, held: `${calls}.held` })

async function serve(calls: string): Promise<void> {
  const { hold, held } = holdFiles(calls)
  let isExperimental = false
  for await (const line of createInterface({ input: process.stdin })) {
    const { id, method, params } = JSON.parse(line) as {
      readonly id?: number
      readonly method: string
      readonly params?: {
        readonly threadId: string
        readonly queuedSubmissionId?: string
        readonly capabilities?: { readonly experimentalApi?: boolean }
      }
    }
    if (id === undefined) continue
    if (method === "initialize") isExperimental = params?.capabilities?.experimentalApi === true
    else if (!isExperimental) {
      const error = { code: -32600, message: `${method} requires experimentalApi capability` }
      process.stdout.write(`${JSON.stringify({ id, error })}\n`)
      continue
    }
    let result = {}
    if (method === "thread/queue/list") {
      if (existsSync(hold)) {
        writeFileSync(held, "")
        while (existsSync(hold)) await Bun.sleep(10)
      }
      const data = queuedCalls(calls)
        .filter(({ thread }) => thread === params?.threadId)
        .map((queued) => ({
          id: queued.id,
          clientUserMessageId: queued.id,
          input: [{ type: "text", text: queued.text, text_elements: [] }],
          responsesapiClientMetadata: null,
        }))
      result = { data, nextCursor: null }
    } else if (method === "thread/queue/delete") {
      const wanted = params?.queuedSubmissionId ?? ""
      const deleted = queuedCalls(calls).some((queued) => queued.id === wanted)
      if (deleted) takeCall(calls, wanted)
      result = { deleted }
    }
    process.stdout.write(`${JSON.stringify({ id, result })}\n`)
  }
}

if (import.meta.main) await serve(process.argv[2] ?? "")
