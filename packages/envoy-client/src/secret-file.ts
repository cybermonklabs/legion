import { readFile } from "node:fs/promises";
import { readErrorCode } from "@legion/cipher-client/error-text";
import { holdSecret } from "@legion/contracts/held-secrets";

export function sendable(value: string): boolean {
  return !/[\s\p{Cc}]/u.test(value);
}

export async function readSecretFile(variable: string, filePath: string): Promise<string> {
  let contents: string;
  try {
    contents = await readFile(filePath, "utf8");
  } catch (error) {
    throw new Error(`${variable} names a file that could not be read (${readErrorCode(error)})`);
  }
  const value = contents.trim();
  if (value.length === 0) throw new Error(`${variable} names a file that is empty`);
  if (!sendable(value)) {
    throw new Error(`${variable} names a file that holds whitespace or a control character`);
  }
  return holdSecret(value);
}
