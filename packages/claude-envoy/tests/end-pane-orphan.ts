import { dlopen, FFIType } from "bun:ffi"
import { endPane } from "../src/legion-claim"

const PR_SET_CHILD_SUBREAPER = 36

const [role, observer] = process.argv.slice(2)

async function observe(): Promise<void> {
  const libc = dlopen("libc.so.6", {
    prctl: {
      args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
      returns: FFIType.i32,
    },
  })
  if (libc.symbols.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) !== 0) {
    throw new Error("prctl(PR_SET_CHILD_SUBREAPER, 1) failed, so an orphan would go to a stranger")
  }
  const parent = Bun.spawn([process.execPath, import.meta.path, "parent", String(process.pid)], {
    stdin: "pipe",
    stdout: "pipe",
    stderr: "inherit",
  })
  const pane: unknown[] = []
  const decoder = new TextDecoder()
  let buffered = ""
  for await (const chunk of parent.stdout) {
    buffered += decoder.decode(chunk, { stream: true })
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      const line: unknown = JSON.parse(buffered.slice(0, end))
      buffered = buffered.slice(end + 1)
      pane.push(line)
      if (typeof line === "object" && line !== null && "ready" in line) {
        parent.kill("SIGKILL")
        await parent.exited
      }
    }
  }
  console.log(JSON.stringify({ observer: process.pid, parent: parent.pid, pane }))
}

async function startPane(): Promise<void> {
  Bun.spawn([process.execPath, import.meta.path, "pane", observer ?? ""], {
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
  })
  await Bun.stdin.text()
}

async function orphan(): Promise<void> {
  const parent = process.ppid
  console.log(JSON.stringify({ ready: true, parent }))
  while (process.ppid === parent) await Bun.sleep(1)
  if (process.ppid !== Number(observer)) {
    console.log(JSON.stringify({ refused: process.ppid }))
    return
  }
  endPane()
  console.log(JSON.stringify({ ended: true, parent: process.ppid }))
}

if (role === "observer") await observe()
else if (role === "parent") await startPane()
else if (role === "pane") await orphan()
else throw new Error(`end-pane-orphan: no role "${role}"; it takes observer, parent or pane`)
