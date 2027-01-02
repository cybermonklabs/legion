import { fileReadCause, fileReadReason, readBoundedFile } from "./bounded-file";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "./wire";

/**
 * A token read from the file `path` names, again at every read, since whatever writes the file
 * (the kubelet, or a refresher) replaces the token in place before it lapses. It is sent as
 * `tokenType`: a pod's projected service-account token by default, or a JWT
 * (SUBJECT_TOKEN_TYPE_JWT) that a broker provider of kind oidc verifies against its issuers.
 */
export function projectedToken(
  path: string,
  variable: string,
  tokenType: string = SUBJECT_TOKEN_TYPE_KUBERNETES
): TokenSource {
  const named =
    tokenType === SUBJECT_TOKEN_TYPE_KUBERNETES
      ? `the projected service-account token ${variable} names`
      : `the OIDC token ${variable} names`;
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
      return { token, tokenType };
    },
    describe: () => named,
  };
}
