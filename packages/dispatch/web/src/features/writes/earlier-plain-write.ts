import type { KeptWrite } from "./write-storage";

const MOVED_POSTS: readonly (readonly [RegExp, string])[] = [
  [/^\/api\/v1\/issues$/u, "/api/v2/issues"],
  [/^\/api\/v1(\/artifacts\/[^/]+\/)rebuild$/u, "/api/v2$1rebuilds"],
  [/^\/api\/v1(\/artifacts\/[^/]+\/versions)$/u, "/api/v2$1"],
];

export function adoptEarlierPlainWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request?.method !== "POST") return undefined;
  const moved = MOVED_POSTS.find(([earlier]) => earlier.test(request.path));
  if (moved === undefined) return undefined;
  const [earlier, now] = moved;
  return { ...kept, request: { ...request, path: request.path.replace(earlier, now) } };
}
