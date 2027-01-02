import {
  type CommentState,
  commentStateRequest,
  goesUnderKey,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { type PathsOf, routePattern } from "../../api/paths";
import type { KeptRequest, KeptWrite } from "./write-storage";

interface Move {
  readonly from: RegExp;
  readonly method: WriteMethod;
  readonly to: (path: string, id: string) => Partial<WriteRequest>;
}

type V2Path<M extends string> = Extract<PathsOf<M>, `/api/v2/${string}`>;

const onV2 = (path: string) => path.replace("/api/v1/", "/api/v2/");

const sameOnV2 = <M extends WriteMethod>(method: M, route: V2Path<Lowercase<M>>): Move => ({
  from: routePattern(route.replace("/api/v2/", "/api/v1/")),
  method,
  to: (path) => ({ path: onV2(path) }),
});

const act = (name: string, state: CommentState): Move => ({
  from: routePattern(`/api/v1/comments/{id}/${name}`),
  method: "POST",
  to: (_path, id) => commentStateRequest(id, state),
});

const MOVES: readonly Move[] = [
  sameOnV2("DELETE", "/api/v2/artifacts/{id}/subscribers/{session_id}"),
  sameOnV2("DELETE", "/api/v2/issues/{key}/subscribers/{session_id}"),
  sameOnV2("PATCH", "/api/v2/comments/{id}"),
  sameOnV2("POST", "/api/v2/agents/{session_id}/messages"),
  sameOnV2("POST", "/api/v2/artifacts/{id}/comments"),
  sameOnV2("POST", "/api/v2/artifacts/{id}/versions"),
  sameOnV2("POST", "/api/v2/asks/{id}/instructed-rewrites"),
  sameOnV2("POST", "/api/v2/broadcasts"),
  sameOnV2("POST", "/api/v2/comments/{id}/deliveries"),
  sameOnV2("POST", "/api/v2/issues/{key}/comments"),
  sameOnV2("POST", "/api/v2/issues/{key}/messages"),
  sameOnV2("POST", "/api/v2/messages/{id}/deliveries"),
  {
    from: routePattern("/api/v1/artifacts/{id}/rebuild"),
    method: "POST",
    to: (path) => ({ path: `${onV2(path)}s` }),
  },
  act("accept", "accepted"),
  act("reject", "rejected"),
  act("reopen", "open"),
  act("resolve", "resolved"),
];

export function movedRequest<R extends KeptRequest>(kept: R): R {
  for (const { from, method, to } of MOVES) {
    const found = kept.method === method ? from.exec(kept.path) : null;
    if (found === null) continue;
    return { ...kept, ...to(kept.path, decodeURIComponent(found[1] ?? "")) };
  }
  return kept;
}

export function movedWrite(kept: KeptWrite): KeptWrite {
  if (kept.request === null) return kept;
  const request = movedRequest(kept.request);
  if (request === kept.request) return kept;
  const wasUnderKey = goesUnderKey(kept.request);
  return {
    ...kept,
    carried: wasUnderKey && kept.carried !== null ? request.method : null,
    keyed: true,
    request,
    ...(kept.sent && !wasUnderKey ? { unseen: "elsewhere" } : {}),
  };
}
