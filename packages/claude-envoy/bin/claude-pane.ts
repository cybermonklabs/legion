import { createHash } from "node:crypto"
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { MOD_PLUGIN_NAME, MOD_ROUTE_DIALOG, MOD_URL_BASE } from "../hooks/mod-protocol"

// @anthropic-ai/claude-code-linux-x64 2.1.311, package/claude. All offsets,
// module names and local bindings below belong to this one executable.
const PIN = "86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada"
const SECTION = 115363840
const SECTION_SIZE = 293774064 + 30 * 64 + 32
const SEGMENT_END = 293720064
const MODULE_BYTES = 52
const TRAILER = "\n---- Bun! ----\n"

// Keep the install at the native UI store, the permission owner's original
// input and winning callback, and Envoy's own in-process mod transport.
const edits = new Map<string, readonly (readonly [string, string])[]>([
  ["chunk-w5xyre23.js", [
    ["return()=>{Fe(),je(),dt(),_t();for(const It of we)x.dismiss(It)",
      "let detachPane=envoyPane.pane.install(x);return()=>{detachPane(),Fe(),je(),dt(),_t();for(const It of we)x.dismiss(It)"],
  ]],
  ["chunk-dm251ecz.js", [
    ["let Do=v(n.dialog,ko?mt:ge,", "let finishPane=envoyPane.pane.permission({kind:n.dialog.kind,askOrder:Po,toolCallId:h.toolUseID,toolName:h.tool.name,input:Y,isMcp:!!h.tool.isMcp,signal:H.signal,active:()=>A===Re&&!x()});let Do=v(n.dialog,ko?mt:ge,"],
    ['if(!P())return;lo(K,"host_dialog")', 'if(!P())return;lo(K,"host_dialog"),finishPane?.(K)'],
    ['Do.then(void 0,()=>{if(A===Re)D.settle()}', 'Do.then(void 0,()=>{finishPane?.();if(A===Re)D.settle()}'],
  ]],
  ["chunk-ps7vnt4g.js", [
    ["let io,dn,ao,ho;try{dn=!Xt&&lSs(ft)", "const stoppedByPane=envoyPane.pane.foregroundShell();let io,dn,ao,ho;try{dn=!Xt&&lSs(ft)"],
    ['if(xr=!0,ao){if(Oo("tengu_bash_command_turn_abort_backgrounded")',
      'if(xr=!0,ao&&!stoppedByPane()){if(Oo("tengu_bash_command_turn_abort_backgrounded")'],
    ["return OOr(n,{pluginName:s,pluginStorageId:h},r.signal)",
      `if(s===${JSON.stringify(MOD_PLUGIN_NAME)}&&n.url===${JSON.stringify(MOD_URL_BASE + MOD_ROUTE_DIALOG)})return envoyPane.control(URe(e,r,"http.fetch").pluginRoot,n.init.body,()=>({sessionId:String(K()),turn:cye()}));return OOr(n,{pluginName:s,pluginStorageId:h},r.signal)`],
  ]],
  ["chunk-c9sm60qm.js", [
    ["let j;try{j=await rye(U,w.signal,", "const stoppedByPane=envoyPane.pane.foregroundShell();let j;try{j=await rye(U,w.signal,"],
    ["if(ue=!0,L||me()&&z){Pe(", "if(ue=!0,(L||me()&&z)&&!stoppedByPane()){Pe("],
  ]],
])

