import { z } from "zod";
import { errorSchema } from "../shared/contract";
import type { RouteResult } from "./http";
import { normalizedPath } from "./route-match";

/**
 * Every code that a refusal under `/api/v2` carries, with its status (INFRA-2946 R7). One condition
 * has one code on every route, and the v2 document lists each one.
 */
export const problemStatus = {
  INVALID_QUERY: 400,
  INVALID_LIMIT: 400,
  INVALID_OFFSET: 400,
  QUERY_KEY_UNKNOWN: 400,
  INVALID_PROJECT: 400,
  UNAUTHORIZED: 401,
  NOT_FOUND: 404,
  PROJECT_NOT_FOUND: 404,
  NO_ROUTE: 404,
  STALE_GENERATION: 409,
  CANCELLED: 499,
  INTERNAL: 500,
  WARMING: 503,
  MODEL_BUILDING: 503,
  MODEL_UNAVAILABLE: 503,
  UNAVAILABLE: 503,
  BUSY: 503,
  STOPPING: 503,
} as const;
export type ProblemCode = keyof typeof problemStatus;
const problemCodes = Object.keys(problemStatus) as [ProblemCode, ...ProblemCode[]];

/**
 * The codes that the layers in front of every `/api/v2` route can answer: the query decoder, the
 * caller check, the deadline and the caller's cancel, the warm-up, the read pool's stopped worker
 * and its stop, and the server's own fault.
 */
const everyV2Code = [
  "INVALID_QUERY",
  "QUERY_KEY_UNKNOWN",
  "UNAUTHORIZED",
  "CANCELLED",
  "INTERNAL",
  "WARMING",
  "UNAVAILABLE",
  "BUSY",
  "STOPPING",
] as const satisfies readonly ProblemCode[];

/** Every code a `/api/v2` route answers: those of every route, and the ones its handler raises. */
export function v2RouteCodes(problems: readonly ProblemCode[] = []): readonly ProblemCode[] {
  return [...new Set([...everyV2Code, ...problems])];
}

export const reasonPhrases: Record<(typeof problemStatus)[ProblemCode], string> = {
  400: "Bad Request",
  401: "Unauthorized",
  404: "Not Found",
  409: "Conflict",
  // HTTP defines no 499; this is the name nginx gives a request its client closed.
  499: "Client Closed Request",
  500: "Internal Server Error",
  503: "Service Unavailable",
};

/** The members a refusal adds for its route: the refused query key and the keys the route reads. */
type ProblemMembers = { key?: string; declared?: readonly string[] };
type ProblemOptions = { members?: ProblemMembers; retryAfterSeconds?: number };

/** The body that `problemResult` writes, for the v2 document. */
export const problemSchema = z.strictObject({
  type: z.literal("about:blank"),
  title: z.string().min(1),
  status: z.int(),
  detail: z.string().min(1),
  code: z.enum(problemCodes),
  error: z.string().min(1),
  key: z.string().optional(),
  declared: z.array(z.string()).optional(),
});

export const problemContentType = "application/problem+json";

/** A refusal that a `/api/v2` route's handler or decoder raises, under a code of the declared list. */
export class ProblemError extends Error {
  constructor(
    readonly code: ProblemCode,
    message: string,
    readonly options: ProblemOptions = {}
  ) {
    super(message);
  }
}

/**
 * Whether a request path (`normalizedPath`) is `/api/v2` or under it, where every refusal is a
 * problem.
 */
export function isV2Path(path: string): boolean {
  const normal = normalizedPath(path);
  return normal === "/api/v2" || normal.startsWith("/api/v2/");
}

// The API design gives each 503 under `/api/v2` a `Retry-After`; a cause that names no wait gets
// this one.
const defaultRetrySeconds = 1;

/**
 * The one writer of a refusal under `/api/v2`: an RFC 9457 problem that keeps `code` and `error`,
 * whose `detail` and `error` are the same text.
 */
export function problemResult(
  code: ProblemCode,
  detail: string,
  { members, retryAfterSeconds }: ProblemOptions = {}
): RouteResult {
  const status = problemStatus[code];
  const body = { type: "about:blank", title: reasonPhrases[status], status, detail, code };
  const retryAfter = retryAfterSeconds ?? (status === 503 ? defaultRetrySeconds : undefined);
  return {
    status,
    body: JSON.stringify({ ...body, error: detail, ...members }),
    headers: {
      "Content-Type": problemContentType,
      ...(retryAfter !== undefined && { "Retry-After": String(retryAfter) }),
    },
  };
}

/** Each code that a layer shared with the old routes writes, and the v2 code of its condition. */
const legacyCodes: Readonly<Record<string, ProblemCode>> = {
  identity_required: "UNAUTHORIZED",
  not_found: "NOT_FOUND",
  stale_generation: "STALE_GENERATION",
  cancelled: "CANCELLED",
  internal_error: "INTERNAL",
  invalid_response: "INTERNAL",
  warming: "WARMING",
  model_building: "MODEL_BUILDING",
  model_unavailable: "MODEL_UNAVAILABLE",
  unavailable: "UNAVAILABLE",
  busy: "BUSY",
  stopping: "STOPPING",
};

/** The v2 code of a code that the old routes' layers write, if the declared list has one. */
export function v2Code(legacy: string): ProblemCode | undefined {
  return Object.hasOwn(legacyCodes, legacy) ? legacyCodes[legacy] : undefined;
}

function legacyRefusal(body: string) {
  try {
    const parsed = errorSchema.safeParse(JSON.parse(body));
    return parsed.success ? parsed.data.error : undefined;
  } catch {
    return undefined;
  }
}

/**
 * A layer's refusal in the old shape, as the problem that a path under `/api/v2` answers; any other
 * answer is unchanged. A refusal whose code has no v2 code answers INTERNAL, since a v2 refusal
 * carries only a code of the declared list.
 */
export function asProblem(result: RouteResult): RouteResult {
  if (result.status < 400 || result.headers?.["Content-Type"] === problemContentType) return result;
  const refusal = legacyRefusal(result.body);
  const code = refusal && v2Code(refusal.code);
  if (!refusal || !code) {
    console.error("A refusal under /api/v2 has no v2 code", refusal?.code ?? result.status);
    return problemResult("INTERNAL", "The service could not complete the request.");
  }
  const retryAfter = result.headers?.["Retry-After"];
  return problemResult(code, refusal.message, {
    ...(retryAfter !== undefined && { retryAfterSeconds: Number(retryAfter) }),
  });
}
