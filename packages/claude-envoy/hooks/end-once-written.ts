import { deviceLoginFile, loginLockHeldBy } from "@legion/cipher-client/device-login-file"

export interface EndableStream {
  end(callback: () => void): unknown
}

export async function endOnceWritten(
  streams: readonly EndableStream[] = [process.stdout, process.stderr],
  holdsLock: () => boolean = holdsDeviceLoginLock,
  exit: (code: number) => void = (code) => process.exit(code),
): Promise<void> {
  for (const stream of streams) {
    const ended = Promise.withResolvers<void>()
    stream.end(() => ended.resolve())
    await ended.promise
  }
  if (holdsLock()) return
  exit(0)
}

export function holdsDeviceLoginLock(): boolean {
  let login: string
  try {
    login = deviceLoginFile(process.env)
  } catch {
    return false
  }
  return loginLockHeldBy(login, process.pid)
}
