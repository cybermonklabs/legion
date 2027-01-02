import { dlopen, FFIType, read } from "bun:ffi";

const LOCK_EX = 2;
const LOCK_NB = 4;
const EINTR = 4;
const EAGAIN = 11;
const EWOULDBLOCK_ON_MACOS = 35;

let calls: { flock(fd: number, operation: number): number; errno(): number } | undefined;

function lockCalls(): NonNullable<typeof calls> {
  if (calls !== undefined) return calls;
  const symbols = { flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 } } as const;
  const readErrno = (pointer: Parameters<typeof read.i32>[0] | null): number => {
    if (pointer === null) throw new Error("Could not locate errno pointer");
    return read.i32(pointer);
  };
  if (process.platform === "linux") {
    const libc = dlopen("libc.so.6", {
      ...symbols,
      __errno_location: { args: [], returns: FFIType.ptr },
    });
    calls = {
      flock: libc.symbols.flock,
      errno: () => readErrno(libc.symbols.__errno_location()),
    };
  } else if (process.platform === "darwin") {
    const libc = dlopen("/usr/lib/libSystem.B.dylib", {
      ...symbols,
      __error: { args: [], returns: FFIType.ptr },
    });
    calls = { flock: libc.symbols.flock, errno: () => readErrno(libc.symbols.__error()) };
  } else throw new Error("An advisory file lock requires Linux or macOS");
  return calls;
}

/** Takes the advisory lock of the open file `fd`, or answers false while another open file has it. The
 *  lock ends when `fd` is closed, which the system also does when the process dies. */
export function tryFileLock(fd: number): boolean {
  const system = lockCalls();
  if (system.flock(fd, LOCK_EX | LOCK_NB) === 0) return true;
  const errno = system.errno();
  if (
    errno === EINTR ||
    errno === EAGAIN ||
    (process.platform === "darwin" && errno === EWOULDBLOCK_ON_MACOS)
  )
    return false;
  throw new Error(`The advisory file lock failed with errno ${errno}`);
}
