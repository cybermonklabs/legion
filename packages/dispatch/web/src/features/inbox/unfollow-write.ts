import { isFollowerNotFound } from "../../api/client";
import { defineWriteKind } from "../writes/write-store";

export const unfollowKind = defineWriteKind<null>({
  alreadyDone: isFollowerNotFound,
  kept: (value): value is null => value === null,
  name: "unfollow",
});

export const unfollowWrite = {
  detail: () => null,
  kind: unfollowKind,
} as const;
