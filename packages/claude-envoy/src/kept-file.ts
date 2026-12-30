import { readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"

const damaged = new Set<string>()

function tellDamaged(file: string, what: string, error: unknown): void {
  if (damaged.has(file)) return
  damaged.add(file)
  const reason = messageFor(error).replace(/\s+/g, " ")
  process.stderr.write(`envoy: ${what}, so it counts as missing — ${reason}\n`)
}

function unlessDamaged<Value>(
  file: string,
  text: string | undefined,
  read: (text: string) => Value,
): Value | undefined {
  if (text === undefined) return undefined
  try {
    return read(text)
  } catch (error) {
    tellDamaged(file, `${file} is damaged`, error)
    return undefined
  }
}

function missing(file: string, error: unknown): undefined {
  if (hasErrnoCode(error, "ENOENT")) return undefined
  throw new Error(`${file} cannot be read: ${messageFor(error)}`, { cause: error })
}

export async function readKeptText<Value>(
  file: string,
  read: (text: string) => Value,
): Promise<Value | undefined> {
  const text = await readFile(file, "utf8").catch((error: unknown) => missing(file, error))
  return unlessDamaged(file, text, read)
}

export function readKeptTextSync<Value>(
  file: string,
  read: (text: string) => Value,
): Value | undefined {
  let text: string | undefined
  try {
    text = readFileSync(file, "utf8")
  } catch (error) {
    text = missing(file, error)
  }
  return unlessDamaged(file, text, read)
}

export async function readKeptFile<Value>(
  file: string,
  parse: (value: unknown) => Value,
): Promise<Value | undefined> {
  return await readKeptText(file, (text) => parse(JSON.parse(text)))
}

export function readKeptFileSync<Value>(
  file: string,
  parse: (value: unknown) => Value,
): Value | undefined {
  return readKeptTextSync(file, (text) => parse(JSON.parse(text)))
}

export function readKeptRows<Row>(
  file: string,
  rows: readonly unknown[],
  parse: (row: unknown) => Row,
): Row[] {
  return rows.flatMap((row): Row[] => {
    try {
      return [parse(row)]
    } catch (error) {
      if (process.env["LEGION_CONTROL"] === "d14") throw error
      tellDamaged(file, `a row of ${file} cannot be read`, error)
      return []
    }
  })
}
