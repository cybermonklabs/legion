import {
  API_CALL_RULE,
  apiCallProblem,
  DISPATCH_API_METHODS,
  type DispatchToolSpec,
} from "./shared";

export const dispatch_api = {
  name: "dispatch_api",
  order: 5900,
  example: { path: "/api/v1/issues/DSP-1/events?limit=200" },
  description:
    "Send one request of a route of Dispatch's HTTP API under /api/v1, with this session's own credential, and print the answer's body: Dispatch's JSON, indented, for jq to read; any other body of a 2xx, such as a file version's bytes or a document version's Markdown, as it came. It sends a GET of path unless method names another: path is a route beginning /api/v1, with its query after ?; dispatch api --path /api/v1 lists every route. The one route outside /api/v1 it sends is POST /api/v2/session-moves, with no query, which reserves a session move. With method it sends POST, PUT, PATCH or DELETE instead, and body, when given, as the request's JSON body (Content-Type: application/json), read from a file with --body-file <file> or from stdin with --body-file -; a body goes only with a method. A write that a named dispatch command makes goes through that command (dispatch --help lists them), or, for an issue comment POST that carries an Idempotency-Key, through dispatch proxy: dispatch api is for a route no command sends. When Dispatch answers 429 OVERLOADED or 429 EDIT_QUEUE_FULL, which it sends before anything ran, or answers a GET 503 DATABASE_BUSY or 503 REQUEST_TIMEOUT, it waits the Retry-After the answer names and sends the same request again, at most three sends for these answers, with no wait that ends past the command's deadline. It sends the request once more after Dispatch answers that the token it presented is not live (Dispatch then authenticated nothing, so nothing ran). It follows no redirect and sends no Idempotency-Key. A write sent with method may or may not have taken effect when it failed in transport after it went out, its answer's body broke off after the status came, the command's deadline ended it in flight or it got Dispatch's own 5xx: the command exits 1 saying so, and you read what the write would have changed before you send it again. On a 2xx answer it exits 0 and prints Dispatch's JSON as above, and any other body unchanged, with nothing added: an answer with Content-Disposition: attachment (a file version, a ?download=true read) is stored content, printed byte for byte whatever its type, JSON included. When Dispatch answers a GET as of a past time, under a token that carries one or with as_of in path, the command writes to standard error the Left out at <time>: line that every read at a past time prints, naming each field the answer left out, so standard output stays the answer alone. A 2xx whose body holds a credential the command presented (its token or its request's DPoP proof) is not printed: it exits 1 with CREDENTIAL_ECHOED, naming the status and saying a write may have been made. Any other answer exits 1 with its code: when Dispatch refuses the request, the command prints Dispatch's error with its code and, where Dispatch gives one, its hint, but a GET refused with 503 SEARCH_BUSY or 503 SEARCH_TIMEOUT prints the advice dispatch search prints in place of Dispatch's own; an answer that is neither a 2xx nor Dispatch's JSON, such as a proxy's page, is named by its status. A usage error, such as a path outside /api/v1 or a body with no method, exits 2. Where no host runs the command, as in a GitHub Actions job, it reads Dispatch from the environment alone, and a broker trade names the session of DISPATCH_SESSION_ID, else of AGENT_SECRETS_SESSION. Under Claude Code, a JSON answer longer than the output limit is written to a file the output names; a body printed as it came is written whole.",
  arguments: (z) => ({
    path: z
      .string({ min: 1 })
      .describe(
        'A route under /api/v1, with an optional query, such as /api/v1/issues/ACME-12/events?limit=200, or /api/v2/session-moves with POST and no query. Give no scheme or host or . or .. segment. Percent-encode ", <, >, ^, `, { or } before the query.'
      ),
    method: z
      .enum(DISPATCH_API_METHODS)
      .describe(
        "The method sent in place of GET: POST, PUT, PATCH or DELETE. Omit it to send a GET."
      )
      .optional(),
    body: z
      .string()
      .describe(
        "The request's JSON body, sent as written with Content-Type: application/json; only with method. Write it to a file and pass it with --body-file, or --body-file - for stdin."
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
