import { z } from "zod";
import { issueKeyPattern } from "../shared/types";
import type { FieldProblem } from "./api-problem";
import { RequestError } from "./routes";

const elapsedDay = 86_400_000;
const dateExample = "2026-12-23T06:47:11.605Z";
const expectedTime = "an ISO 8601 time with a UTC offset";
const moment = z.iso.datetime({ offset: true, error: expectedTime });
const issue = z
  .string()
  .trim()
  .toUpperCase()
  .regex(issueKeyPattern, "an issue key such as VLX-5003");
const related = z.string().refine(
  (value) =>
    value
      .split(",")
      .filter(Boolean)
      .every((key) => issue.safeParse(key).success),
  "comma-separated issue keys, or an empty string"
);
const tree = {
  root: issue.optional().meta({
    description: "Primary issue key. Default for a tree read: VLX-5003.",
    example: "VLX-5003",
  }),
  related: related.optional().meta({
    description:
      "Comma-separated related root keys. Default: VLX-5011 with primary VLX-5003; otherwise none. Send an empty value to keep only the primary root.",
    example: "VLX-5011",
  }),
};
const windowFields = {
  from: moment.optional().meta({
    description:
      "Start of the interval, inclusive. ISO 8601 with an offset. Default: 24 hours before to.",
    example: "2026-12-22T06:47:11.605Z",
  }),
  to: moment.optional().meta({
    description:
      "End of the interval. ISO 8601 with an offset. Default: now, or up to 24 hours after an explicit from, whichever is earlier.",
    example: dateExample,
  }),
};
const offset = z.coerce.number().int().min(0).max(100_000).default(0).meta({
  description:
    "Rows to skip, in records. Default: 0. Use the returned next value for the next page.",
  example: 0,
});
const id = z.string().regex(/^[\w.-]{1,128}$/, "a recorded session or host identifier");
const ask = z.strictObject({
  question: z.string().trim().min(1).max(2_000).meta({
    description: "Question, 1 to 2,000 characters.",
    example: "How many issues are in the selected tree?",
  }),
  from: moment.optional().meta({
    description:
      "Explicit start, ISO 8601 with an offset. Default: 24 hours before the end for ordinary reads or 90 days for historical comparisons. A time span in the question takes precedence.",
    example: "2026-12-22T06:47:11.605Z",
  }),
  to: moment.optional().meta({
    description:
      "Explicit end, ISO 8601 with an offset. Default: now. Also anchors relative time wording in the question.",
    example: dateExample,
  }),
});
const decision = z.strictObject({
  id: z
    .number()
    .int()
    .positive()
    .meta({ description: "Candidate identifier returned by GET /api/discovery.", example: 1 }),
  status: z
    .enum(["confirmed", "dismissed"])
    .meta({ description: "Review decision recorded locally; no default.", example: "confirmed" }),
});

export interface ApiContract {
  method: "GET" | "POST";
  summary: string;
  query: z.ZodObject;
  body?: z.ZodObject;
  example?: { query?: Record<string, string>; body?: Record<string, unknown>; write?: boolean };
}
export const apiContracts: Record<string, ApiContract> = {
  "/api/tree": {
    method: "GET",
    summary: "Resolve one or more Dispatch issue trees",
    query: z.strictObject(tree),
  },
  "/api/timeline": {
    method: "GET",
    summary: "Read sessions, activity spans and recorded events for a tree",
    query: z.strictObject({ ...tree, ...windowFields }),
  },
  "/api/sessions-by-issue": {
    method: "GET",
    summary: "Count verified sessions and list credited pull requests by issue",
    query: z.strictObject({ ...tree, ...windowFields }),
  },
  "/api/timeline/leads": {
    method: "GET",
    summary: "Read text mentions separately from verified issue ties",
    query: z.strictObject({ ...tree, ...windowFields, offset }),
  },
  "/api/timeline/transcript": {
    method: "GET",
    summary: "Page through recorded messages and calls for one session",
    query: z.strictObject({
      session: id.meta({
        description: "Session ID from a Timeline response. Required; no default.",
      }),
      host: id.optional().meta({
        description:
          "Session host from the Timeline row. If omitted, the service resolves a unique recorded host.",
      }),
      ...windowFields,
      offset,
    }),
  },
  "/api/status-since": {
    method: "GET",
    summary: "Read changes after a check-in and current asks and pull requests",
    query: z.strictObject({
      ...tree,
      since: moment.optional().meta({
        description:
          "Check-in instant, ISO 8601 with an offset. Default: last recorded comment by the configured reader, if known.",
        example: dateExample,
      }),
    }),
  },
  "/api/rounds": {
    method: "GET",
    summary: "Read a credited pull request’s reviews and checks (maximum window: 31 days)",
    query: z.strictObject({
      ...tree,
      ...windowFields,
      pull: z
        .string()
        .regex(/^[\w.-]+\/[\w.-]+\/[1-9]\d*$/, "a pull request in owner/repository/number form")
        .optional()
        .meta({
          description:
            "Pull request credited to this scope, in owner/repository/number form. Default: the credited pull request with the most recent recorded round, when known.",
          example: "example/repository/123",
        }),
      allTime: z.enum(["0", "1"], { error: "0 or 1" }).default("0").meta({
        description:
          "1 includes earlier rounds through to; 0 uses the selected window. Default: 0.",
        example: "1",
      }),
    }),
  },
  "/api/when-done": {
    method: "GET",
    summary: "Read open work, comparable durations and throughput ranges",
    query: z.strictObject(tree),
  },
  "/api/ask": {
    method: "POST",
    summary: "Ask a question and read its SQL, returned rows and evidence",
    query: z.strictObject({
      ...tree,
      root: tree.root.meta({
        description:
          "Optional primary issue key. Omit root and related for a question without a server-selected tree.",
        example: "VLX-5003",
      }),
    }),
    body: ask,
    example: {
      query: { root: "VLX-5003" },
      body: { question: "How many issues are in the selected tree?" },
    },
  },
  "/api/discovery": {
    method: "GET",
    summary: "Read recent leads and their check coverage",
    query: z.strictObject({
      ...tree,
      scope: z.enum(["all", "tree"], { error: '"all" or "tree"' }).default("all").meta({
        description: "all covers projects; tree filters to the selected trees. Default: all.",
        example: "tree",
      }),
    }),
  },
  "/api/discovery/decision": {
    method: "POST",
    summary: "Record a review decision for a candidate (local write)",
    query: z.strictObject({}),
    body: decision,
    example: { body: { id: 1, status: "confirmed" }, write: true },
  },
  "/api/fleet": {
    method: "GET",
    summary: "Read the observed running fleet and recorded launch trees",
    query: z.strictObject({
      at: moment.optional().meta({
        description:
          "Historical cutoff, ISO 8601 with an offset. Default: current roster. A historical read cannot reconstruct removed pods or past box sessions.",
        example: dateExample,
      }),
      hours: z.coerce
        .number()
        .int()
        .min(1)
        .max(168)
        .default(24)
        .meta({ description: "Lookback in hours, 1–168. Default: 24 hours.", example: 24 }),
      quiet: z.coerce.number().int().min(1).max(10_080).default(60).meta({
        description:
          "Activity-gap threshold in minutes, 1–10,080. Default: 60 minutes, measured through the host’s last usable import.",
        example: 60,
      }),
    }),
  },
};

