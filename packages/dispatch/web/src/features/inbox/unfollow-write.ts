import { isFollowerNotFound } from "../../api/client";
import { defineWriteKind } from "../writes/write-kind";

export const unfollowWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    alreadyDone: isFollowerNotFound,
    kept: (value): value is null => value === null,
    name: "unfollow",
  }),
} as const;
