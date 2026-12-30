import {
  existsSync,
  linkSync,
  mkdirSync,
  renameSync,
  rmdirSync,
  symlinkSync,
  unlinkSync,
} from "node:fs"

export function blockedPaths() {
  const blocked = new Set<string>()
  return {
    block(path: string): void {
      if (blocked.has(path)) return
      mkdirSync(`${path}.directory`, { recursive: true })
      symlinkSync(`${path}.directory`, `${path}.link`)
      if (existsSync(path)) linkSync(path, `${path}.away`)
      renameSync(`${path}.link`, path)
      blocked.add(path)
    },
    release(): void {
      for (const path of blocked) {
        if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
        else unlinkSync(path)
        rmdirSync(`${path}.directory`)
      }
      blocked.clear()
    },
  }
}
