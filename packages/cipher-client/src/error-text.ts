// packages/cipher-client/src/error-text.ts
//
// The words of an error this package wraps in a refusal of its own, so every module names a
// failure the same way, and the error a caller may print whole because this package wrote all
// of its words.

/**
 * A trade this machine's settings stop before anything is sent: a setting missing, malformed or at
 * odds with another; a file a setting names (a role's key, the device login) missing, open to
 * others or not whole; or a sign-in this machine has no client to renew. Its message names each
 * setting and file by the setting's name, and holds only fixed words, a file read's code
 * (`readErrorCode`), a mode, a uid or a gid, a count, and a signed-in person as `personNamed`
 * (`signins.ts`) names one, so a caller prints it whole: envoy-client's `tradeFailureReason`
 * does, where any other error prints as its class alone. A failure that quotes a setting's value
 * or a file's content, even one checked to a shape, or a path a setting names, stays a plain
 * `Error`: a secret pasted into the wrong setting would be printed.
 */
export class SettingError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "SettingError";
  }
}

/** What `error` says: its message where it is an `Error`, else its string form. */
export function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** A read error's code as the runtime sets it (`ENOENT`, `EACCES`): one word, never its text,
 *  which repeats the path it was handed. */
const READ_ERROR_CODE = /^[A-Z][A-Z0-9_]{0,31}$/;

/** Why a file read failed, as a text that must not name the file's path: its code, or "an error"
 *  where it has none. A path a setting names can be a secret pasted into that setting. */
export function readErrorCode(error: unknown): string {
  const { code } = (error ?? {}) as { code?: unknown };
  return typeof code === "string" && READ_ERROR_CODE.test(code) ? code : "an error";
}