export class ApiValidationError extends RequestError {
  constructor(readonly issues: FieldProblem[]) {
    super(400, issues.map(({ message }) => message).join(" "), "validation");
  }
}

function printable(value: unknown): unknown {
  if (typeof value === "string") return value.length > 120 ? `${value.slice(0, 120)}…` : value;
  if (typeof value === "number" || typeof value === "boolean" || value === null) return value;
  return value === undefined ? "missing" : Array.isArray(value) ? "an array" : "an object";
}

function checked<Schema extends z.ZodType>(schema: Schema, input: unknown): z.output<Schema> {
  const result = schema.safeParse(input);
  if (result.success) return result.data;
  const source = input && typeof input === "object" ? (input as Record<string, unknown>) : {};
  const issues = result.error.issues.flatMap((error): FieldProblem[] => {
    if (error.code === "unrecognized_keys") {
      return error.keys.map((field) => ({
        field,
        received: printable(source[field]),
        message: `Unknown field '${field}'. See /api for valid parameters.`,
      }));
    }
    const field = error.path.join(".") || "body";
    const received = printable(error.path.length ? source[String(error.path[0])] : input);
    const expected =
      error.message.startsWith("Too ") || error.message.startsWith("Invalid input")
        ? `${field} is invalid (${error.message})`
        : `${field} must be ${error.message}`;
    return [{ field, received, message: `${expected}; got ${JSON.stringify(received)}.` }];
  });
  throw new ApiValidationError(issues);
}

export function bindQuery(contract: ApiContract, url: URL) {
  const input = Object.fromEntries(url.searchParams);
  if (url.searchParams.has("related")) input.related = url.searchParams.getAll("related").join(",");
  const parsed = checked(contract.query, input);
  for (const [key, value] of Object.entries(parsed)) {
    if (value !== undefined) url.searchParams.set(key, String(value));
  }
}

export function readApiBody(kind: "ask", request: Request): Promise<z.output<typeof ask>>;
export function readApiBody(kind: "decision", request: Request): Promise<z.output<typeof decision>>;
export async function readApiBody(kind: "ask" | "decision", request: Request) {
  if (
    request.headers.get("content-type")?.split(";", 1)[0]?.trim().toLowerCase() !==
    "application/json"
  ) {
    throw new RequestError(415, "Send an application/json body.", "validation");
  }
  const body: unknown = await request.json().catch(() => undefined);
  return kind === "ask" ? checked(ask, body) : checked(decision, body);
}

export function resolveWindow(
  input: { from?: string; to?: string },
  maxDays: number,
  now = Date.now()
) {
  const start = input.from ? Date.parse(input.from) : undefined;
  const end = input.to
    ? Date.parse(input.to)
    : Math.min(now, start === undefined ? now : start + elapsedDay);
  const begin = start ?? end - elapsedDay;
  if (end <= begin || end - begin > maxDays * elapsedDay) {
    throw new ApiValidationError([
      {
        field: "to",
        received: input.to ?? new Date(end).toISOString(),
        message: `to must end after from and no more than ${maxDays} days later.`,
      },
    ]);
  }
  return { from: new Date(begin).toISOString(), to: new Date(end).toISOString() };
}
