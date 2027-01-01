import {
  existsSync,
  linkSync,
  mkdirSync,
  renameSync,
  rmdirSync,
  symlinkSync,
  unlinkSync,
} from "node:fs"
import { dirname } from "node:path"

export function blockedPaths() {
  const blocked = new Set<string>()
  const unreadable = new Set<string>()
  return {
    block(path: string): void {
      if (blocked.has(path)) return
      mkdirSync(`${path}.directory`, { recursive: true })
      symlinkSync(`${path}.directory`, `${path}.link`)
      if (existsSync(path)) linkSync(path, `${path}.away`)
      renameSync(`${path}.link`, path)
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
        if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
        else unlinkSync(path)
        rmdirSync(`${path}.directory`)
      }
      blocked.clear()
      for (const file of unreadable) renameSync(`${file}.away`, file)
      unreadable.clear()
    },
  }
}
