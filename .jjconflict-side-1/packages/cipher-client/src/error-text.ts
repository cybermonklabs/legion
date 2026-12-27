export function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

const READ_ERROR_CODE = /^[A-Z][A-Z0-9_]{0,31}$/;

export function readErrorCode(error: unknown): string {
  const { code } = (error ?? {}) as { code?: unknown };
  return typeof code === "string" && READ_ERROR_CODE.test(code) ? code : "an error";
}
