import { basename } from "node:path"

const UUID = "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
const ROLLOUT_FILE_NAME = new RegExp(
  `^rollout-(\\d{4})-(\\d{2})-(\\d{2})T(\\d{2})-(\\d{2})-(\\d{2})-(${UUID})(?:_${UUID})?\\.jsonl(?:\\.zst)?$`,
)

export function rolloutThreadId(transcriptPath: unknown): string | undefined {
  if (typeof transcriptPath !== "string") return undefined
  const [, year, month, day, hour, minute, second, thread] =
    ROLLOUT_FILE_NAME.exec(basename(transcriptPath)) ?? []
  if (thread === undefined) return undefined
  const date = new Date(0)
  date.setUTCFullYear(Number(year), Number(month) - 1, Number(day))
  const valid =
    date.getUTCMonth() === Number(month) - 1 &&
    date.getUTCDate() === Number(day) &&
    Number(hour) < 24 &&
    Number(minute) < 60 &&
    Number(second) < 60
  return valid ? thread.toLowerCase() : undefined
}
