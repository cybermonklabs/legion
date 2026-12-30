import { existsSync, mkdirSync, renameSync, rmdirSync } from "node:fs"

export function blockedPaths() {
  const blocked = new Set<string>()
  return {
    block(path: string): void {
      if (blocked.has(path)) return
      if (existsSync(path)) renameSync(path, `${path}.away`)
      mkdirSync(path, { recursive: true })
      blocked.add(path)
    },
    async releaseSlowly(): Promise<void> {
      for (const path of blocked) {
        rmdirSync(path)
        await Bun.sleep(300)
        if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
      }
      blocked.clear()
    },
    release(): void {
      for (const path of blocked) {
        rmdirSync(path)
        if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
      }
      blocked.clear()
    },
  }
}
