import { z } from "zod";
import type { RouteOperation } from "./http";
import {
  type ProblemCode,
  problemContentType,
  problemSchema,
  problemStatus,
  reasonPhrases,
} from "./problem";
import { pathParameters } from "./route-match";

/** Where each server serves its `/api/v2` document (API design, "The experiment routes"). */
export const v2DocumentPath = "/api/v2/openapi";

const problemReference = { $ref: "#/components/schemas/Problem" };

/**
 * A v2 route's operation: its path parameters, the query parameters its decoder reads with their
 * bounds, its 200 schema, and each code it answers at its status (`x-refusal-codes`, as Dispatch's
 * v2 document lists them), so the document says what the server answers (INFRA-2946 R6).
 */
export function v2Operation(route: {
  method: "GET";
  path: string;
  summary?: string;
  readsStore?: true;
  holdsWorker?: true;
  schema: z.ZodType;
  parameters: readonly object[];
  codes: readonly ProblemCode[];
}): RouteOperation {
  const { method, path, codes } = route;
  const statuses = [...new Set(codes.map((code) => problemStatus[code]))].sort();
  return {
    method,
    path,
    ...(route.readsStore && { readsStore: true }),
    ...(route.holdsWorker && { holdsWorker: true }),
    operation: {
      ...(route.summary && { summary: route.summary }),
      parameters: [
        ...pathParameters(method, path).map((name) => ({
          name,
          in: "path",
          required: true,
          schema: { type: "string" },
        })),
        ...route.parameters,
      ],
      responses: {
        200: {
          description: "Success",
          content: {
            "application/json": {
              schema: z.toJSONSchema(route.schema, { target: "draft-2020-12" }),
            },
          },
        },
        ...Object.fromEntries(
          statuses.map((status) => [
            status,
            {
              description: `${reasonPhrases[status]}: ${codes
                .filter((code) => problemStatus[code] === status)
                .join(", ")}`,
              ...(status === 503 && {
                headers: {
                  "Retry-After": {
                    description: "Seconds to wait before the next try",
                    required: true,
                    schema: { type: "integer", minimum: 0 },
                  },
                },
              }),
              content: { [problemContentType]: { schema: problemReference } },
            },
          ])
        ),
      },
      "x-refusal-codes": Object.fromEntries(codes.map((code) => [code, problemStatus[code]])),
    },
  };
}

/** The members of the document `v2Document` writes, for the route that serves it. */
export const v2DocumentSchema = z.looseObject({
  openapi: z.literal("3.1.0"),
  info: z.looseObject({ title: z.string().min(1), version: z.string().min(1) }),
  paths: z.record(z.string(), z.record(z.string(), z.unknown())),
  components: z.looseObject({}),
});

/** The `/api/v2` document, generated from the v2 route rows only. */
export function v2Document(operations: readonly RouteOperation[]) {
  const paths: Record<string, Record<string, unknown>> = {};
  for (const { method, path, operation } of operations) {
    if (!path.startsWith("/api/v2/")) continue;
    paths[path] = { ...paths[path], [method.toLowerCase()]: operation };
  }
  return {
    openapi: "3.1.0" as const,
    info: {
      title: "Legion Activity API v2",
      version: "2",
      description:
        "The Activity routes in Dispatch's /api/v2 shape (INFRA-2946). Every refusal is an RFC 9457 problem with code and error; each operation lists the codes it answers with their statuses (x-refusal-codes). A route refuses a query key it does not list, with 400 QUERY_KEY_UNKNOWN. A path no route serves answers 404 NO_ROUTE.",
    },
    paths,
    components: {
      schemas: { Problem: z.toJSONSchema(problemSchema, { target: "draft-2020-12" }) },
      "x-refusal-codes": problemStatus,
    },
  };
}
