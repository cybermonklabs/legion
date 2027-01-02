import { readFileSync } from "node:fs"

export function positionTrace(text: string, session: string, stream: string): string {
  const values: string[] = []
  const lines = text.split("\n")
  for (const [i, line] of lines.entries()) {
    if (!line) continue
    let record: Record<string, unknown>
    try {
      record = JSON.parse(line) as Record<string, unknown>
    } catch {
      values.push(i === lines.length - 1 ? "partial" : "invalid")
      continue
    }
    if (
      record?.["kind"] !== "relay-position" ||
      record["sessionId"] !== session ||
      record["journalId"] !== session
    )
      continue
    const payload = record["payload"] as Record<string, unknown> | undefined
    const consumer = payload?.["consumer"]
    if (consumer === "legacy-unbound") continue
    const sequence = payload?.["sequence"]
    if (
      typeof consumer !== "string" ||
      typeof sequence !== "number" ||
      !Number.isSafeInteger(sequence) ||
      sequence < 0
    )
      values.push("invalid")
    else values.push(consumer === stream ? String(sequence) : "other")
  }
  return values.join(",") || "empty"
}

export function tracePositions(
  file: string,
  session: string,
  stage: string,
  attempts: number,
  accepted: number,
  denied: number,
) {
  let result: string
  try {
    result = positionTrace(readFileSync(file, "utf8"), session, "standin-stream")
  } catch (error) {
    result = (error as NodeJS.ErrnoException).code === "ENOENT" ? "absent" : "unreadable"
  }
  console.log("RETENTION_POSITION", "codex", 2, stage, attempts, accepted, denied, result)
}
