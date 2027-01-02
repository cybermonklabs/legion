import { afterAll } from "bun:test"
import { mkdirSync, renameSync, rmdirSync } from "node:fs"
import { isAbsolute, join } from "node:path"

export function boundaryProgress(fixture: "handoff" | "git") {
  const tmpdir = process.env["TMPDIR"]
  const enabled =
    process.env["LEGION_CASE_CAP_TARGET"] ===
      "//packages/claude-envoy:bun_test_codex_working_copy" &&
    tmpdir !== undefined &&
    isAbsolute(tmpdir)
  let marker: string | undefined
  let active: string | undefined
  let completed: string | undefined
  let closed = false
  const started = performance.now()

  function record() {
    if (!enabled || closed) return
    const name = [`codex-boundary-${fixture}`, completed, active && `active-${active}`]
      .filter(Boolean)
      .join("__")
    const next = join(tmpdir, name)
    if (next === marker) return
    try {
      if (marker === undefined) mkdirSync(next, { mode: 0o700 })
      else renameSync(marker, next)
      marker = next
    } catch {}
  }

  afterAll(() => {
    closed = true
    if (marker !== undefined) {
      try {
        rmdirSync(marker)
      } catch {}
    }
  })

  return {
    start(stage: string) {
      active = `${stage}-start-${Math.floor(performance.now() - started)}ms`
      record()
    },
    exit(code?: number) {
      if (active === undefined) return
      completed = `${active}-exit-${Math.floor(performance.now() - started)}ms${code === undefined ? "" : `-code-${code}`}`
      active = undefined
      record()
    },
  }
}
