import { readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"

const damaged = new Set<string>()

function parsed<Value>(
  file: string,
  text: string,
  parse: (value: unknown) => Value,
): Value | undefined {
  try {
    return parse(JSON.parse(text))
  } catch (error) {
    if (!damaged.has(file)) {
      damaged.add(file)
      process.stderr.write(
        `envoy: ${file} is damaged, so it counts as missing — ${messageFor(error)}\n`,
      )
    }
    return undefined
  }
}

const isMissing = (error: unknown): boolean => hasErrnoCode(error, "ENOENT")

export async function readKeptFile<Value>(
  file: string,
  parse: (value: unknown) => Value,
): Promise<Value | undefined> {
  let text: string
  try {
    text = await readFile(file, "utf8")
  } catch (error) {
    if (isMissing(error)) return undefined
    throw error
  }
  return parsed(file, text, parse)
}

export function readKeptFileSync<Value>(
  file: string,
  parse: (value: unknown) => Value,
): Value | undefined {
  let text: string
  try {
    text = readFileSync(file, "utf8")
  } catch (error) {
    if (isMissing(error)) return undefined
    throw error
  }
  return parsed(file, text, parse)
}
