import { existsSync, mkdirSync, renameSync, rmdirSync } from "node:fs"

/** Puts a directory in the place of a file, so that the code under test cannot open the file, until `release`. */
export function blockedPaths() {
  const blocked = new Set<string>()
  return {
    block(path: string): void {
      if (blocked.has(path)) return
      if (existsSync(path)) renameSync(path, `${path}.away`)
      mkdirSync(path, { recursive: true })
      blocked.add(path)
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
