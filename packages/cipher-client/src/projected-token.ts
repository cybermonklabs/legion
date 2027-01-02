import { fileReadCause, fileReadReason, readBoundedFile } from "./bounded-file";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "./wire";

export function projectedToken(path: string, variable: string): TokenSource {
  const named = `the projected service-account token ${variable} names`;
  return {
    async read(signal?: AbortSignal): Promise<SubjectToken> {
      signal?.throwIfAborted();
      let contents: string;
      try {
        contents = (await readBoundedFile(path)).toString("utf8");
      } catch (error) {
        throw new Error(`read ${named}: ${fileReadReason(error)}`, fileReadCause(error));
      }
      signal?.throwIfAborted();
      const token = contents.trim();
      if (token === "") throw new Error(`${named} is empty`);
      return { token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
    },
    describe: () => named,
  };
}
