import { readFile } from "node:fs/promises";
import { FrontDoorConfigError, FrontDoorTransportError } from "./client";

export async function readHolder(file: string): Promise<string> {
  const holder = await readFile(file, "utf8").catch(() => "");
  const value = holder.trim();
  if (!/^[0-9a-f]{32}$/.test(value))
    throw new FrontDoorConfigError("The holder file must contain 32 lowercase hexadecimal digits.");
  return value;
}

export function transportCode(error: unknown): string {
  if (error instanceof FrontDoorTransportError) {
    const cause = error.cause as NodeJS.ErrnoException | undefined;
    if (cause?.code && /CERT|TLS|SELF_SIGNED|VERIFY_LEAF|UNABLE_TO_GET_ISSUER/.test(cause.code)) {
      return "certificate verification failed";
    }
    if (cause?.name === "AbortError") return "request timed out";
  }
  return "transport error";
}

export function commandFailure(error: unknown): number {
  if (error instanceof FrontDoorConfigError) {
    console.error(error.message);
    return 2;
  }
  console.error("The session store check did not complete.");
  return 1;
}
