import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { readErrorCode } from "./error-text";

export const KEY_DIR_VAR = "AGENT_SECRETS_KEY_DIR";
export const ROLE_KEY_FILE = "key.pem";
export const ROLE_KEY_NAMED = `this role's agent-secrets key in the directory ${KEY_DIR_VAR} names`;

export async function readKeyFile(dir: string): Promise<string | undefined> {
  try {
    return await readFile(join(dir, ROLE_KEY_FILE), "utf8");
  } catch (error) {
    const code = readErrorCode(error);
    if (code === "ENOENT") return undefined;
    throw new Error(`read ${ROLE_KEY_NAMED}: ${code}`);
  }
}
