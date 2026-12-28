import { beforeEach as eachTest } from "bun:test"
import { rmSync as emptied } from "node:fs"
import { registerCodexRealTests } from "./codex-real-suite"

registerCodexRealTests("terminal")

eachTest(() => emptied("/tmp/held-lists", { recursive: true, force: true }))
