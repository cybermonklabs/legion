import { readdirSync, readFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"

export function readSessionNoticeSync(file: string): string | undefined {
  try {
    const content = readFileSync(file, "utf8")
    if (content.length > 0) return content
  } catch {}
  const dir = dirname(file)
  const ownPrefix = `${basename(file)}=`
  try {
    const entries = readdirSync(dir).filter(
      (entry) =>
        entry.startsWith(ownPrefix) && (entry.endsWith(".pending") || entry.endsWith(".retry")),
    )
    for (const entry of entries.sort()) {
      try {
        const content = readFileSync(join(dir, entry), "utf8")
        if (content.length > 0) return content
      } catch {}
    }
  } catch {}
  return undefined
}
