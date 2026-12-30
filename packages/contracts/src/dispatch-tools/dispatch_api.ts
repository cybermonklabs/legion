import {
  API_CALL_RULE,
  apiCallProblem,
  DISPATCH_API_METHODS,
  type DispatchToolSpec,
} from "./shared";

export function dispatch_api() {
  return {
    name: "dispatch_api",
    order: 5900,
    example: { path: "/api/v1/issues/DSP-1/events?limit=200" },
    description:
      "Call a Dispatch HTTP API route under /api/v1 with this session's credential. " +
      "List the routes with `dispatch api --path /api/v1`. " +
      "The only exception is POST /api/v2/session-moves, which reserves a session move. Use no query for that route. " +
      "For writes with a named command, use that command. " +
      "For an issue comment POST with an Idempotency-Key, use dispatch proxy. " +
      "This command sends no Idempotency-Key and follows no redirects. " +
      "\n\nA complete HTTP 2xx response usually exits 0. Issue creation and the three document edit routes require a matching response receipt. A document edit also needs a loss verdict or a confirmed no-op. " +
      "Dispatch JSON prints indented. Other bodies and attachments print byte for byte. CLI warnings go to standard error. " +
      "For a historical GET, set as_of in the path or use a credential with a past time. " +
      "The `Left out at` notice lists omitted fields on standard error. " +
      "The command never cuts a successful response. For a session move it prints the status and leaves out the body. " +
      "\n\nFor GET, the command retries OVERLOADED, EDIT_QUEUE_FULL, DATABASE_BUSY and REQUEST_TIMEOUT. " +
      "Raw writes make one application send, including document edits that carry a whole-document condition. " +
      "On v1 issue creation and v1 document edit routes, a complete inactive-token refusal marks a renewable credential stale for the next invocation. " +
      "\n\nAn unconfirmed write exits 1 and prints its observed HTTP status and safe code where available. " +
      "For issue creation, status changes and document edits, follow the read-back command before making another write. For other routes, read the affected resource. " +
      "CREDENTIAL_ECHOED suppresses a response containing the request token or proof. Check the record before retrying a write. " +
      "A request failure exits 1 and reports the HTTP status or error code and any hint. " +
      "A refused session move reports its HTTP status when available and leaves out the response body. " +
      "For SEARCH_BUSY or SEARCH_TIMEOUT on GET, it prints dispatch search's retry advice. Invalid usage exits 2. " +
      "\n\nWhen no session host runs the command, for example in GitHub Actions, use the Dispatch environment settings. " +
      "For broker authentication, set DISPATCH_SESSION_ID or use AGENT_SECRETS_SESSION as the fallback.",
    arguments: (z) => ({
      path: z
        .string({ min: 1 })
        .describe(
          'Use a route under /api/v1 and put the query after ?. For /api/v2/session-moves, use POST and no query. Omit the scheme and host. Use no . or .. segments. Before ?, percent-encode ", <, >, ^, `, { and }. For writes, percent-encode | too.'
        ),
      method: z
        .enum(DISPATCH_API_METHODS)
        .describe("Omit for GET. Use POST, PUT, PATCH or DELETE for a write.")
        .optional(),
      body: z
        .string()
        .describe(
          "Pass JSON only with method. The command sends it unchanged as application/json. Use --body-file <path> or --body-file - for standard input."
        )
        .optional(),
    }),
    validation: {
      check: (value) => apiCallProblem(value) === undefined,
      message: API_CALL_RULE,
      refusal: (value) => apiCallProblem(value) ?? API_CALL_RULE,
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