export function installPane(image: Buffer, modulePath: string): void {
  if (createHash("sha256").update(image).digest("hex") !== PIN) {
    throw new Error("The managed pane requires the pinned Claude Code 2.1.311 Linux x64 executable")
  }
  const base = SECTION + 8
  const end = base + image.readUInt32LE(SECTION)
  const footer = end - TRAILER.length - 32
  const table = base + image.readUInt32LE(footer + 8)
  const limit = table + image.readUInt32LE(footer + 12)
  const patches: { record: number; start: number; length: number; source: Buffer }[] = []
  for (let record = table; record < limit; record += MODULE_BYTES) {
    const name = base + image.readUInt32LE(record)
    const file = image.toString("utf8", name, name + image.readUInt32LE(record + 4))
    const replacements = edits.get(file.slice("/$bunfs/root/".length))
    if (!replacements) continue
    const start = base + image.readUInt32LE(record + 8)
    const length = image.readUInt32LE(record + 12)
    let source = image.toString("utf8", start, start + length)
    for (const [anchor, replacement] of replacements) {
      const at = source.indexOf(anchor)
      if (at === -1 || at !== source.lastIndexOf(anchor)) {
        throw new Error(`Expected one native pane installation point in ${file}: ${anchor}`)
      }
      source = source.slice(0, at) + replacement + source.slice(at + anchor.length)
    }
    source = source.replace("// @bun @bytecode\n", () =>
      `// @bun\nconst envoyPane=import.meta.require(${JSON.stringify(modulePath)});\n`,
    )
    patches.push({ record, start, length, source: Buffer.from(source) })
  }
  if (patches.length !== edits.size) throw new Error("The pinned dialog modules are missing")

  // The mapped .bun segment has space between the graph and the next ELF
  // section. Grow only into that padding; leave all system code, the original
  // executable and all unrelated modules' bytecode intact.
  const growth = patches.reduce((n, patch) => n + patch.source.length - patch.length, 0)
  if (end + growth > SEGMENT_END) throw new Error("The pane module path is too long for this pin")
  for (const { record, source } of patches) {
    image.writeUInt32LE(source.length, record + 12)
    image.fill(0, record + 24, record + 32)
  }
  for (let record = table; record < limit; record += MODULE_BYTES) {
    // Bun stores the module name, source and bytecode origin as graph offsets.
    for (const field of [record, record + 8, record + 40]) {
      const offset = image.readUInt32LE(field)
      let moved = offset
      for (const { start, length, source } of patches) {
        if (base + offset > start) moved += source.length - length
      }
      if (moved !== offset) image.writeUInt32LE(moved, field)
    }
  }
  for (const field of [SECTION_SIZE, SECTION, footer, footer + 8, footer + 20]) {
    image.writeUInt32LE(image.readUInt32LE(field) + growth, field)
  }
  let from = end
  let to = end + growth
  for (const { start, length, source } of patches.sort((a, b) => b.start - a.start)) {
    to -= from - (start + length)
    image.copyWithin(to, start + length, from)
    to -= source.length
    source.copy(image, to)
    from = start
  }
}

export function paneArgs(root: string, args: string[]): string[] {
  const plugin = args.some((arg) => arg === "--plugin-dir" || arg.startsWith("--plugin-dir="))
  return ["--disallowed-tools", "AskUserQuestion", ...(plugin ? [] : ["--plugin-dir", root]), ...args]
}

if (import.meta.main) {
  const [claude, ...args] = process.argv.slice(2)
  if (!claude) throw new Error("Usage: bun dist/claude-pane.js /path/to/claude [Claude arguments]")
  const dialog = realpathSync(join(import.meta.dir, "mod-dialog.js"))
  const scratch = mkdtempSync(join(tmpdir(), "claude-pane-"))
  try {
    const executable = join(scratch, "claude")
    const image = readFileSync(claude)
    installPane(image, dialog)
    writeFileSync(executable, image, { mode: 0o700, flag: "wx" })
    const child = Bun.spawn([executable, ...paneArgs(dirname(dirname(dialog)), args)], {
      env: { ...process.env, LEGION_CLAUDE_MANAGED_PANE: "1" },
      stdin: "inherit",
      stdout: "inherit",
      stderr: "inherit",
    })
    for (const signal of ["SIGHUP", "SIGTERM", "SIGINT"] as const) {
      process.on(signal, () => child.kill(signal))
    }
    process.exitCode = await child.exited
  } finally {
    rmSync(scratch, { recursive: true, force: true })
  }
}
