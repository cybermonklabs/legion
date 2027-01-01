import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { join } from "node:path"
import { createInterface } from "node:readline"

export const QUEUE_FULL =
  "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)"

export const queueAppServer = (calls: string): string =>
  `if [ "$1" = app-server ]; then
  [ ! -e '${calls}.broken' ] || exit 1
  exec '${process.execPath}' '${import.meta.path}' '${calls}'
fi`

export interface QueuedCall {
  readonly id: string
  readonly clientId: string
  readonly thread: string
  readonly text: string
}

const CLIENT_ID_LENGTH = 36
const FILE_CLOCK_LAG_MS = 10

export function clientIdOf(calls: string, id: string): string {
  if (id.length === CLIENT_ID_LENGTH) return id
  const madeAt = Math.floor(statSync(join(calls, id, "args")).mtimeMs) + FILE_CLOCK_LAG_MS
  const time = madeAt.toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7000-8000-${id.padStart(12, "0")}`
}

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
        clientId: clientIdOf(calls, id),
        at: statSync(args).mtimeMs,
        thread: words[words.indexOf("--thread") + 1] ?? "",
        text: words.find((word) => word.startsWith("--message="))?.slice("--message=".length) ?? "",
      }
    })
    .sort((left, right) => left.at - right.at)
}

export function storeCall(calls: string, { id, thread, text }: Omit<QueuedCall, "clientId">): void {
  mkdirSync(join(calls, id))
  writeFileSync(join(calls, id, "args"), ["--thread", thread, `--message=${text}`].join("\0"))
}

export function takeCall(calls: string, id: string): void {
  writeFileSync(join(calls, id, "taken"), "")
}

export const holdFiles = (calls: string) => ({
  hold: `${calls}.hold`,
  held: `${calls}.held`,
  removalHold: `${calls}.removal-hold`,
  forks: `${calls}.forks`,
  forkHold: `${calls}.fork-hold`,
})

async function serve(calls: string): Promise<void> {
  const { hold, held, removalHold, forks, forkHold } = holdFiles(calls)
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
    if (method === "thread/fork") {
      appendFileSync(forks, `${params?.threadId}\n`)
      while (existsSync(forkHold)) await Bun.sleep(10)
    }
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
          clientUserMessageId: queued.clientId,
          input: [{ type: "text", text: queued.text, text_elements: [] }],
          responsesapiClientMetadata: null,
        }))
      result = { data, nextCursor: null }
    } else if (method === "thread/queue/delete") {
      const wanted = params?.queuedSubmissionId ?? ""
      const deleted = queuedCalls(calls).some((queued) => queued.id === wanted)
      if (deleted) takeCall(calls, wanted)
      while (existsSync(removalHold)) await Bun.sleep(10)
      result = { deleted }
    }
    process.stdout.write(`${JSON.stringify({ id, result })}\n`)
  }
}

if (import.meta.main) await serve(process.argv[2] ?? "")
