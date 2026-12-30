import { dlopen, FFIType } from "bun:ffi";
import { appendFileSync, statSync } from "node:fs";

const file = process.env.NOT_DUMPABLE_MARKER_FILE;
if (file !== undefined) {
  const { prctl } = dlopen("libc.so.6", {
    prctl: {
      args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
      returns: FFIType.i32,
    },
  }).symbols;
  appendFileSync(
    file,
    `${JSON.stringify({
      pid: process.pid,
      execPath: process.execPath,
      dumpable: prctl(3, 0, 0, 0, 0),
      statusOwner: statSync("/proc/self/status").uid,
      procOwner: statSync(`/proc/${process.pid}`).uid,
    })}\n`
  );
}
