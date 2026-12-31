import { defineWriteKind } from "../writes/write-store";

export const tokenRevokeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    alreadyDone: () => false,
    kept: (value): value is null => value === null,
    name: "token-revoke",
  }),
} as const;
