import { existsSync, linkSync, mkdirSync, renameSync, rmdirSync, symlinkSync } from "node:fs"
import { dirname } from "node:path"

export function blockedPaths() {
  const blocked = new Set<string>()
  const unreadable = new Set<string>()
  return {
    block(path: string): void {
      if (blocked.has(path)) return
      if (existsSync(path)) renameSync(path, `${path}.away`)
      mkdirSync(path, { recursive: true })
      blocked.add(path)
    },
    blockReads(file: string): void {
      linkSync(file, `${file}.away`)
      symlinkSync(dirname(file), `${file}.link`)
      renameSync(`${file}.link`, file)
      unreadable.add(file)
    },
    release(): void {
      for (const path of blocked) {
        rmdirSync(path)
        if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
      }
      blocked.clear()
      for (const file of unreadable) renameSync(`${file}.away`, file)
      unreadable.clear()
    },
  }
}
