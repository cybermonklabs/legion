import { readFile } from "node:fs/promises";
import { readErrorCode } from "./error-text";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "./wire";

export function projectedToken(path: string, variable: string): TokenSource {
  const named = `the projected service-account token ${variable} names`;
  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      let contents: string;
      try {
        contents = await readFile(path, {
          encoding: "utf8",
          ...(signal === undefined ? {} : { signal }),
        });
      } catch (error) {
        throw new Error(`read ${named}: ${readErrorCode(error)}`);
      }
      const token = contents.trim();
      if (token === "") throw new Error(`${named} is empty`);
      return { token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
    },
    describe: () => named,
  };
}
