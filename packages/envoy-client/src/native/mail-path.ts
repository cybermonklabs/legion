import type { BrokerToken } from "@legion/cipher-client/token-client";
import { LoggableError } from "../errors";

export type OtherPath =
  | { readonly kind: "old" }
  | { readonly kind: "unknown"; readonly reason: string };

export function otherPathOf({
  path,
  pathProblem,
}: Pick<BrokerToken, "path" | "pathProblem">): OtherPath | undefined {
  if (path === "native") return undefined;
  if (path === "legacy" || (path === "" && pathProblem === "")) return { kind: "old" };
  return { kind: "unknown", reason: pathProblem === "" ? path : pathProblem };
}

export class OtherPathError extends LoggableError {
  constructor(readonly path: OtherPath) {
    super(
      path.kind === "old"
        ? "the mail of this session is on the old path"
        : `the sign-in does not say on which path the mail of this session is (${path.reason})`
    );
    this.name = "OtherPathError";
  }
}
