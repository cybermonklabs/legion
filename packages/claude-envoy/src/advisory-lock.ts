import { dlopen, FFIType, read as ffiRead } from "bun:ffi"
import { constants } from "node:os"

export const LOCK_SH = 1
export const LOCK_EX = 2
export const LOCK_NB = 4

export interface LockCalls {
  flock(fd: number, operation: number): number
  errno(): number
}

let calls: LockCalls | undefined

export function lockCalls(): LockCalls {
  if (calls !== undefined) return calls
  const symbols = { flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 } } as const
  const readErrno = (locate: () => Parameters<typeof ffiRead.i32>[0] | null): number => {
    const pointer = locate()
    if (pointer === null) throw new Error("Could not locate errno pointer")
    return ffiRead.i32(pointer)
  }
  if (process.platform === "linux") {
    const libc = dlopen("libc.so.6", {
      ...symbols,
      __errno_location: { args: [], returns: FFIType.ptr },
    })
    calls = {
      flock: libc.symbols.flock,
      errno: () => readErrno(() => libc.symbols.__errno_location()),
    }
  } else if (process.platform === "darwin") {
    const libc = dlopen("/usr/lib/libSystem.B.dylib", {
      ...symbols,
      __error: { args: [], returns: FFIType.ptr },
    })
    calls = { flock: libc.symbols.flock, errno: () => readErrno(() => libc.symbols.__error()) }
  } else throw new Error("Advisory locking requires Linux or macOS")
  return calls
}

export function wouldBlock(errno: number): boolean {
  return errno === constants.errno.EWOULDBLOCK || errno === constants.errno.EAGAIN
}

const REFUSED = new Set([
  constants.errno.EOPNOTSUPP,
  constants.errno.ENOTSUP,
  constants.errno.ENOLCK,
  constants.errno.EINVAL,
  constants.errno.EBADF,
])

export function locksRefused(errno: number): boolean {
  return REFUSED.has(errno)
}
