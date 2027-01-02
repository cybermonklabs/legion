import { askFollowerRequest } from "../../api/client";
import { defineWriteKind } from "../writes/write-kind";
import type { KeptWrite } from "../writes/write-storage";

const EARLIER_PATH = /^\/api\/v1\/asks\/([^/]+)\/followers\/([^/]+)$/u;

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  if (kept.request?.method !== "DELETE") return undefined;
  const [, ...sent] = EARLIER_PATH.exec(kept.request.path) ?? [];
  const [ask, session] = sent.map(decodeURIComponent);
  if (ask === undefined || session === undefined) return undefined;
  return {
    ...kept,
    carried: null,
    keyed: true,
    request: askFollowerRequest(ask, session),
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
  };
}

export const unfollowWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    adopts: adoptEarlierWrite,
    kept: (value): value is null => value === null,
    name: "unfollow",
  }),
} as const;
