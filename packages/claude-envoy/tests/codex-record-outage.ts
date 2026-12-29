import { linkSync, renameSync, symlinkSync } from "node:fs"

export interface CodexRecordOutage {
  readonly begin: () => void
  readonly end: () => void
}

/** Makes a session's record file fail each read and save from outside its server, and brings the same file back. */
export function codexRecordOutage(file: string): CodexRecordOutage {
  const kept = `${file}.kept`
  const link = `${file}.link`
  return {
    begin: () => {
      linkSync(file, kept)
      symlinkSync(`${file}.nowhere`, link)
      renameSync(link, file)
    },
    end: () => renameSync(kept, file),
  }
}
