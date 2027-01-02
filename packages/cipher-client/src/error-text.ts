/**
 * A local setting or file prevents a trade. Callers may print this error's message, so name
 * settings without quoting raw values, paths, file contents or underlying error messages.
 */
export class SettingError extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "SettingError";
  }
}

export function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

const READ_ERROR_CODE = /^[A-Z][A-Z0-9_]{0,31}$/;

export function readErrorCode(error: unknown): string {
  const { code } = (error ?? {}) as { code?: unknown };
  return typeof code === "string" && READ_ERROR_CODE.test(code) ? code : "an error";
}
