import { z } from "zod";
import type { RouteOperation, V2Route } from "./http";
import {
  problemContentType,
  problemSchema,
  problemStatus,
  reasonPhrases,
  v2RouteCodes,
} from "./problem";
import { pathParameters } from "./route-match";
import { compileQuery, queryCodes } from "./v2-query";

/** Where each server serves its `/api/v2` document (API design, "The experiment routes"). */
export const v2DocumentPath = "/api/v2/openapi";

const problemReference = { $ref: "#/components/schemas/Problem" };

/**
 * A v2 route's operation: its path parameters, the query keys its decoder reads with their bounds,
 * its 200 schema, and each code it answers at its status (`x-refusal-codes`, as Dispatch's v2
 * document lists them), so the document says what the server answers (INFRA-2946 R6).
 */
export function v2Operation(route: V2Route): RouteOperation {
  const method = route.method ?? "GET";
  const codes = v2RouteCodes([...(route.problems ?? []), ...queryCodes(route.query)]);
  const statuses = [...new Set(codes.map((code) => problemStatus[code]))].sort();
  return {
    method,
    path: route.path,
    ...(route.readsStore && { readsStore: true }),
    operation: {
      ...(route.summary && { summary: route.summary }),
      parameters: [
        ...pathParameters(method, route.path).map((name) => ({
          name,
          in: "path",
          required: true,
          schema: { type: "string" },
        })),
        ...compileQuery(route.query, route.path).parameters,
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
                    description: "Seconds to wait before the next try, where a later try can help",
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

/** The `/api/v2` document, generated from the v2 route rows only. */
export function v2Document(operations: readonly RouteOperation[]) {
  const paths: Record<string, Record<string, unknown>> = {};
  for (const { method, path, operation } of operations) {
    if (!path.startsWith("/api/v2/")) continue;
    paths[path] = { ...paths[path], [method.toLowerCase()]: operation };
  }
  return {
    openapi: "3.1.0",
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
